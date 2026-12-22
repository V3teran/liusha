package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/auth"
)

// 工作群这一半：群主与群公告。群主绑定账号主键，公告按版本留存——这一份只管规则与持久化，谁来改、
// 能不能改由存储层对着账号核对（CanManage），不靠接口层或前端。

// creatorUsername 给出新建会话的群主：人工创建取认证层传下来的账号；没有操作者的自动创建（定时
// 下发、代理捕获）归首启建立的管理员——控制面是单管理员的，系统代建的工作群没有别的归属。
func creatorUsername(ctx context.Context) string {
	actor, ok := audit.ActorFromContext(ctx)
	if !ok || actor == "system" {
		return auth.InitialUsername
	}
	name, ok := strings.CutPrefix(actor, "user:")
	if !ok {
		return ""
	}
	return name
}

var (
	ErrNotWorkgroup         = errors.New("普通会话没有工作群")
	ErrNotOwner             = errors.New("只有群主可以管理群公告")
	ErrAnnouncementConflict = errors.New("群公告已变更，请刷新后重试")
)

type Announcement struct {
	Version   int64     `json:"version"`
	Content   string    `json:"content"`
	Actor     string    `json:"actor"`
	CreatedAt time.Time `json:"created_at"`
	Deleted   bool      `json:"deleted"`
}

type Workgroup struct {
	Owner        *string       `json:"owner"`
	CanManage    bool          `json:"can_manage"`
	Announcement *Announcement `json:"announcement"`
	Version      int64         `json:"version"`
}

const announcementColumns = `version, content, actor, created_at, deleted`

// 即使群主账号被删除也保留历史。匿名或未知账号一律没有管理权。
func workgroupOwner(ctx context.Context, q rowQuerier, id string, accountID int64, lock bool) (Workgroup, error) {
	query := `SELECT c.task_id IS NOT NULL, a.username, COALESCE(a.id = $2, false)
		FROM conversation c LEFT JOIN account a ON a.id = c.owner_account_id WHERE c.id = $1`
	if lock {
		query += ` FOR UPDATE OF c`
	}
	var bound bool
	var group Workgroup
	if err := q.QueryRow(ctx, query, id, accountID).Scan(&bound, &group.Owner, &group.CanManage); err != nil {
		return Workgroup{}, err
	}
	if !bound {
		return Workgroup{}, ErrNotWorkgroup
	}
	return group, nil
}

// OwnerName 返回工作群群主的账号名：不是工作群、或群主没能确定时是空串。助手据此向群主介绍群里的成员。
func (s *Store) OwnerName(ctx context.Context, id string) (string, error) {
	var owner *string
	err := s.pool.QueryRow(ctx, `SELECT a.username FROM conversation c LEFT JOIN account a ON a.id = c.owner_account_id
		WHERE c.id = $1 AND c.task_id IS NOT NULL`, id).Scan(&owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("读群主: %w", err)
	}
	if owner == nil {
		return "", nil
	}
	return *owner, nil
}

// NormalizeAnnouncement 把公告正文整理成「一条一行」：公告是分条的约定，一行是一条，空行不算条，
// 每条首尾的空白去掉。存下去的是整理后的正文，群主看到的与五个成员读到的是同一份。
func NormalizeAnnouncement(content string) string {
	lines := strings.Split(content, "\n")
	items := make([]string, 0, len(lines))
	for _, line := range lines {
		if line = strings.TrimSpace(line); line != "" {
			items = append(items, line)
		}
	}
	return strings.Join(items, "\n")
}

func (g *Workgroup) loadLatest(ctx context.Context, q rowQuerier, id string) error {
	var a Announcement
	err := q.QueryRow(ctx, `SELECT `+announcementColumns+` FROM conversation_announcement
		WHERE conversation_id=$1 ORDER BY version DESC LIMIT 1`, id).
		Scan(&a.Version, &a.Content, &a.Actor, &a.CreatedAt, &a.Deleted)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	g.Version = a.Version
	if !a.Deleted {
		g.Announcement = &a
	}
	return nil
}

// CurrentAnnouncement 返回工作群当前生效的公告正文；没有公告、公告已删除或不是工作群时返回空串
// 与 false。群成员（助手与四个智能体）的系统提示词每次组装时经它现取，改了公告从下一次推理起生效。
func (s *Store) CurrentAnnouncement(ctx context.Context, id string) (string, bool, error) {
	var g Workgroup
	if err := g.loadLatest(ctx, s.pool, id); err != nil {
		return "", false, err
	}
	if g.Announcement == nil {
		return "", false, nil
	}
	return g.Announcement.Content, true, nil
}

func (s *Store) Workgroup(ctx context.Context, id string, accountID int64) (Workgroup, error) {
	g, err := workgroupOwner(ctx, s.pool, id, accountID, false)
	if err != nil {
		return Workgroup{}, err
	}
	err = g.loadLatest(ctx, s.pool, id)
	return g, err
}

func (s *Store) AnnouncementHistory(ctx context.Context, id string) ([]Announcement, error) {
	if _, err := workgroupOwner(ctx, s.pool, id, 0, false); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT `+announcementColumns+` FROM conversation_announcement
		WHERE conversation_id=$1 ORDER BY version DESC`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Announcement])
}

// ChangeAnnouncement 的 content 为 nil 表示删除。版本检查先于幂等判定；无变化时不发事件。
// 公告正文只进历史表，落库前整理成一条一行（NormalizeAnnouncement）。通知属于事件而非发言，不进入
// LatestMessages；发布、更新、删除各是一句，说的是实际发生的那一件。
func (s *Store) ChangeAnnouncement(ctx context.Context, id string, accountID, version int64, content *string) (int64, *Message, error) {
	var event *Message
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		g, err := workgroupOwner(ctx, tx, id, accountID, true)
		if err != nil {
			return err
		}
		if !g.CanManage {
			return ErrNotOwner
		}
		// 单独一条语句取锁后最新的已提交版本，不能沿用等锁前的快照。
		if err := g.loadLatest(ctx, tx, id); err != nil {
			return err
		}
		if g.Version != version {
			return ErrAnnouncementConflict
		}
		var body string
		notice := "群公告已删除"
		if content != nil {
			body = NormalizeAnnouncement(*content)
			notice = "群公告已发布"
			if g.Announcement != nil {
				notice = "群公告已更新"
				if g.Announcement.Content == body {
					return nil
				}
			}
		} else if g.Announcement == nil {
			return nil
		}
		version++
		if _, err := tx.Exec(ctx, `INSERT INTO conversation_announcement (conversation_id, version, content, actor, deleted)
			VALUES ($1, $2, $3, $4, $5)`, id, version, body, *g.Owner, content == nil); err != nil {
			return err
		}
		meta, err := json.Marshal(map[string]any{"kind": "announcement", "version": version})
		if err != nil {
			return err
		}
		msg, err := AppendMessageTx(ctx, tx, id, RoleAssistant, KindEvent, notice, meta)
		if err != nil {
			return err
		}
		event = &msg
		return nil
	})
	if err != nil {
		return 0, nil, err
	}
	return version, event, nil
}
