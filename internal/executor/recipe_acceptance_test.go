package executor

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/bus"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/llmtest"
	"github.com/V3teran/liusha/internal/reasontest"
	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/repro"
)

// pickyKind 是测试用的配方形状：recipe.ok 为真的配方机器才跑得起来。http 形状自己的规则在
// httprepro 包测（那边有归一化与复现门的对照表）；这里验的是执行者的验收：注册表拒绝的配方，
// 错误要回到写配方的模型手里。
type pickyKind struct{}

func (pickyKind) Name() string                                 { return "picky" }
func (pickyKind) Recognizes(f map[string]json.RawMessage) bool { return len(f["probe"]) > 0 }
func (pickyKind) Example() string                              { return `{"kind":"picky","recipe":{"ok":true},"assert":{}}` }
func (pickyKind) RecipeContract() string                       { return `### kind = "picky"：recipe.ok 须为 true` }
func (pickyKind) EvidenceContract() string                     { return "- **kind = \"picky\"**：测试证据" }
func (pickyKind) Normalize(f map[string]json.RawMessage) (json.RawMessage, json.RawMessage, error) {
	var recipe struct {
		OK bool `json:"ok"`
	}
	if err := json.Unmarshal(f["recipe"], &recipe); err != nil || !recipe.OK {
		return nil, nil, errors.New("picky 配方的 recipe.ok 须为 true")
	}
	return f["recipe"], f["assert"], nil
}

const (
	pickyBad   = `{"category":"hypothesis","statement":"GET /api/items 无需登录","reasoning":"r","priority":"info","repro":{"kind":"picky","recipe":{"ok":false},"assert":{}}}`
	pickyGood  = `{"category":"hypothesis","statement":"GET /api/items 无需登录","reasoning":"r","priority":"info","repro":{"kind":"picky","recipe":{"ok":true},"assert":{}}}`
	accessFact = `{"category":"access","statement":"admin 会话可用","reasoning":"r"}`
)

// outputOf 拼一份带若干观察的执行终稿。
func outputOf(observations ...string) string {
	return `{"status":"completed","summary":"做完","observations":[` + strings.Join(observations, ",") + `]}`
}

