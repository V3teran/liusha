package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/constants"
	"github.com/V3teran/liusha/internal/registry"
)

// actingEcho 是会作用到外部的工具替身：一次调用一个操作，参数原样计入；记下执行了几次。
type actingEcho struct {
	runs *atomic.Int32
}

func (actingEcho) Name() string            { return "command_run" }
func (actingEcho) ShortDesc() string       { return "执行命令" }
func (actingEcho) Desc() string            { return "执行命令" }
func (actingEcho) Schema() json.RawMessage { return json.RawMessage(`{}`) }
func (actingEcho) Timeout() time.Duration  { return time.Second }
func (a actingEcho) Execute(_ context.Context, args json.RawMessage) (registry.ToolResult, error) {
	a.runs.Add(1)
	return registry.ToolResult{Output: "执行了：" + string(args)}, nil
}
func (actingEcho) Operations(args json.RawMessage) ([]registry.Operation, error) {
	op, err := registry.ParamOperation("command_run", args)
	if err != nil {
		return nil, err
	}
	return []registry.Operation{op}, nil
}

// gateRules：H1 拦 rm。
var gateRules = []approval.Rule{{ID: "r1", Code: "H1", Name: "删文件", Enabled: true, Triggers: []approval.Trigger{{
	Tool: "command_run", Conditions: []approval.Condition{{Field: "command", Match: approval.MatchContains, Values: []string{"rm "}}},
}}}}

func gateWithHistory(history ...approval.Request) approval.Gate {
	return approval.Gate{
		Rules:     func(context.Context) ([]approval.Rule, error) { return gateRules, nil },
		Approvals: func(context.Context) ([]approval.Request, error) { return history, nil },
	}
}

func rmOp() registry.Operation {
	return registry.Operation{Tool: "command_run", Fields: map[string]string{"command": "rm -f a"}}
}

// callThrough 让 agent 经审批的门调用一次工具，返回结果与工具真正执行的次数。
func callThrough(t *testing.T, gate approval.Gate, agent string, tool registry.Tool, args string) (registry.ToolResult, int32) {
	t.Helper()
	return callThroughAs(t, gate, agent, whoWaits(agent), tool, args)
}

// whoWaits 是这个 agent 的运行在审批门前的做法，与 agentLifecycle 里的装配一致：规划者不停下来
// 等（交还的说明里叫「规划」），其余停下来等。
func whoWaits(agent string) string {
	if agent == constants.AgentCodePlanner {
		return "规划"
	}
	return ""
}

// callThroughAs 让 who 所说的那种运行调一次 tool（who 为空 = 停下来等的运行）。
func callThroughAs(t *testing.T, gate approval.Gate, agent, who string, tool registry.Tool, args string) (registry.ToolResult, int32) {
	t.Helper()
	var runs atomic.Int32
	if e, ok := tool.(actingEcho); ok {
		e.runs = &runs
		tool = e
	}
	next := registry.ExecuteFunc(func(ctx context.Context, tl registry.Tool, a []byte) (registry.ToolResult, error) {
		if _, ok := tl.(actingEcho); !ok {
			runs.Add(1)
		}
		return tl.Execute(ctx, a)
	})
	ctx := WithAgent(context.Background(), agent)
	if who != "" {
		ctx = WithApprovalNoWait(ctx, who)
	}
	res, err := newApprovalGate(gate, zerolog.Nop()).interceptor()(ctx, tool, []byte(args), next)
	require.NoError(t, err)
	return res, runs.Load()
}

