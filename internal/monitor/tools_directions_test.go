package monitor

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/monitor/metrics"
)

// directionGraph 建一张有方向的图：根目标 root；方向 d1（进行中）名下一个已结束、一个在办的动作；
// 方向 d-done（走到头）；根目标名下一个在办的动作。
func directionGraph(t *testing.T) *explorationgraph.Store {
	t.Helper()
	store := explorationgraph.NewMemoryStore()
	ctx := context.Background()
	open := explorationgraph.StateOpen
	seed := func(n explorationgraph.Node, edges ...explorationgraph.Edge) {
		t.Helper()
		for i := range edges {
			edges[i].TaskID, edges[i].CreatedAt = "t1", time.Now()
		}
		require.NoError(t, store.CreateNodeWithEdges(ctx, n, edges))
	}
	seed(explorationgraph.Node{ID: "root", TaskID: "t1", Kind: core.KindObjective, State: &open,
		SourceType: explorationgraph.SourceUser, Content: []byte(`{"description":"摸清目标"}`), CreatedAt: time.Now().Add(-time.Hour)})
	seed(explorationgraph.Node{ID: "d1", TaskID: "t1", Kind: core.KindObjective, State: &open,
		SourceType: explorationgraph.SourcePlanner, Content: []byte(`{"description":"打访问控制"}`), CreatedAt: time.Now().Add(-50 * time.Minute)})
	exhausted := explorationgraph.StateExhausted
	seed(explorationgraph.Node{ID: "d-done", TaskID: "t1", Kind: core.KindObjective, State: &exhausted, StateReason: ptr("能做的都做了"),
		SourceType: explorationgraph.SourcePlanner, Content: []byte(`{"description":"打文件包含"}`), CreatedAt: time.Now().Add(-40 * time.Minute)})
	done, running := explorationgraph.StateCompleted, explorationgraph.StateRunning
	at := time.Now().Add(-10 * time.Minute)
	seed(explorationgraph.Node{ID: "a-done", TaskID: "t1", Kind: core.KindAction, State: &done,
		SourceType: explorationgraph.SourcePlanner, Content: []byte(`{"instruction":"越权读订单"}`), CreatedAt: at, UpdatedAt: at},
		explorationgraph.Edge{SrcID: "d1", Rel: explorationgraph.RelGenerates, DstID: "a-done"})
	seed(explorationgraph.Node{ID: "a-running", TaskID: "t1", Kind: core.KindAction, State: &running,
		SourceType: explorationgraph.SourcePlanner, Content: []byte(`{"instruction":"越权改资料"}`), CreatedAt: at, UpdatedAt: at},
		explorationgraph.Edge{SrcID: "d1", Rel: explorationgraph.RelGenerates, DstID: "a-running"})
	seed(explorationgraph.Node{ID: "a-root", TaskID: "t1", Kind: core.KindAction, State: &open,
		SourceType: explorationgraph.SourcePlanner, Content: []byte(`{"instruction":"摸对象面"}`), CreatedAt: at, UpdatedAt: at},
		explorationgraph.Edge{SrcID: "root", Rel: explorationgraph.RelGenerates, DstID: "a-root"})
	return store
}

func ptr(s string) *string { return &s }

// 监察者判断「路线收窄」要看方向与路线的宽度：全局状态按创建先后列出方向（进行中的带着处境，
// 已关闭的带着类别与理由），并给出由图算出的宽度——在办的动作分属几条路线、最近结束的动作
// 分属几条路线、只有一条路线走了多久。
func TestTaskSurveyTool_ListsDirectionsAndBreadth(t *testing.T) {
	graph := directionGraph(t)
	tool := NewTaskSurveyTool(graph, "t1", metrics.NewCollector(graph, "t1"))
	out, err := tool.Execute(context.Background(), json.RawMessage(`{}`))
	require.NoError(t, err)
	require.Empty(t, out.Error)

	var state struct {
		Directions []DirectionView `json:"directions"`
		Breadth    BreadthView     `json:"breadth"`
	}
	require.NoError(t, json.Unmarshal([]byte(out.Output), &state))
	require.Len(t, state.Directions, 2)
	assert.Equal(t, DirectionView{ID: "d1", Description: "打访问控制", Open: true, AgeMinutes: 50,
		Actions: 2, InFlight: 1, LastProgressAgoMinutes: 10}, state.Directions[0])
	assert.Equal(t, DirectionView{ID: "d-done", Description: "打文件包含", Open: false,
		ClosureKind: "exhausted", ClosureReason: "能做的都做了"}, state.Directions[1])
	assert.Equal(t, BreadthView{Lines: 2, RecentLines: 1, SingleLineMinutes: 10}, state.Breadth)
}

// 路线收窄是可以请求重规划的功能障碍：理由带着类别与证据直达规划者。
func TestDecisionPublish_NarrowedLinesRequestReplan(t *testing.T) {
	graph := directionGraph(t)
	ctx := observedCtx(t, graph, "t1")
	planner := &replanRecorder{}
	tool := NewDecisionPublishTool(graph, planner, "t1")

	out, err := tool.Execute(ctx, decisionArgs(t, Decision{
		Type: DecisionRequestReplan, Problem: ProblemNarrowed, EvidenceIDs: []string{"a-running", "a-root"},
		Reason: "在办的动作都在打访问控制这一条路线上，对象面没人摸",
	}))
	require.NoError(t, err)
	require.Empty(t, out.Error)

	require.Len(t, planner.reasons, 1)
	assert.Equal(t, "路线收窄：在办的动作都在打访问控制这一条路线上，对象面没人摸（证据：a-running、a-root）", planner.reasons[0])
}
