package cronschedule

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/robfig/cron/v3"

	"github.com/V3teran/liusha/internal/db"
	"github.com/V3teran/liusha/internal/scenariostore"
)

// Store 封装 cron_schedule 表的持久化操作。
type Store struct {
	pool *pgxpool.Pool
}

// NewStore 用 pgxpool 构造 Store。
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// colsSelect 是所有 SELECT / RETURNING 路径的统一列序，与 scan() 字段一一对应。
const colsSelect = "id, cron_expr, payload, title, description, COALESCE(scenario, ''), constraints, enabled, next_run_at, last_run_at, created_at"

// NextRun 解析标准 5 段 cron 表达式，返回 from 之后的下一次触发时间。语法合法却永远不会
// 匹配的表达式（如 2 月 31 日）没有下一次，同样报错：零时间写进 next_run_at 等于「每轮
// 都已到点」，模板会每个调度周期克隆一个批次。
func NextRun(expr string, from time.Time) (time.Time, error) {
	sched, err := cron.ParseStandard(expr)
	if err != nil {
		return time.Time{}, fmt.Errorf("解析 cron_expr %q: %w", expr, err)
	}
	next := sched.Next(from)
	if next.IsZero() {
		return time.Time{}, fmt.Errorf("cron_expr %q 永远不会触发（没有匹配的日期）", expr)
	}
	return next, nil
}

// Create 建一个新定时模板；cron_expr 当场校验并算出首次 next_run_at。
func (s *Store) Create(ctx context.Context, p NewParams) (Schedule, error) {
	if p.CronExpr == "" {
		return Schedule{}, fmt.Errorf("create cron_schedule: cron_expr 必填")
	}
	if p.Title == "" {
		return Schedule{}, fmt.Errorf("create cron_schedule: title 必填（未填写时由下发入口取首个目标）")
	}
	next, err := NextRun(p.CronExpr, time.Now())
	if err != nil {
		return Schedule{}, err
	}
	items := p.Items
	if items == nil {
		items = []Item{}
	}
	payload, err := json.Marshal(items)
	if err != nil {
		return Schedule{}, fmt.Errorf("marshal cron_schedule payload: %w", err)
	}
	var c Schedule
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var scenario any
		if p.Scenario != "" {
			// 锁住场景行核对存在且启用：与场景的停用、删除串行，模板建成后引用的场景必然可用。
			if err := scenariostore.LockUsable(ctx, tx, p.Scenario); err != nil {
				return err
			}
			scenario = p.Scenario
		}
		return scan(tx.QueryRow(ctx, `
			INSERT INTO cron_schedule (cron_expr, payload, title, description, scenario, constraints, next_run_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			RETURNING `+colsSelect,
			p.CronExpr, payload, p.Title, p.Description, scenario, p.Constraints, next), &c)
	})
	if errors.Is(err, scenariostore.ErrUnavailable) {
		return Schedule{}, err // 原样交给接口层（400），消息面向操作者
	}
	if err != nil {
		return Schedule{}, fmt.Errorf("create cron_schedule: %w", err)
	}
	return c, nil
}

// GetByID 按主键读取。
func (s *Store) GetByID(ctx context.Context, id string) (Schedule, error) {
	row := s.pool.QueryRow(ctx, "SELECT "+colsSelect+" FROM cron_schedule WHERE id=$1", id)
	var c Schedule
	if err := scan(row, &c); err != nil {
		return Schedule{}, fmt.Errorf("get cron_schedule %s: %w", id, err)
	}
	return c, nil
}

