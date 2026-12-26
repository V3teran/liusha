package planner

import (
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/llmtest"
	"github.com/V3teran/liusha/internal/reasontest"
)

// explorationgraphStore 是内存图（类型别名避免各用例直接引包名）。
type explorationgraphStore = explorationgraph.Store

// planEngine 起一个只差图的规划引擎：按角色接统一假模型，章程非空（系统提示词组装需要）。
func planEngine(t *testing.T, step llmtest.Step) (*Engine, *explorationgraph.Store) {
	t.Helper()
	store := explorationgraph.NewMemoryStore()
	_, err := store.CreateNode(t.Context(), revisionNode("root", core.KindObjective, explorationgraph.SourceUser, openState(), 0))
	require.NoError(t, err)
	m := llmtest.New()
	m.Then(step)
	return &Engine{router: m.Router(t), role: llm.CallPlanner, charter: "你是规划者。基于当前探索图排下一步动作。",
		maxIt: 5, logger: zerolog.Nop()}, store
}

// 规划走真实模型路径：脚本给一份排动作的规划 JSON，产出带动作的结论（动作草案与指令原样）。
func TestEngine_Plan_ProducesActionsThroughTheRealModelPath(t *testing.T) {
	engine, store := planEngine(t, func(call llmtest.Call) (llm.Response, error) {
		return llm.Response{Content: `{"should_continue":true,"actions":[` +
			`{"instruction":"对登录页做弱口令探测","complexity":"simple"}]}`, FinishReason: "stop"}, nil
	})

	out, err := engine.Plan(t.Context(), store, revisionTask, PlanRequest{FunctionTools: []string{"*"}})
	require.NoError(t, err)
	assert.False(t, out.WrapUp)
	require.Len(t, out.Actions, 1)
	assert.Equal(t, "对登录页做弱口令探测", out.Actions[0].Node.Instruction())
}

// 收尾：should_continue=false 是对任务的结论——开轮时开着的线索与方向都关闭，结论不带动作。
func TestEngine_Plan_WrapsUpWithoutActions(t *testing.T) {
	engine, store := planEngine(t, func(call llmtest.Call) (llm.Response, error) {
		return llm.Response{Content: `{"should_continue":false,"reasoning":"目标已达成，收尾"}`, FinishReason: "stop"}, nil
	})

	out, err := engine.Plan(t.Context(), store, revisionTask, PlanRequest{FunctionTools: []string{"*"}})
	require.NoError(t, err)
	assert.True(t, out.WrapUp)
	assert.Equal(t, "目标已达成，收尾", out.Reasoning)
	assert.Empty(t, out.Actions)
}

// 配上讲述者：规划的结论作为一轮终稿落到讲述者上（摘要写的是规划叙述，不是模型原文）。
func TestEngine_Plan_NarratesTheRound(t *testing.T) {
	tap := reasontest.New()
	engine, store := planEngine(t, func(call llmtest.Call) (llm.Response, error) {
		return llm.Response{Content: `{"should_continue":true,"actions":[` +
			`{"instruction":"对登录页做弱口令探测","complexity":"simple"}]}`, FinishReason: "stop"}, nil
	})
	engine.narrator = tap

	out, err := engine.Plan(t.Context(), store, revisionTask, PlanRequest{FunctionTools: []string{"*"}})
	require.NoError(t, err)
	require.Len(t, out.Actions, 1)
	rounds := tap.Rounds()
	require.Len(t, rounds, 1, "规划的结论作为一轮终稿落到讲述者")
	assert.Contains(t, rounds[0].Summary, "弱口令探测", "摘要是规划叙述")
}

// 模型交出的规划 JSON 不合法：验收不过、按重述机制再来一次也不合法——规划失败原样交还。
func TestEngine_Plan_InvalidPlanJSONIsAPlanningFailure(t *testing.T) {
	engine, store := planEngine(t, func(call llmtest.Call) (llm.Response, error) {
		return llm.Response{Content: "这不是 JSON，也带不出动作清单。", FinishReason: "stop"}, nil
	})

	_, err := engine.Plan(t.Context(), store, revisionTask, PlanRequest{FunctionTools: []string{"*"}})
	require.Error(t, err)
}