func TestApprovalGateInterceptor(t *testing.T) {
	decidedAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	approved := approval.Request{ID: "ap-1", Status: approval.StatusApproved, DecidedAt: &decidedAt, Operations: []registry.Operation{rmOp()}}
	rejected := approval.Request{ID: "ap-2", Status: approval.StatusRejected, DecidedAt: &decidedAt, Operations: []registry.Operation{rmOp()},
		RuleCode: "H1", RuleName: "删文件", Note: "别删"}

	t.Run("监察者的只读调用直通，不看规则", func(t *testing.T) {
		res, runs := callThrough(t, approval.Gate{Rules: func(context.Context) ([]approval.Rule, error) {
			return nil, errors.New("不该读规则")
		}}, constants.AgentCodeMonitor, echoTool{}, `{}`)
		assert.Empty(t, res.Error)
		assert.EqualValues(t, 1, runs)
	})

	t.Run("执行者与评估者的只读调用也过门：操作是参数原样", func(t *testing.T) {
		readRule := approval.Gate{
			Rules: func(context.Context) ([]approval.Rule, error) {
				return []approval.Rule{{ID: "r2", Code: "H2", Name: "读密钥", Enabled: true, Triggers: []approval.Trigger{{
					Tool: echoTool{}.Name(), Conditions: []approval.Condition{{Field: "q", Match: approval.MatchContains, Values: []string{"secret"}}},
				}}}}, nil
			},
			Approvals: func(context.Context) ([]approval.Request, error) { return nil, nil },
		}
		for _, agent := range []string{constants.AgentCodeExecutor, constants.AgentCodeEvaluator} {
			res, runs := callThrough(t, readRule, agent, echoTool{}, `{"q":"secret","n":2}`)
			assert.Zero(t, runs, agent)
			require.NotEmpty(t, res.Suspend, agent)
			var s approval.Suspension
			require.NoError(t, json.Unmarshal(res.Suspend, &s))
			assert.Equal(t, []registry.Operation{{Tool: echoTool{}.Name(), Fields: map[string]string{"q": "secret", "n": "2"}}}, s.Operations)

			res, runs = callThrough(t, readRule, agent, echoTool{}, `{"q":"public"}`)
			assert.Empty(t, res.Suspend, agent)
			assert.EqualValues(t, 1, runs, agent)
		}
	})

	t.Run("监察者与身份不明的调用方不能做会作用到外部的调用", func(t *testing.T) {
		for _, agent := range []string{constants.AgentCodeMonitor, ""} {
			res, runs := callThrough(t, gateWithHistory(), agent, actingEcho{}, `{"command":"ls"}`)
			assert.Contains(t, res.Error, "只有执行者、评估者与规划者", agent)
			assert.Zero(t, runs, agent)
		}
	})

	t.Run("没有比中规则：照常执行", func(t *testing.T) {
		for _, agent := range []string{constants.AgentCodeExecutor, constants.AgentCodeEvaluator, constants.AgentCodePlanner} {
			res, runs := callThrough(t, gateWithHistory(), agent, actingEcho{}, `{"command":"ls"}`)
			assert.Empty(t, res.Error)
			assert.Empty(t, res.Suspend)
			assert.EqualValues(t, 1, runs)
		}
	})

	t.Run("人批准过同一个操作：照常执行", func(t *testing.T) {
		res, runs := callThrough(t, gateWithHistory(approved), constants.AgentCodeExecutor, actingEcho{}, `{"command":"rm -f a"}`)
		assert.Empty(t, res.Error)
		assert.Empty(t, res.Suspend)
		assert.EqualValues(t, 1, runs)
	})

	t.Run("比中规则、人没决定过：挂起，内容带调用、操作与规则", func(t *testing.T) {
		for _, agent := range []string{constants.AgentCodeExecutor, constants.AgentCodeEvaluator} {
			res, runs := callThrough(t, gateWithHistory(), agent, actingEcho{}, `{"command":"rm -f a"}`)
			assert.Zero(t, runs, "挂起的调用不执行")
			assert.Empty(t, res.Error)
			require.NotEmpty(t, res.Suspend)
			assert.Contains(t, res.Output, "比中 H1「删文件」")
			var s approval.Suspension
			require.NoError(t, json.Unmarshal(res.Suspend, &s))
			assert.Equal(t, "H1", s.Rule.Code)
			assert.Equal(t, "command_run", s.Call.Tool)
			assert.JSONEq(t, `{"command":"rm -f a"}`, string(s.Call.Arguments))
			assert.Equal(t, []registry.Operation{rmOp()}, s.Operations)
			assert.Contains(t, s.Reason, "command 包含 rm")
		}
	})

	t.Run("人驳回过同一个操作：不执行，交还人的理由", func(t *testing.T) {
		res, runs := callThrough(t, gateWithHistory(approved, func() approval.Request {
			r := rejected
			later := decidedAt.Add(time.Minute)
			r.DecidedAt = &later
			return r
		}()), constants.AgentCodeExecutor, actingEcho{}, `{"command":"rm -f a"}`)
		assert.Zero(t, runs)
		assert.Empty(t, res.Suspend)
		assert.Contains(t, res.Error, "人驳回过这个操作")
		assert.Contains(t, res.Error, "别删")
	})

	t.Run("规划者比中规则、人没决定过：不挂起也不执行，交还比中的规则与系统的处置", func(t *testing.T) {
		res, runs := callThrough(t, gateWithHistory(), constants.AgentCodePlanner, actingEcho{}, `{"command":"rm -f a"}`)
		assert.Zero(t, runs)
		assert.Empty(t, res.Suspend, "规划不停下来等人决定")
		assert.Contains(t, res.Error, "比中 H1「删文件」")
		assert.Contains(t, res.Error, "规划不停下来等")
		assert.NotContains(t, res.Error, "排成动作", "需要它就排成动作写在规划者章程里，交还的说明只陈述数据与机制")
	})

	t.Run("被点名之后的回应比中规则：同样不停下来等，交还比中的规则与系统的处置", func(t *testing.T) {
		// 回应轮以成员的身份跑（这里是执行者），但不占任务、不能挂起等人：比中规则的调用不做
		res, runs := callThroughAs(t, gateWithHistory(), constants.AgentCodeExecutor, "回应", actingEcho{}, `{"command":"rm -f a"}`)
		assert.Zero(t, runs)
		assert.Empty(t, res.Suspend, "回应不挂起")
		assert.Contains(t, res.Error, "比中 H1「删文件」")
		assert.Contains(t, res.Error, "回应不停下来等")

		res, runs = callThroughAs(t, gateWithHistory(approved), constants.AgentCodeExecutor, "回应", actingEcho{}, `{"command":"rm -f a"}`)
		assert.Empty(t, res.Error)
		assert.EqualValues(t, 1, runs, "人批准过的照常做")
	})

	t.Run("规划者：人批准过照常执行，驳回过不执行并交还理由", func(t *testing.T) {
		res, runs := callThrough(t, gateWithHistory(approved), constants.AgentCodePlanner, actingEcho{}, `{"command":"rm -f a"}`)
		assert.Empty(t, res.Error)
		assert.EqualValues(t, 1, runs)

		res, runs = callThrough(t, gateWithHistory(rejected), constants.AgentCodePlanner, actingEcho{}, `{"command":"rm -f a"}`)
		assert.Zero(t, runs)
		assert.Empty(t, res.Suspend)
		// 与执行者、评估者拿到的是同一句：只陈述人的决定与理由，不排出需要它的动作这一条写在规划者章程里
		assert.Equal(t, approval.DeniedNote(approval.Assessment{Outcome: approval.Denied, Decision: &rejected}), res.Error)
		assert.Contains(t, res.Error, "人驳回过这个操作")
		assert.Contains(t, res.Error, "别删")
		assert.NotContains(t, res.Error, "不要")
	})

	t.Run("规划者的只读调用同样过门：规则写到的工具谁调都拦", func(t *testing.T) {
		readRule := approval.Gate{
			Rules: func(context.Context) ([]approval.Rule, error) {
				return []approval.Rule{{ID: "r2", Code: "H2", Name: "读密钥", Enabled: true, Triggers: []approval.Trigger{{
					Tool: echoTool{}.Name(), Conditions: []approval.Condition{{Field: "q", Match: approval.MatchContains, Values: []string{"secret"}}},
				}}}}, nil
			},
			Approvals: func(context.Context) ([]approval.Request, error) { return nil, nil },
		}
		res, runs := callThrough(t, readRule, constants.AgentCodePlanner, echoTool{}, `{"q":"secret"}`)
		assert.Zero(t, runs)
		assert.Contains(t, res.Error, "比中 H2「读密钥」")

		res, runs = callThrough(t, readRule, constants.AgentCodePlanner, echoTool{}, `{"q":"public"}`)
		assert.Empty(t, res.Error)
		assert.EqualValues(t, 1, runs)
	})

	t.Run("读不到规则或人的决定：不执行", func(t *testing.T) {
		boom := errors.New("库不可用")
		for name, g := range map[string]approval.Gate{
			"规则": {Rules: func(context.Context) ([]approval.Rule, error) { return nil, boom }},
			"决定": {
				Rules:     func(context.Context) ([]approval.Rule, error) { return gateRules, nil },
				Approvals: func(context.Context) ([]approval.Request, error) { return nil, boom },
			},
		} {
			res, runs := callThrough(t, g, constants.AgentCodeExecutor, actingEcho{}, `{"command":"rm -f a"}`)
			assert.Zero(t, runs, name)
			assert.Contains(t, res.Error, "库不可用", name)
		}
	})

	// 取不出操作就比不了规则：不做，也不交给工具自己报错（工具若宽容了门解不开的写法，就绕过了审批）
	t.Run("参数取不出操作：不做", func(t *testing.T) {
		res, runs := callThrough(t, gateWithHistory(), constants.AgentCodeExecutor, actingEcho{}, `[1]`)
		assert.Zero(t, runs)
		assert.Contains(t, res.Error, "参数解析失败")
	})
}