// List 列出全部定时模板（含已停用），新建的在前——管理视图用，模板数量由人工创建，无需分页。
func (s *Store) List(ctx context.Context) ([]Schedule, error) {
	rows, err := s.pool.Query(ctx, "SELECT "+colsSelect+" FROM cron_schedule ORDER BY created_at DESC, id")
	if err != nil {
		return nil, fmt.Errorf("list cron_schedules: %w", err)
	}
	defer rows.Close()

	out := []Schedule{}
	for rows.Next() {
		var c Schedule
		if err := scan(rows, &c); err != nil {
			return nil, fmt.Errorf("scan cron_schedule: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// SetEnabled 切换定时模板的启用/停用（定时模板本身无终态，只有这一个开关），返回写后的行。
//
// 启用时 next_run_at 从当前时刻按 cron 重算：停用期间错过的触发点不补跑——沿用停用前
// 留下的过去时间会让下一轮巡检立即触发一整批，违背「从现在起恢复」的直觉。停用不动
// next_run_at（ListDue 只取 enabled）。不存在的 id 包装 pgx.ErrNoRows（HTTP 层收敛 404）。
func (s *Store) SetEnabled(ctx context.Context, id string, enabled bool) (Schedule, error) {
	var row pgx.Row
	if enabled {
		c, err := s.GetByID(ctx, id)
		if err != nil {
			return Schedule{}, err
		}
		next, err := NextRun(c.CronExpr, time.Now())
		if err != nil {
			return Schedule{}, err
		}
		row = s.pool.QueryRow(ctx,
			"UPDATE cron_schedule SET enabled=true, next_run_at=$1 WHERE id=$2 RETURNING "+colsSelect, next, id)
	} else {
		row = s.pool.QueryRow(ctx,
			"UPDATE cron_schedule SET enabled=false WHERE id=$1 RETURNING "+colsSelect, id)
	}
	var c Schedule
	if err := scan(row, &c); err != nil {
		return Schedule{}, fmt.Errorf("set cron_schedule %s enabled=%v: %w", id, enabled, err)
	}
	return c, nil
}

// Delete 删除定时模板，返回被删的模板（行已经不在了，操作审计靠它说清删的是哪一个）。
// 已触发的批次与其任务保留（assignment.schedule_id 外键 ON DELETE SET NULL），只是不再标为
// 定时触发。不存在的 id 包装 pgx.ErrNoRows。
func (s *Store) Delete(ctx context.Context, id string) (Schedule, error) {
	var c Schedule
	if err := scan(s.pool.QueryRow(ctx, "DELETE FROM cron_schedule WHERE id=$1 RETURNING "+colsSelect, id), &c); err != nil {
		return Schedule{}, fmt.Errorf("delete cron_schedule %s: %w", id, err)
	}
	return c, nil
}

// ListDue 返回到点（enabled 且 next_run_at <= now）的定时模板，按 next_run_at 升序
// （最该先跑的排前面）。Scheduler 每轮 tick 调用。
func (s *Store) ListDue(ctx context.Context, now time.Time) ([]Schedule, error) {
	rows, err := s.pool.Query(ctx,
		"SELECT "+colsSelect+" FROM cron_schedule WHERE enabled AND next_run_at <= $1 ORDER BY next_run_at", now)
	if err != nil {
		return nil, fmt.Errorf("list due cron_schedules: %w", err)
	}
	defer rows.Close()

	var out []Schedule
	for rows.Next() {
		var c Schedule
		if err := scan(rows, &c); err != nil {
			return nil, fmt.Errorf("scan cron_schedule: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// MarkFired 认领一次触发：回写 last_run_at=firedAt，并按该模板的 cron_expr 推算下一次
// next_run_at。expectedNextRunAt 是触发方看到的到点时间（ListDue 返回值）：单条 UPDATE
// 带此前置条件与「仍启用」做乐观锁——多副本同时到点时只有一家改写成功，读出之后被停用的
// 模板也认领不到，其余收到 false 跳过。调用方须在任何副作用之前认领。
func (s *Store) MarkFired(ctx context.Context, id string, firedAt, expectedNextRunAt time.Time) (bool, error) {
	c, err := s.GetByID(ctx, id)
	if err != nil {
		return false, err
	}
	next, err := NextRun(c.CronExpr, firedAt)
	if err != nil {
		return false, err
	}
	tag, err := s.pool.Exec(ctx,
		"UPDATE cron_schedule SET last_run_at=$1, next_run_at=$2 WHERE id=$3 AND next_run_at=$4 AND enabled",
		firedAt, next, id, expectedNextRunAt,
	)
	if err != nil {
		return false, fmt.Errorf("mark cron_schedule %s fired: %w", id, err)
	}
	return tag.RowsAffected() > 0, nil
}

// scan 是 colsSelect 列序的统一反序列化点。
func scan(r db.RowScanner, c *Schedule) error {
	if err := r.Scan(&c.ID, &c.CronExpr, &c.Payload, &c.Title, &c.Description, &c.Scenario, &c.Constraints,
		&c.Enabled, &c.NextRunAt, &c.LastRunAt, &c.CreatedAt); err != nil {
		return err
	}
	return nil
}
