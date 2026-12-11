package approval

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Item 是收件箱里的一次审批：审批本身，连同它所属的任务、对话与被拦下的一方当时在做的事（执行者：
// 动作的指令；评估者：要验证的假设的陈述）。
type Item struct {
	Request
	TaskGoal       string `json:"task_goal"`
	TaskActive     bool   `json:"task_active"`
	TaskSource     string `json:"task_source"` // 任务的下发来源（direct / proxy），对话入口按它分栏
	ConversationID string `json:"conversation_id,omitempty"`
	Instruction    string `json:"instruction,omitempty"` // 执行者的审批：动作指令
	Statement      string `json:"statement,omitempty"`   // 评估者的审批：假设陈述
}

// Filter 是收件箱的筛选。
type Filter struct {
	// Pending 为真只列要人批准的（待批准且任务进行中）；否则按创建先后列全部。
	Pending bool
	TaskID  string // 只看这个任务（空 = 全部任务）
	Limit   int
	Offset  int
}

// Store 读审批（表 approval）：收件箱、计数与详情。审批的写入随探索图变更走
// （internal/explorationgraph），人的决定在 dispatch 里与任务行锁同一事务。
type Store struct {
	pool *pgxpool.Pool
}

// NewStore 构造 Store。
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// sqlItems 读收件箱。要人批准的 = 待批准且任务进行中：任务结束后还挂着的审批（如假设）不再
// 需要人处理；任务被续接时它们重新回到收件箱。
var sqlItems = `
	SELECT ` + Columns("a") + `,
	       t.goal, t.status = 'active', (SELECT asg.source FROM assignment asg WHERE asg.id = t.assignment_id),
	       COALESCE((SELECT c.id::text FROM conversation c WHERE c.task_id = t.id LIMIT 1), ''),
	       COALESCE(n.content->>'instruction', ''), COALESCE(n.content->>'statement', ''),
	       count(*) OVER ()
	  FROM approval a
	  JOIN task t ON t.id = a.task_id
	  LEFT JOIN exploration_node n ON n.id = a.node_id
	 WHERE ($1 = '' OR a.task_id::text = $1)
	   AND (NOT $2 OR (a.status = 'pending' AND t.status = 'active'))
	 ORDER BY a.created_at DESC
	 LIMIT $3 OFFSET $4`

// List 列出审批（新的在前），并返回筛选后的总数。
func (s *Store) List(ctx context.Context, f Filter) ([]Item, int, error) {
	if f.Limit <= 0 {
		f.Limit = 50
	}
	rows, err := s.pool.Query(ctx, sqlItems, f.TaskID, f.Pending, f.Limit, f.Offset)
	if err != nil {
		return nil, 0, fmt.Errorf("列出审批: %w", err)
	}
	defer rows.Close()
	items := []Item{}
	total := 0
	for rows.Next() {
		it, n, err := scanItem(rows)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, it)
		total = n
	}
	return items, total, rows.Err()
}

// Get 读一次审批的详情。不存在返回 ErrNotFound。
func (s *Store) Get(ctx context.Context, id string) (Item, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+Columns("a")+`,
		       t.goal, t.status = 'active', (SELECT asg.source FROM assignment asg WHERE asg.id = t.assignment_id),
		       COALESCE((SELECT c.id::text FROM conversation c WHERE c.task_id = t.id LIMIT 1), ''),
		       COALESCE(n.content->>'instruction', ''), COALESCE(n.content->>'statement', ''),
		       1
		  FROM approval a
		  JOIN task t ON t.id = a.task_id
		  LEFT JOIN exploration_node n ON n.id = a.node_id
		 WHERE a.id::text = $1`, id)
	if err != nil {
		return Item{}, fmt.Errorf("读取审批 %s: %w", id, err)
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return Item{}, fmt.Errorf("读取审批 %s: %w", id, err)
		}
		return Item{}, ErrNotFound
	}
	it, _, err := scanItem(rows)
	return it, err
}

// CountPending 返回要人批准的审批数（导航角标、概览）。
func (s *Store) CountPending(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `
		SELECT count(*) FROM approval a JOIN task t ON t.id = a.task_id
		 WHERE a.status = 'pending' AND t.status = 'active'`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("统计要人批准的审批: %w", err)
	}
	return n, nil
}

func scanItem(rows pgx.Rows) (Item, int, error) {
	var it Item
	var total int
	dest, decode := ScanInto(&it.Request)
	dest = append(dest, &it.TaskGoal, &it.TaskActive, &it.TaskSource, &it.ConversationID, &it.Instruction, &it.Statement, &total)
	if err := rows.Scan(dest...); err != nil {
		return Item{}, 0, fmt.Errorf("读取审批: %w", err)
	}
	if err := decode(); err != nil {
		return Item{}, 0, err
	}
	// 被拦下时它在做的事：执行者的是动作指令，评估者的是要验证的假设
	switch it.RequestedBy {
	case RequestedByExecutor:
		it.Statement = ""
	case RequestedByEvaluator:
		it.Instruction = ""
	}
	return it, total, nil
}

// Columns 是读一次审批的列（按 ScanInto 的顺序）；alias 是表的别名（空 = 不加）。
func Columns(alias string) string {
	p := ""
	if alias != "" {
		p = alias + "."
	}
	cols := []string{"id", "task_id", "node_id", "requested_by", "rule_code", "rule_name", "reason", "call", "operations",
		"status", "note", "veto_action", "decided_by", "decided_at", "resumed_at", "created_at"}
	for i, c := range cols {
		cols[i] = p + c
	}
	return strings.Join(cols, ", ")
}

// ScanInto 给出读 Columns 列的扫描目标（调用方可在其后接自己的列）；扫描之后调 decode 解出调用
// 与操作。
func ScanInto(r *Request) (dest []any, decode func() error) {
	var call, ops []byte
	dest = []any{&r.ID, &r.TaskID, &r.NodeID, &r.RequestedBy, &r.RuleCode, &r.RuleName, &r.Reason, &call, &ops,
		&r.Status, &r.Note, &r.VetoAction, &r.DecidedBy, &r.DecidedAt, &r.ResumedAt, &r.CreatedAt}
	return dest, func() error {
		if err := json.Unmarshal(call, &r.Call); err != nil {
			return fmt.Errorf("审批 %s 的调用无法解析: %w", r.ID, err)
		}
		if err := json.Unmarshal(ops, &r.Operations); err != nil {
			return fmt.Errorf("审批 %s 的操作无法解析: %w", r.ID, err)
		}
		return nil
	}
}
