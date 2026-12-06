package approval

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Item 是收件箱里的一次审批：审批本身，连同它所属的任务、对话与审的东西（动作的指令，或假设
// 的陈述与复现配方）。
type Item struct {
	Request
	TaskGoal       string          `json:"task_goal"`
	TaskActive     bool            `json:"task_active"`
	TaskSource     string          `json:"task_source"` // 任务的下发来源（direct / proxy），对话入口按它分栏
	ConversationID string          `json:"conversation_id,omitempty"`
	Instruction    string          `json:"instruction,omitempty"` // subject=action：动作指令
	Statement      string          `json:"statement,omitempty"`   // subject=claim：假设陈述
	Recipe         json.RawMessage `json:"recipe,omitempty"`      // subject=claim：复现配方（复现会按它执行其中的操作，可能不止一次）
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

// sqlItems 读收件箱。要人批准的 = 待批准且任务进行中：任务结束后还挂着的申请（如假设）不再
// 需要人处理；任务被续接时它们重新回到收件箱。
const sqlItems = `
	SELECT a.id, a.task_id, a.node_id, a.subject, a.requested_by, a.rule_code, a.rule_name, a.rule_condition, a.reason, a.call,
	       a.status, a.note, a.decided_by, a.decided_at, a.resumed_at, a.created_at,
	       t.goal, t.status = 'active', (SELECT asg.source FROM assignment asg WHERE asg.id = t.assignment_id),
	       COALESCE((SELECT c.id::text FROM conversation c WHERE c.task_id = t.id LIMIT 1), ''),
	       COALESCE(n.content->>'instruction', ''), COALESCE(n.content->>'statement', ''), n.content->'repro',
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
		SELECT a.id, a.task_id, a.node_id, a.subject, a.requested_by, a.rule_code, a.rule_name, a.rule_condition, a.reason, a.call,
		       a.status, a.note, a.decided_by, a.decided_at, a.resumed_at, a.created_at,
		       t.goal, t.status = 'active', (SELECT asg.source FROM assignment asg WHERE asg.id = t.assignment_id),
		       COALESCE((SELECT c.id::text FROM conversation c WHERE c.task_id = t.id LIMIT 1), ''),
		       COALESCE(n.content->>'instruction', ''), COALESCE(n.content->>'statement', ''), n.content->'repro',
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
	var call, recipe []byte
	var total int
	r := &it.Request
	if err := rows.Scan(&r.ID, &r.TaskID, &r.NodeID, &r.Subject, &r.RequestedBy, &r.RuleCode, &r.RuleName, &r.RuleCondition, &r.Reason, &call,
		&r.Status, &r.Note, &r.DecidedBy, &r.DecidedAt, &r.ResumedAt, &r.CreatedAt,
		&it.TaskGoal, &it.TaskActive, &it.TaskSource, &it.ConversationID, &it.Instruction, &it.Statement, &recipe, &total); err != nil {
		return Item{}, 0, fmt.Errorf("读取审批: %w", err)
	}
	if len(call) > 0 {
		r.Call = &Call{}
		if err := json.Unmarshal(call, r.Call); err != nil {
			return Item{}, 0, fmt.Errorf("审批 %s 的调用无法解析: %w", r.ID, err)
		}
	}
	// 动作审的是调用（指令作背景），假设审的是复现配方（陈述作背景）
	switch it.Subject {
	case SubjectAction:
		it.Statement = ""
	case SubjectClaim:
		it.Instruction, it.Recipe = "", recipe
	}
	return it, total, nil
}
