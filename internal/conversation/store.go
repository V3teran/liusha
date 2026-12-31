package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/V3teran/liusha/internal/db"
)

// Store 封装 conversation + message 两表的持久化操作。
type Store struct {
	pool *pgxpool.Pool
}

// NewStore 用 pgxpool 构造 Store。
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

const (
	defaultListLimit = 30  // 对齐 httpapi listConversationsHandler 的缺省 30——两层钳制数值必须一致
	maxListLimit     = 500 // 防跑飞护栏；httpapi 层按同一上限钳（对内契约见 clampLimit）
)

// 可空 uuid/text 列读用 COALESCE 把 NULL 折成空串（Conversation 字段是 string 不接 NULL）；scenario 例外，
// 它的 NULL 有含义（从没选过），读成 nil 指针。给助手选的模型与思考深度同前：空串是「没另选」。
// 会话没有状态列：任务的状态、暂停、用量都按任务取（列表投影见 ListConversations）。
const conversationCols = "id, COALESCE(title,''), COALESCE(task_id::text,''), " +
	"created_at, updated_at, scenario, COALESCE(assistant_model,''), COALESCE(assistant_reasoning_effort,'')"

// CreateConversation 建一个会话。title/taskID 为空时存 NULL。
func (s *Store) CreateConversation(ctx context.Context, title, taskID string) (Conversation, error) {
	row := s.pool.QueryRow(ctx, `
		INSERT INTO conversation (title, task_id, owner_account_id)
		VALUES (NULLIF($1,''), NULLIF($2,'')::uuid, (SELECT id FROM account WHERE username=NULLIF($3,'')))
		RETURNING `+conversationCols, title, taskID, creatorUsername(ctx))
	var c Conversation
	if err := scanConversation(row, &c); err != nil {
		return Conversation{}, fmt.Errorf("create conversation: %w", err)
	}
	return c, nil
}

// GetConversation 按主键读会话（不限 status）。
func (s *Store) GetConversation(ctx context.Context, id string) (Conversation, error) {
	row := s.pool.QueryRow(ctx, "SELECT "+conversationCols+" FROM conversation WHERE id=$1", id)
	var c Conversation
	if err := scanConversation(row, &c); err != nil {
		return Conversation{}, fmt.Errorf("get conversation %s: %w", id, err)
	}
	return c, nil
}

// ErrTaskActive 表示会话关联的任务仍在进行，拒绝删除会话（先停后删）。
var ErrTaskActive = errors.New("会话关联的任务仍在进行")

// DeleteConversation 删除会话及其消息，返回被删的会话（行已经不在了，操作审计靠它说清删的是
// 哪一个）；不存在返回包装的 pgx.ErrNoRows。前提是它关联的任务不在进行中（没有任务的照常删）。
// 判定与删除在同一事务里：先锁会话行、再以共享锁读任务行。会话里追加要求重开任务的引导路径
// 同序（先锁会话行再锁任务行，见 dispatch 的 steer），两者串行——不会在判定之后、删除之前被
// 续接，留下一个正在跑、会话却没了的任务；续接若排在删除之后，它写不进已删的会话，整笔回滚。
func (s *Store) DeleteConversation(ctx context.Context, id string) (Conversation, error) {
	var deleted Conversation
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var active bool
		err := tx.QueryRow(ctx, `
			SELECT COALESCE((SELECT t.status = 'active' FROM task t WHERE t.id = c.task_id FOR SHARE OF t), false),
				`+conversationCols+`
			FROM conversation c WHERE c.id = $1 FOR UPDATE OF c`, id).
			Scan(&active, &deleted.ID, &deleted.Title, &deleted.TaskID, &deleted.CreatedAt, &deleted.UpdatedAt, &deleted.Scenario,
				&deleted.ProviderCode, &deleted.ReasoningEffort)
		if err != nil {
			return fmt.Errorf("delete conversation %s: %w", id, err)
		}
		if active {
			return ErrTaskActive
		}
		if _, err := tx.Exec(ctx, "DELETE FROM conversation WHERE id=$1", id); err != nil {
			return fmt.Errorf("delete conversation %s: %w", id, err)
		}
		return nil
	})
	if err != nil {
		return Conversation{}, err
	}
	return deleted, nil
}

