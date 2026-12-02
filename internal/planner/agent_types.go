package planner

import (
	"context"

	"github.com/V3teran/liusha/internal/explorationgraph"
)

// GraphPlanner 规划接口（由 planner.New 提供）。
type GraphPlanner interface {
	Plan(ctx context.Context, graph *explorationgraph.Store, taskID string, req PlanRequest) (PlanOutcome, error)
}