// 终稿验收带上配方：将落成假设的观察，主张必须带配方，配方必须过配方形状注册表的归一化（与落图
// 时、复现门同一套校验）；不合格的一次列全——第几条观察、哪句主张、配方哪里不对。事实观察带的
// 配方不在这里验（落图时按类别丢弃）。
func TestFinalAnswerCheck_Recipes(t *testing.T) {
	e := NewEngine(EngineConfig{Logger: zerolog.Nop(), Repro: repro.NewRegistry(pickyKind{})})
	cases := []struct {
		name   string
		answer string
		passes bool
		wants  []string
	}{
		{name: "配方合格", answer: outputOf(accessFact, pickyGood), passes: true},
		{name: "漏写类别而带了配方，配方合格", passes: true,
			answer: outputOf(`{"statement":"匿名可读","reasoning":"r","repro":{"kind":"picky","recipe":{"ok":true},"assert":{}}}`)},
		{name: "事实带的配方不验", passes: true,
			answer: outputOf(`{"category":"access","statement":"会话可用","reasoning":"r","repro":{"kind":"picky","recipe":{"ok":false}}}`)},
		{name: "配方不合格",
			answer: outputOf(accessFact, pickyBad),
			wants:  []string{"第 2 条观察（主张「GET /api/items 无需登录」）复现配方不合格", "recipe.ok 须为 true"}},
		{name: "漏写类别而带了配方，配方不合格",
			answer: outputOf(`{"statement":"匿名可读","reasoning":"r","repro":{"kind":"picky","recipe":{"ok":false}}}`),
			wants:  []string{"第 1 条观察（主张「匿名可读」）复现配方不合格"}},
		{name: "主张没带配方",
			answer: outputOf(`{"category":"hypothesis","statement":"可读任意文件","reasoning":"r","priority":"high"}`),
			wants:  []string{"第 1 条观察（主张「可读任意文件」）是主张却没有复现配方"}},
		{name: "几条都不合格，一次列全",
			answer: outputOf(pickyBad, `{"category":"hypothesis","statement":"可读任意文件","reasoning":"r","priority":"high"}`, pickyGood),
			wants:  []string{"第 1 条观察", "第 2 条观察"}},
		{name: "取不到输出 JSON", answer: "都做完了。", wants: []string{"输出里没有 JSON 对象"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			answer := tc.answer
			if strings.HasPrefix(answer, "{") {
				answer = "说明文字在前也不影响。\n\n```json\n" + answer + "\n```"
			}
			err := e.finalAnswerCheck(answer)
			if tc.passes {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			for _, want := range tc.wants {
				assert.Contains(t, err.Error(), want)
			}
			if tc.name == "几条都不合格，一次列全" {
				assert.NotContains(t, err.Error(), "第 3 条观察", "合格的那条不列")
			}
		})
	}
}

// recipeRun 造一个待执行的动作，模型由 model 扮演，认领并跑完这一个动作。配上记录型讲述者：
// 模型调用走生产的流式路径。
func recipeRun(t *testing.T, model *llmtest.Model) (*explorationgraph.Store, *reasontest.Tap) {
	t.Helper()
	graph := explorationgraph.NewMemoryStore()
	tap := reasontest.New()
	const taskID = "t-recipe"
	// 内存图里动作由测试直接落图并留在待执行（生产里由规划者排出，派发时认领）
	open := explorationgraph.StateOpen
	_, err := graph.CreateNode(context.Background(), explorationgraph.Node{
		ID: "act-1", TaskID: taskID, Kind: core.KindAction, State: &open,
		Content: json.RawMessage(`{"instruction":"列出接口是否需要登录"}`),
	})
	require.NoError(t, err)
	tools := registry.New()
	tools.Register(&echoTool{})
	engine := NewEngine(EngineConfig{
		Router: model.Router(t), Narrator: tap, Graph: graph, AgentRunID: testRunID, Charter: "章程", Logger: zerolog.Nop(),
		Registry: NewRegistry(tools), FunctionTools: []string{"*"}, Repro: repro.NewRegistry(pickyKind{}),
	})
	agent := NewAgent(AgentConfig{TaskID: taskID, AgentRunID: testRunID, Graph: graph, Executor: engine,
		EventBus: bus.New(context.Background()), Logger: zerolog.Nop()})
	require.NoError(t, agent.executeAction(context.Background(), claimed(t, agent, graph, "act-1")))
	return graph, tap
}

// 执行者交终稿时配方机器跑不起来：带着原因请模型重述一次——哪条主张、哪里不对——重述的终稿成为
// 最终输出，落图的是改对之后的配方。此前不合格的配方只记一条日志就落图，执行者已经收工，
// 主张在复现门被判死，没人知道错在哪。
func TestExecute_BrokenRecipeIsRestatedOnce(t *testing.T) {
	model := llmtest.New().
		Reply("做完了。\n\n```json\n" + outputOf(pickyBad) + "\n```").
		Reply(outputOf(pickyGood))
	graph, tap := recipeRun(t, model)

	calls := model.Calls()
	require.Len(t, calls, 2, "不合格的终稿退回重述一次")
	// 第一版终稿逐片到了讲述者这里（模型调用走的是流式路径）；重述那一次是收尾调用，运行时不
	// 走流式：它的正文不产生增量，只随这一轮的终稿到达。
	assert.Equal(t, "做完了。\n\n```json\n"+outputOf(pickyBad)+"\n```", tap.Text())
	require.Len(t, tap.Rounds(), 1, "重述属于同一轮")
	assert.Contains(t, tap.Rounds()[0].Summary, "执行完成")
	ask := calls[1].Messages[len(calls[1].Messages)-1]
	assert.Equal(t, llm.RoleUser, ask.Role)
	assert.Contains(t, ask.Content, "上一版终稿没通过验收（第 1 条观察（主张「GET /api/items 无需登录」）复现配方不合格：")
	assert.Contains(t, ask.Content, "recipe.ok 须为 true")
	assert.Contains(t, ask.Content, `kind = "picky"`, "重述时重申输出契约")

	hyps, err := graph.ListHypotheses(context.Background(), "t-recipe", explorationgraph.VerificationPending, 0)
	require.NoError(t, err)
	require.Len(t, hyps, 1)
	assert.Contains(t, string(hyps[0].Content), `"ok":true`, "落图的是重述之后改对的配方")
}

// 重述后配方仍不合格：终稿原样交付，观察照常落图（带着原样的配方），由复现门终局——不因为配方
// 把动作判成失败，也不再多问第三次。
func TestExecute_RecipeStillBrokenAfterRestateIsHarvestedAsIs(t *testing.T) {
	model := llmtest.New().Reply(outputOf(pickyBad)).Reply(outputOf(pickyBad))
	graph, _ := recipeRun(t, model)

	assert.Len(t, model.Calls(), 2, "只重述一次")
	hyps, err := graph.ListHypotheses(context.Background(), "t-recipe", explorationgraph.VerificationPending, 0)
	require.NoError(t, err)
	require.Len(t, hyps, 1, "观察照常落图，等复现门处置")
	assert.Contains(t, string(hyps[0].Content), `"ok":false`)
}