// ExclusiveDispatch 在对话级的分流锁下执行 fn：「对话还没有任务就为它建一个」是读后写，
// 同一对话里接连发出的两条要执行的消息若各自读到「还没有任务」，会各建一个——对话只连得上
// 后建的那个，先建的任务在后台跑着、对话里却停不掉。fn 里重新读对话再决定建任务还是追加。
// 锁跨进程（api 多副本同样互斥），随连接持有，fn 返回即释放；不同对话互不阻塞。
func (s *Store) ExclusiveDispatch(ctx context.Context, id string, fn func(ctx context.Context) error) error {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("获取会话 %s 的分流锁: %w", id, err)
	}
	defer conn.Release()
	key := "conversation-dispatch/" + id
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, key); err != nil {
		return fmt.Errorf("获取会话 %s 的分流锁: %w", id, err)
	}
	defer func() {
		// 用独立上下文释放：fn 超时或被取消时仍要放锁（连接回池前必须解锁）。
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(uctx, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, key); err != nil {
			_ = conn.Conn().Close(uctx) // 解锁失败就关掉连接，会话结束锁随之释放
		}
	}()
	return fn(ctx)
}

// ResolveConversationByTask 反向解析：task id → 关联的对话 id。一个任务至多一个对话
// （conversation_one_per_task 唯一索引）。没有对话（对话已删除、代理捕获建对话失败、
// task 不存在）返回空串——调用方据此跳过写时间线，不报错。
func (s *Store) ResolveConversationByTask(ctx context.Context, taskID string) (string, error) {
	if taskID == "" {
		return "", nil
	}
	var conversationID string
	err := s.pool.QueryRow(ctx,
		`SELECT id FROM conversation WHERE task_id = $1`,
		taskID).Scan(&conversationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("resolve conversation for task %s: %w", taskID, err)
	}
	return conversationID, nil
}

// CountRoundsSinceDispatched 统计本会话最近一次任务下发（dispatched 状态节点）
// 之后的 reasoning 终态数——与前端时间线卡片的「第 N 轮」同一口径（一轮 = 一份终稿），
// 完成节点的「N 轮」由此而来，不与动作计数混用。无下发节点时统计全会话。
func (s *Store) CountRoundsSinceDispatched(ctx context.Context, conversationID string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `
		SELECT count(*) FROM message m
		WHERE m.conversation_id = $1
		  AND m.metadata->>'kind' = 'reasoning'
		  AND m.seq > COALESCE((
		        SELECT max(seq) FROM message
		        WHERE conversation_id = $1
		          AND metadata->>'kind' = 'task_status'
		          AND metadata->>'status' = 'dispatched'
		      ), 0)`, conversationID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count reasoning since dispatched for %s: %w", conversationID, err)
	}
	return n, nil
}

// ListFilter 是会话列表的筛选与分页（List / Count 共用筛选口径）。
type ListFilter struct {
	Source string // direct / proxy（见 ListConversations）
	Search string // 关键词：匹配会话标题、所属任务的目标（包含）或会话 ID 前缀，大小写不敏感、按字面
	Limit  int
	Offset int
}

// listWhere 是会话列表与计数共用的筛选子句（$1 source / $2 包含模式 / $3 ID 前缀模式；
// 后两者为空串即不筛）。
const listWhere = `
		WHERE ($1 = '' OR a.source = $1 OR ($1 = 'direct' AND c.task_id IS NULL))
		  AND ($2 = '' OR c.title ILIKE $2 OR t.goal ILIKE $2 OR c.id::text ILIKE $3)`

// listArgs 是 listWhere 的参数。
func listArgs(f ListFilter) []any {
	q := strings.TrimSpace(f.Search)
	if q == "" {
		return []any{f.Source, "", ""}
	}
	return []any{f.Source, db.ContainsPattern(q), db.EscapeLike(strings.ToLower(q)) + "%"}
}

