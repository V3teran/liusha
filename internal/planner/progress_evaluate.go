package planner

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/graphtools"
	"github.com/V3teran/liusha/internal/registry"
)

// ProgressEvaluateTool 评估任务进展
type ProgressEvaluateTool struct {
	registry.BaseTool

	graph        *explorationgraph.Store
	actionBudget int // 任务的动作预算（0 = 不限）：设了时进展里写出已用与上限
}

// NewProgressEvaluateTool 构造进展评估工具（planner 专属；任务编号经 graphtools.WithTaskID 放在 ctx 上）。
func NewProgressEvaluateTool(graph *explorationgraph.Store, actionBudget int) *ProgressEvaluateTool {
	t := &ProgressEvaluateTool{graph: graph, actionBudget: actionBudget}
	t.WithTimeout(30 * time.Second)
	return t
}

// Name 实现工具接口。
func (t *ProgressEvaluateTool) Name() string { return "progress_evaluate" }

// ShortDesc 实现工具接口。
func (t *ProgressEvaluateTool) ShortDesc() string {
	return "评估任务进展"
}

// Desc 实现工具接口。
func (t *ProgressEvaluateTool) Desc() string {
	return "汇总任务进展：动作按状态计数、完成率、已坐实的结果数，设了动作预算时另有已用与上限"
}

// Schema 实现工具接口。
func (t *ProgressEvaluateTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type": "object", "properties": {}}`)
}

// Execute 实现工具接口：汇总当前进展。
func (t *ProgressEvaluateTool) Execute(ctx context.Context, _ json.RawMessage) (registry.ToolResult, error) {
	taskID := graphtools.TaskIDFromContext(ctx)
	if taskID == "" {
		return registry.ToolResult{Error: "task_id not in context"}, nil
	}

	// 查询所有 Action
	actions, err := t.graph.ListNodesByKind(ctx, taskID, core.KindAction)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("load actions: %v", err)}, nil
	}

	// 统计状态
	stateCounts := make(map[explorationgraph.State]int)
	for _, action := range actions {
		if action.State != nil {
			stateCounts[*action.State]++
		}
	}

	// 查询已坐实结果
	results, err := t.graph.ListNodesByKind(ctx, taskID, core.KindResult)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("load results: %v", err)}, nil
	}

	// 评估进展
	totalActions := len(actions)
	doneActions := stateCounts[explorationgraph.StateCompleted]
	openActions := stateCounts[explorationgraph.StateOpen]
	runningActions := stateCounts[explorationgraph.StateRunning]

	completionRate := 0.0
	if totalActions > 0 {
		completionRate = float64(doneActions) / float64(totalActions) * 100
	}

	// 只汇报数据：何时停止、要不要继续生成动作由规划者按章程判断。
	var b strings.Builder
	b.WriteString("## 任务进展\n\n")
	fmt.Fprintf(&b, "- 动作总数: %d\n", totalActions)
	fmt.Fprintf(&b, "- 已完成: %d\n", doneActions)
	fmt.Fprintf(&b, "- 执行中: %d\n", runningActions)
	fmt.Fprintf(&b, "- 待执行: %d\n", openActions)
	fmt.Fprintf(&b, "- 失败: %d\n", stateCounts[explorationgraph.StateFailed])
	fmt.Fprintf(&b, "- 已否决: %d\n", stateCounts[explorationgraph.StateRejected])
	fmt.Fprintf(&b, "- 已中止: %d\n", stateCounts[explorationgraph.StateAborted])
	fmt.Fprintf(&b, "- 完成率: %.1f%%\n", completionRate)
	fmt.Fprintf(&b, "- 已坐实结果: %d\n", len(results))
	if t.actionBudget > 0 {
		// 已用的口径与预算的判定、摘要里的那一句相同（被认领过即算），所以取图统计而不在这里另数
		st, err := t.graph.Stats(ctx, taskID)
		if err != nil {
			return registry.ToolResult{Error: fmt.Sprintf("load stats: %v", err)}, nil
		}
		b.WriteString(actionBudgetLine(st.ExecutedActions, t.actionBudget))
	}

	return registry.ToolResult{Output: b.String()}, nil
}
