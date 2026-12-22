package explorationgraph

import (
	"context"
	"fmt"

	"github.com/V3teran/liusha/internal/framework/core"
)

// ─────────────────────────────────────────────
// 查询
// ─────────────────────────────────────────────

// GetNode 获取节点。
func (s *Store) GetNode(ctx context.Context, id string) (*Node, error) {
	graphNode, err := s.graphStore.GetNode(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.graphNodeToNode(graphNode), nil
}

// ListNodesByKind 列出指定 task 和 kind 的节点
func (s *Store) ListNodesByKind(ctx context.Context, taskID string, kind core.NodeKind) ([]Node, error) {
	query := core.GraphNodeQuery{
		Kind: string(kind),
		Filters: map[string]interface{}{
			"task_id": taskID,
		},
		OrderBy: "created_at",
	}

	nodes, err := s.graphStore.ListNodes(ctx, query)
	if err != nil {
		return nil, err
	}

	return s.convertGraphNodesToNodes(nodes), nil
}

// ListAllActions 列出所有 action
func (s *Store) ListAllActions(ctx context.Context, taskID string) ([]Node, error) {
	return s.ListNodesByKind(ctx, taskID, core.KindAction)
}

// ListActionsByState 列出指定 task 和 state 的 action 节点
func (s *Store) ListActionsByState(ctx context.Context, taskID string, state State) ([]Node, error) {
	query := core.GraphNodeQuery{
		Kind:  string(core.KindAction),
		State: string(state),
		Filters: map[string]interface{}{
			"task_id": taskID,
		},
		OrderBy: "created_at",
	}

	nodes, err := s.graphStore.ListNodes(ctx, query)
	if err != nil {
		return nil, err
	}

	return s.convertGraphNodesToNodes(nodes), nil
}

// ListOpenActions 列出所有 open 状态的 action
func (s *Store) ListOpenActions(ctx context.Context, taskID string) ([]Node, error) {
	return s.ListActionsByState(ctx, taskID, StateOpen)
}

// ListHypotheses 按验证状态列出假设观察（如轮询 pending 的待验证假设），按创建序。
// limit<=0 表示不限制。
func (s *Store) ListHypotheses(ctx context.Context, taskID string, status VerificationStatus, limit int) ([]Node, error) {
	query := core.GraphNodeQuery{
		Kind: string(core.KindObservation),
		Filters: map[string]interface{}{
			"task_id":                      taskID,
			"metadata." + metaVerification: string(status),
		},
		OrderBy: "created_at",
		Limit:   limit,
	}

	nodes, err := s.graphStore.ListNodes(ctx, query)
	if err != nil {
		return nil, err
	}

	return s.convertGraphNodesToNodes(nodes), nil
}

// FindSettledByClaimHash 查找本任务中带有给定验证键（claim_hash）的已落定假设：评估者用它沿用
// 同一「陈述+配方」的既有结论，不重跑判定（键只写在可沿用的结论上，跨 run、跨重启有效）。
// 同一键至多返回一条（先落定者）。
func (s *Store) FindSettledByClaimHash(ctx context.Context, taskID, hash string) (*Node, error) {
	if hash == "" {
		return nil, nil
	}
	query := core.GraphNodeQuery{
		Kind: string(core.KindObservation),
		Filters: map[string]interface{}{
			"task_id":                   taskID,
			"metadata." + metaClaimHash: hash,
		},
		OrderBy: "created_at",
		Limit:   1,
	}
	nodes, err := s.graphStore.ListNodes(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("查找同验证键假设: %w", err)
	}
	if len(nodes) == 0 {
		return nil, nil
	}
	n := s.graphNodeToNode(nodes[0])
	// 只返回已落定的：还在复现门里的不能沿用
	if n.VerificationStatus == nil || !n.VerificationStatus.Settled() {
		return nil, nil
	}
	return n, nil
}

// 依赖判定只需要状态，不需要内容载荷——投影查询避免整图拉取。
func (s *Store) ListActionStates(ctx context.Context, taskID string) (map[string]State, error) {
	if s.pool != nil {
		rows, err := s.pool.Query(ctx, `
			SELECT id, state FROM exploration_node
			WHERE task_id = $1 AND kind = 'action'
		`, taskID)
		if err != nil {
			return nil, fmt.Errorf("query action states: %w", err)
		}
		defer rows.Close()

		states := make(map[string]State)
		for rows.Next() {
			var id string
			var state *string
			if err := rows.Scan(&id, &state); err != nil {
				return nil, fmt.Errorf("scan action state: %w", err)
			}
			if state != nil {
				states[id] = State(*state)
			}
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("iterate action states: %w", err)
		}
		return states, nil
	}

	// 内存后端：经通用查询取状态
	nodes, err := s.ListAllActions(ctx, taskID)
	if err != nil {
		return nil, err
	}
	states := make(map[string]State, len(nodes))
	for _, n := range nodes {
		if n.State != nil {
			states[n.ID] = *n.State
		}
	}
	return states, nil
}

// ActionsInFlight 报告任务里有没有在途动作（待执行或执行中）。监察者的评估以它为前提：静止的图上没有
// 可监察的对象；群主请监察者复核时也按它决定走哪条路（在运行里复核，还是读图给意见）。
func (s *Store) ActionsInFlight(ctx context.Context, taskID string) (bool, error) {
	states, err := s.ListActionStates(ctx, taskID)
	if err != nil {
		return false, err
	}
	return HasInFlightActions(states), nil
}

// HasInFlightActions 是一批动作状态里有没有在途的（待执行或执行中）。
func HasInFlightActions(states map[string]State) bool {
	for _, st := range states {
		if st == StateOpen || st == StateRunning {
			return true
		}
	}
	return false
}

// ListResults 列出所有 result 节点
func (s *Store) ListResults(ctx context.Context, taskID string) ([]Node, error) {
	return s.ListNodesByKind(ctx, taskID, core.KindResult)
}