// ListConversations 按 updated_at DESC 分页列出会话（UI 列表）。offset<0 视为 0。
//
// 关键词搜索在这里执行，覆盖全部会话：分页、总数与搜索结果同一口径（在前端对已分页的单页
// 再过滤，其它页的会话搜不到，页码与条数也对不上）。
//
// source 非空时按下发来源过滤（前端「人工下发 / 代理捕获」双 tab）：
//   - 'direct'：assignment.source='direct' 的会话 + 普通会话（无 task → 无 source，归人工下发侧）；
//   - 'proxy'：assignment.source='proxy' 的会话（代理捕获攒批的流量分析）。
//
// source 经 conversation.task_id → task.assignment_id → assignment.source 两跳 JOIN 解析。
//
// 翻页用 offset（非 keyset 游标）：会话排序键是 updated_at，活跃会话会被追加消息"顶到最前"、
// 破坏单调性——不像 llm_invocation 按自增 id 排序那样能用 keyset。这个数据量级（个人工具,
// 不是海量 feed）offset 分页足够，也更简单：翻页时排序小幅重排是可接受的权衡。
//
// hasMore 判定用「多取一条」（LIMIT limit+1），不额外发 COUNT 查询。
func (s *Store) ListConversations(ctx context.Context, f ListFilter) ([]Conversation, bool, error) {
	limit := clampLimit(f.Limit)
	offset := max(f.Offset, 0)
	// run_status：派生「真实运行态」——取关联 task.status（active/completed/aborted）。
	// 无关联 task（普通会话）→ 空串。前端列表据此显示准确状态。
	// run_paused：active 的暂停子态——侧栏呼吸点是「正在烧 token」的活性信号，
	// 暂停中的会话显示静态点。
	// source：两跳 JOIN 到 assignment.source；无任务的普通会话为空串，视图上归人工下发（direct）侧。
	rows, err := s.pool.Query(ctx, `
		SELECT c.id, COALESCE(c.title,''), COALESCE(c.task_id::text,''),
			c.created_at, c.updated_at,
			COALESCE(t.status, '') AS run_status,
			COALESCE(t.paused AND t.status = 'active', false) AS run_paused,
			COALESCE((SELECT count(*) FROM finding f WHERE f.task_id = c.task_id), 0) AS finding_count,
			COALESCE(a.source, '') AS source,
			COALESCE((SELECT count(*) FROM approval ap
			           WHERE ap.task_id = c.task_id AND ap.status = 'pending' AND t.status = 'active'), 0) AS pending_approvals
		FROM conversation c
		LEFT JOIN task t ON t.id = c.task_id
		LEFT JOIN assignment a ON a.id = t.assignment_id`+listWhere+`
		ORDER BY c.updated_at DESC LIMIT $4 OFFSET $5`, append(listArgs(f), limit+1, offset)...)
	if err != nil {
		return nil, false, fmt.Errorf("list conversations: %w", err)
	}
	defer rows.Close()

	var out []Conversation
	for rows.Next() {
		var c Conversation
		if err := scanConversationWithRun(rows, &c); err != nil {
			return nil, false, fmt.Errorf("scan conversation: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	hasMore := len(out) > limit
	if hasMore {
		out = out[:limit]
	}
	return out, hasMore, nil
}

// CountConversations 与 ListConversations 同口径计数（同来源与关键词筛选，普通会话归 direct），
// 供前端「第 X / Y 页」总页数。
func (s *Store) CountConversations(ctx context.Context, f ListFilter) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `
		SELECT count(*) FROM conversation c
		LEFT JOIN task t ON t.id = c.task_id
		LEFT JOIN assignment a ON a.id = t.assignment_id`+listWhere, listArgs(f)...).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count conversations: %w", err)
	}
	return n, nil
}

// SetTitle 是人改标题（PATCH /conversations/:id），标题记为人工（title_manual），此后自动
// 生成的标题不再覆盖它。空 title 存 NULL，同时撤销人工标记：没有手工标题可保护。
func (s *Store) SetTitle(ctx context.Context, id, title string) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE conversation SET title=NULLIF($1,''), title_manual=($1 <> ''), updated_at=now()
		WHERE id=$2`, title, id)
	if err != nil {
		return fmt.Errorf("set conversation %s title: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("set conversation %s title: %w", id, pgx.ErrNoRows)
	}
	return nil
}

// SetScenario 记下普通会话选定的场景，返回是否真的改了（与已存的相同不算）。空串是明确选了无场景，
// 存空串而不是 NULL——NULL 留给从没选过。只对没有任务的会话生效：绑定了任务，场景以任务建时的快照
// 为准。不动 updated_at：换场景不是新消息，不该把会话顶到列表最前。
func (s *Store) SetScenario(ctx context.Context, id, scenario string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE conversation SET scenario=$2 WHERE id=$1 AND task_id IS NULL AND scenario IS DISTINCT FROM $2`, id, scenario)
	if err != nil {
		return false, fmt.Errorf("set conversation %s scenario: %w", id, err)
	}
	return tag.RowsAffected() > 0, nil
}

