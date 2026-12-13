package explorationgraph

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"
)

// ClaimLimits 是一次认领要守的两道上限，都按任务计（跨 run、跨进程同一口径）。
type ClaimLimits struct {
	// Width 是本任务同时在执行的动作上限（running 的动作数；≤0 按 1）。
	Width int
	// Budget 是本任务至多执行多少个动作（被认领过即算，不论结局）；0 = 不限。
	Budget int
}

// DispatchRank 是动作派发先后的档位（小者先）：
//
//	0 用户指派的与经人审过的（人对它的审批已作决定、带着断点等续跑）——人在运行中的介入；
//	1 规划者标了加急的（一轮至多一个）；
//	2 认领了线索的——深挖的边际收益高于再摸一个对象面；
//	3 其余。
//
// 同档按创建先后、再按 ID。Postgres 后端的认领在 SQL 里按同一规则排（claimNextSQL），两处须同改。
func DispatchRank(action Node, claimants map[string]bool) int {
	switch {
	case action.SourceType == SourceUser, action.Reviewed():
		return 0
	case action.Urgent:
		return 1
	case claimants[action.ID]:
		return 2
	default:
		return 3
	}
}

// ClaimNextAction 由 run 按派发先后认领本任务下一个 open 动作（open → running，记下认领的 run），
// 没有可认领的（没有 open 动作、宽度已满、预算已用尽）返回 nil。
//
// 宽度与预算的判定和认领在同一个事务里，且同一任务的认领彼此串行（按任务的事务级锁）：分成「先
// 数、再认领」两步时，两个认领方（同一进程的两次派发，或新旧 run 重叠时的两个进程）都数到还有
// 空位，就一起越过上限。
func (s *Store) ClaimNextAction(ctx context.Context, taskID, runID string, lim ClaimLimits) (*Node, error) {
	if runID == "" {
		return nil, fmt.Errorf("认领动作需要 run ID")
	}
	if lim.Width <= 0 {
		lim.Width = 1
	}
	if s.pool == nil {
		return s.claimNextActionMem(ctx, taskID, runID, lim)
	}
	var id string
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('action-claim:' || $1::text, 0))`, taskID); err != nil {
			return fmt.Errorf("锁定任务的认领: %w", err)
		}
		var running, executed int
		if err := tx.QueryRow(ctx, `
			SELECT count(*) FILTER (WHERE state = 'running'),
			       count(*) FILTER (WHERE COALESCE(metadata->>'claimed_by', '') <> '')
			FROM exploration_node
			WHERE task_id = $1 AND kind = 'action'`, taskID).Scan(&running, &executed); err != nil {
			return fmt.Errorf("统计在执行与执行过的动作: %w", err)
		}
		if running >= lim.Width || (lim.Budget > 0 && executed >= lim.Budget) {
			return nil
		}
		err := tx.QueryRow(ctx, claimNextSQL, taskID, runID).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // 没有可认领的动作：不是错误
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("认领动作: %w", err)
	}
	if id == "" {
		return nil, nil
	}
	return s.GetNode(ctx, id)
}

// claimNextSQL 认领排在最前的 open 动作，排序与 DispatchRank 同一规则：经人审过的即 open 而带着
// 审批编号的（Node.Reviewed）；认领了线索的即有 pursues 出边的。
const claimNextSQL = `
	UPDATE exploration_node n
	SET state = 'running',
	    metadata = COALESCE(n.metadata, '{}'::jsonb) || jsonb_build_object('claimed_by', $2::text),
	    updated_at = now()
	WHERE n.id = (
		SELECT a.id FROM exploration_node a
		WHERE a.task_id = $1 AND a.kind = 'action' AND a.state = 'open'
		ORDER BY CASE
			WHEN a.metadata->>'source_type' = 'user' OR COALESCE(a.metadata->>'approval_id', '') <> '' THEN 0
			WHEN a.metadata->>'urgent' = 'true' THEN 1
			WHEN EXISTS (SELECT 1 FROM exploration_edge e
			             WHERE e.task_id = a.task_id AND e.src_id = a.id AND e.rel = 'pursues') THEN 2
			ELSE 3 END,
			a.created_at, a.id
		LIMIT 1
		FOR UPDATE SKIP LOCKED)
	RETURNING n.id::text`

// memClaimMu 串行化内存后端的认领（测试用，与 Postgres 后端的任务级锁同一语义）。
var memClaimMu sync.Mutex

// claimNextActionMem 是 ClaimNextAction 的内存后端实现。
func (s *Store) claimNextActionMem(ctx context.Context, taskID, runID string, lim ClaimLimits) (*Node, error) {
	memClaimMu.Lock()
	defer memClaimMu.Unlock()
	actions, err := s.ListAllActions(ctx, taskID)
	if err != nil {
		return nil, err
	}
	running, executed := 0, 0
	var open []Node
	for _, a := range actions {
		if a.ClaimedBy() != "" {
			executed++
		}
		if a.State == nil {
			continue
		}
		switch *a.State {
		case StateRunning:
			running++
		case StateOpen:
			open = append(open, a)
		}
	}
	if running >= lim.Width || (lim.Budget > 0 && executed >= lim.Budget) || len(open) == 0 {
		return nil, nil
	}
	claimants, err := s.LeadClaimants(ctx, taskID)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(open, func(a, b Node) int {
		if ra, rb := DispatchRank(a, claimants), DispatchRank(b, claimants); ra != rb {
			return ra - rb
		}
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		switch {
		case a.ID < b.ID:
			return -1
		case a.ID > b.ID:
			return 1
		}
		return 0
	})
	for _, a := range open {
		ok, err := s.ClaimAction(ctx, taskID, a.ID, runID)
		if err != nil {
			return nil, err
		}
		if ok {
			return s.GetNode(ctx, a.ID)
		}
	}
	return nil, nil
}