// 拦截器在链上排在时间线的里层：被拦下的调用照常留两条事件，结果事件带 suspended；工具没有执行。
func TestApprovalGate_ChainWithTimeline(t *testing.T) {
	w, pub := &fakeTimelineWriter{}, &fakeTimelinePub{}
	reg := registry.New()
	reg.AddInterceptor(newToolTimelineEvents(w, pub, zerolog.Nop()).interceptor("conv-1"))
	reg.AddInterceptor(newApprovalGate(gateWithHistory(), zerolog.Nop()).interceptor())
	var runs atomic.Int32
	tool := reg.WrapTool(actingEcho{runs: &runs})

	res, err := tool.Execute(WithAgent(context.Background(), constants.AgentCodeExecutor), json.RawMessage(`{"command":"rm -f a"}`))
	require.NoError(t, err)
	require.NotEmpty(t, res.Suspend)
	assert.Zero(t, runs.Load())
	require.Len(t, w.metas, 2)
	var result struct {
		Kind      string `json:"kind"`
		Suspended bool   `json:"suspended"`
	}
	require.NoError(t, json.Unmarshal(w.metas[1], &result))
	assert.Equal(t, "tool_result", result.Kind)
	assert.True(t, result.Suspended)

	res, err = tool.Execute(WithAgent(context.Background(), constants.AgentCodeExecutor), json.RawMessage(`{"command":"ls"}`))
	require.NoError(t, err)
	assert.Empty(t, res.Suspend)
	assert.EqualValues(t, 1, runs.Load())
}