// SetAssistantModel 记下选择（空值跟随缺省），交回这次真正替换的旧值。先锁行再取旧值，
// 并发保存时审计才接得上；会话已删除返回 pgx.ErrNoRows。换模型不是新消息，不动 updated_at。
func (s *Store) SetAssistantModel(ctx context.Context, id string, choice AssistantChoice) (AssistantChoice, error) {
	var before AssistantChoice
	err := s.pool.QueryRow(ctx, `
		WITH previous AS (
			SELECT id, assistant_model, assistant_reasoning_effort FROM conversation WHERE id=$1 FOR UPDATE
		)
		UPDATE conversation c
		SET assistant_model=NULLIF($2,''), assistant_reasoning_effort=NULLIF($3,'')
		FROM previous p WHERE c.id=p.id
		RETURNING COALESCE(p.assistant_model,''), COALESCE(p.assistant_reasoning_effort,'')`,
		id, choice.ProviderCode, choice.ReasoningEffort).Scan(&before.ProviderCode, &before.ReasoningEffort)
	if err != nil {
		return AssistantChoice{}, fmt.Errorf("set conversation %s assistant model: %w", id, err)
	}
	return before, nil
}

// SetGeneratedTitle 回填自动生成的标题，只在标题不是人改的时写入，返回是否写入。人改标题
// 无论发生在生成开始之前还是生成期间，都由同一个条件拦下。
func (s *Store) SetGeneratedTitle(ctx context.Context, id, title string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE conversation SET title=NULLIF($1,''), updated_at=now()
		WHERE id=$2 AND NOT title_manual`, title, id)
	if err != nil {
		return false, fmt.Errorf("set conversation %s generated title: %w", id, err)
	}
	return tag.RowsAffected() > 0, nil
}

// LinkTask 把会话关联到一个 task（会话发起任务后回填）。
func (s *Store) LinkTask(ctx context.Context, conversationID, taskID string) error {
	_, err := s.pool.Exec(ctx,
		"UPDATE conversation SET task_id=NULLIF($1,'')::uuid, updated_at=now() WHERE id=$2", taskID, conversationID)
	if err != nil {
		return fmt.Errorf("link conversation %s task: %w", conversationID, err)
	}
	return nil
}

const msgCols = "seq, conversation_id, role, kind, content, metadata, created_at"

// AppendMessage 往会话追加一条消息（普通消息或 agent 过程事件），并刷新 conversation.updated_at
// 让会话列表按活跃排序。metadata 可为 nil。
//
// 不开事务：append + touch updated_at 两条 Exec，与项目"保持简单不上事务"一致——
// touch 失败仅影响列表排序，不影响消息已落库。
func (s *Store) AppendMessage(ctx context.Context, conversationID string, role Role, kind Kind, content string, metadata json.RawMessage) (Message, error) {
	m, err := insertMessage(ctx, s.pool, conversationID, role, kind, content, metadata)
	if err != nil {
		return Message{}, err
	}
	// touch updated_at（仅真实会话消息 user/assistant）：失败仅影响列表排序，消息已落库——不报错。
	// KindEvent 是高频 agent 过程事件（active 一次几百条），不参与会话列表排序，跳过这次 DB 往返
	// ——省掉热路径上每事件的第二次同步写。
	if kind != KindEvent {
		_, _ = s.pool.Exec(ctx, "UPDATE conversation SET updated_at=now() WHERE id=$1", conversationID)
	}
	return m, nil
}

// AppendNotice 落一条系统提示并返回它：程序对群里某件事的交代（回答没能生成、要求没能写进任务、
// 成员没能回应……）。它是事件而不是助手的消息：系统的话不冒充成员的回复，也不进助手的对话上文。
func (s *Store) AppendNotice(ctx context.Context, conversationID, text string) (Message, error) {
	m, err := s.AppendMessage(ctx, conversationID, RoleAssistant, KindEvent, text, json.RawMessage(`{"kind":"`+KindNotice+`"}`))
	if err != nil {
		return Message{}, fmt.Errorf("落系统提示: %w", err)
	}
	return m, nil
}

// AppendMessageTx 在调用方事务内追加一条消息：记录要与它记载的变更同时成立（如运行中
// 引导的回执——目标被覆盖改写后，时间线是变更唯一的历史）。消息在事务提交后才可见，
// 推送给前端须在提交之后。
func AppendMessageTx(ctx context.Context, tx pgx.Tx, conversationID string, role Role, kind Kind, content string, metadata json.RawMessage) (Message, error) {
	m, err := insertMessage(ctx, tx, conversationID, role, kind, content, metadata)
	if err != nil {
		return Message{}, err
	}
	if kind != KindEvent {
		if _, err := tx.Exec(ctx, "UPDATE conversation SET updated_at=now() WHERE id=$1", conversationID); err != nil {
			return Message{}, fmt.Errorf("touch conversation %s: %w", conversationID, err)
		}
	}
	return m, nil
}

// ActiveConversationsOfBatchTx 返回一个批次里进行中任务的会话 ID（批次约束改写的回执写到
// 这些会话里）。
func ActiveConversationsOfBatchTx(ctx context.Context, tx pgx.Tx, assignmentID string) ([]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT c.id::text FROM conversation c JOIN task t ON t.id = c.task_id
		 WHERE t.assignment_id = $1 AND t.status = 'active' ORDER BY t.created_at`, assignmentID)
	if err != nil {
		return nil, fmt.Errorf("查询批次 %s 进行中任务的会话: %w", assignmentID, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// rowQuerier 是追加消息所需的最小查询能力（pgxpool.Pool / pgx.Tx 都满足）。
type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// LockTx 在事务里锁会话行（FOR NO KEY UPDATE）。同一事务里既要动任务行、又要往会话里写消息的路径
// 必须先调它、再锁任务行：删除会话是先锁会话行、再以共享锁读任务行（见 DeleteConversation），两边
// 同序才串行；引导若先锁任务行、写回执时才碰会话行，与恰好交叠的删除互相等待，由数据库判死锁、
// 回滚一方。只往会话里追加消息的路径不必单独调它——insertMessage 自己取这把锁。
// 会话已不存在返回包装的 pgx.ErrNoRows。
func LockTx(ctx context.Context, tx pgx.Tx, id string) error {
	var locked string
	if err := tx.QueryRow(ctx, `SELECT id::text FROM conversation WHERE id=$1 FOR NO KEY UPDATE`, id).Scan(&locked); err != nil {
		return fmt.Errorf("lock conversation %s: %w", id, err)
	}
	return nil
}

func insertMessage(ctx context.Context, q rowQuerier, conversationID string, role Role, kind Kind, content string, metadata json.RawMessage) (Message, error) {
	// 在分配全局 seq 之前按会话排队，否则后写的消息先提交，补历史游标会跳过前一条。
	// 同会话的讨论写入也先持有这把行锁，不同会话互不阻塞。
	row := q.QueryRow(ctx, `
        WITH locked AS MATERIALIZED (SELECT id FROM conversation WHERE id=$1 FOR NO KEY UPDATE)
		INSERT INTO message (conversation_id, role, kind, content, metadata)
		SELECT id,$2,$3,$4,$5 FROM locked
		RETURNING `+msgCols, conversationID, role, kind, content, metadata)
	var m Message
	if err := scanMessage(row, &m); err != nil {
		return Message{}, fmt.Errorf("append message to %s: %w", conversationID, err)
	}
	return m, nil
}

// SetMessageMetadata 合并指定消息的 metadata，保留作者与提及（会话+seq 双重定位，防止并发消息
// 串位）。下发收口点用：附件引用随落位从暂存路径改写为 inbox 路径——时间线
// 芯片的下载通道必须指向文件现在的家，引用落库那一刻的位置只是中转态。
func (s *Store) SetMessageMetadata(ctx context.Context, conversationID string, seq int64, metadata json.RawMessage) error {
	tag, err := s.pool.Exec(ctx,
		"UPDATE message SET metadata=COALESCE(metadata, '{}'::jsonb) || $3::jsonb WHERE conversation_id=$1 AND seq=$2",
		conversationID, seq, metadata)
	if err != nil {
		return fmt.Errorf("set message metadata %s#%d: %w", conversationID, seq, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("set message metadata: 消息不存在 %s#%d", conversationID, seq)
	}
	return nil
}

// ListMessages 取会话内 seq>afterSeq 的消息（按 seq 升序）。afterSeq=0 取全部（回看）；
// SSE 重连后传上次 seq 做增量拉取。
func (s *Store) ListMessages(ctx context.Context, conversationID string, afterSeq int64, limit int) ([]Message, error) {
	limit = clampLimit(limit)
	rows, err := s.pool.Query(ctx,
		"SELECT "+msgCols+" FROM message WHERE conversation_id=$1 AND seq>$2 ORDER BY seq LIMIT $3",
		conversationID, afterSeq, limit)
	if err != nil {
		return nil, fmt.Errorf("list messages of %s: %w", conversationID, err)
	}
	defer rows.Close()

	var out []Message
	for rows.Next() {
		var m Message
		if err := scanMessage(rows, &m); err != nil {
			return nil, fmt.Errorf("scan message: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list messages of %s: %w", conversationID, err)
	}
	if len(out) == 0 {
		// 空结果才区分「会话不存在」与「暂无（更多）消息」：非空必然存在，省一次查询。
		var exists bool
		if err := s.pool.QueryRow(ctx,
			"SELECT EXISTS(SELECT 1 FROM conversation WHERE id=$1)", conversationID).Scan(&exists); err != nil {
			return nil, fmt.Errorf("check conversation %s: %w", conversationID, err)
		}
		if !exists {
			return nil, fmt.Errorf("list messages of %s: %w", conversationID, pgx.ErrNoRows)
		}
	}
	return out, nil
}

// LatestMessages 取会话里序号小于 beforeSeq 的最近 n 条「真实对话消息」：kind=message 且
// role ∈ user/assistant——agent 过程事件（tool/思考/任务状态）与提示节点一律排除，返回按
// 时间正序。beforeSeq 是当前这条消息的序号：上文截在它之前，当前消息与之后到达的消息都不
// 进上文（按正文排除做不到——交给回答的文本可能拼接过附件，同一对话也可能有同文消息）。这是 助手回答 / 意图分类的会话记忆入口：多轮对话的上下文
// 拼装、指代消解都从本方法取料，与时间线回放（ListMessages，含事件）分工明确。
func (s *Store) LatestMessages(ctx context.Context, conversationID string, beforeSeq int64, n int) ([]Message, error) {
	if n <= 0 {
		return nil, nil
	}
	if n > maxListLimit {
		n = maxListLimit
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+msgCols+` FROM message
		WHERE conversation_id=$1 AND seq < $2 AND kind='message' AND role IN ('user','assistant')
		ORDER BY seq DESC LIMIT $3`, conversationID, beforeSeq, n)
	if err != nil {
		return nil, fmt.Errorf("latest messages of %s: %w", conversationID, err)
	}
	defer rows.Close()

	var out []Message
	for rows.Next() {
		var m Message
		if err := scanMessage(rows, &m); err != nil {
			return nil, fmt.Errorf("scan latest message: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// 倒序取正序还
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

func scanConversation(r db.RowScanner, c *Conversation) error {
	return r.Scan(&c.ID, &c.Title, &c.TaskID, &c.CreatedAt, &c.UpdatedAt, &c.Scenario,
		&c.ProviderCode, &c.ReasoningEffort)
}

// scanConversationWithRun 多扫 run_status + run_paused + finding_count + source + pending_approvals
// （派生态 + 暂停子态 + 漏洞数 + 下发来源 + 要人批准的审批数，见 ListConversations）。
func scanConversationWithRun(r db.RowScanner, c *Conversation) error {
	return r.Scan(&c.ID, &c.Title, &c.TaskID, &c.CreatedAt, &c.UpdatedAt,
		&c.RunStatus, &c.RunPaused, &c.FindingCount, &c.Source, &c.PendingApprovals)
}

func scanMessage(r db.RowScanner, m *Message) error {
	return r.Scan(&m.Seq, &m.ConversationID, &m.Role, &m.Kind, &m.Content, &m.Metadata, &m.CreatedAt)
}

func clampLimit(limit int) int {
	if limit <= 0 {
		return defaultListLimit
	}
	if limit > maxListLimit {
		return maxListLimit
	}
	return limit
}
