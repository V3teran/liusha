//go:build integration

package systest

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/llmtest"
)

// 冒烟场景：首装 → 登录 → 配模型（统一假模型）→ 下发任务 → 四个智能体走完认知循环 →
// 任务以「规划收敛」结束。全链路都是生产的：HTTP API、队列、沙盒执行、模型路由与协议
// 适配（走 llmtest 的真协议服务）。模型应答按角色给出，不依赖调用先后。
func TestSmoke_InstallConfigureDispatchConverge(t *testing.T) {
	st := Start(t)
	var scriptLog []string
	var mu sync.Mutex
	var plans, execs atomic.Int32 // 跨步共享：第几次规划/第几次执行决定应答内容
	// 脚本按调用次数消费：放宽到冒烟用不完的步数，每一步都是同一个按角色应答的函数。
	for range 200 {
		st.Model.Then(roleScript(&plans, &execs, &scriptLog, &mu))
	}
	st.Login(t)

	// 配模型：每个角色一个假模型成员，地址带着角色后缀——llmtest 按它认出调用替谁发的，
	// 脚本才能按角色应答。缺省池故意不配：没被冒烟覆盖到的角色会 loudly 失败，而不是
	// 拿到一段谁都能过的文本。
	for _, role := range []llm.CallRole{llm.CallPlanner, llm.CallExecutor, llm.CallEvaluator, llm.CallMonitor, llm.CallAssistant, llm.CallCompaction, llm.CallDistill} {
		provider := fmt.Sprintf("fake-%s", role)
		code, body := st.Do(t, "POST", "/api/models/providers", map[string]any{
			"code": provider, "type": llm.ProviderTypeOpenAIChatCompletions,
			"base_url": st.Model.Server(t).URL + "/" + string(role), "default_model": "llmtest-model",
			"api_key": "llmtest-key", "context_window": 200000, "max_tokens": 4096,
			"supports_tools": true, "enabled": true, "display_name": "系统测试假模型·" + string(role),
		})
		require.Equal(t, 200, code, "建 provider %s: %v", role, body)
		code, body = st.Do(t, "PUT", "/api/models/pools/"+string(role), map[string]any{
			"members": []map[string]any{{"provider_code": provider, "tier": 1}},
		})
		require.Equal(t, 200, code, "配 %s 模型池: %v", role, body)
	}

	// 下发一个批次的任务。
	code, body := st.Do(t, "POST", "/api/tasks", map[string]any{
		"title":  "系统测试冒烟",
		"briefs": []string{"对 127.0.0.1 做一次最小连通性确认并汇报"},
	})
	require.Equal(t, 201, code, "下发任务: %v", body)
	assignmentID, _ := body["assignment_id"].(string)
	require.NotEmpty(t, assignmentID, "响应应带批次编号: %v", body)
	var id string
	require.NoError(t, st.Pool.QueryRow(t.Context(),
		`SELECT id FROM task WHERE assignment_id=$1`, assignmentID).Scan(&id), "任务已随批次建出")

	// 四个智能体在真实沙盒与假模型上走完循环：规划排一个动作 → 执行者在沙盒里跑
	// command_run → 汇报 → 规划收尾 → 监察者复核放行 → 任务完成。
	status := st.WaitTaskStatus(t, id, 3*time.Minute)
	if status != "completed" {
		// 现场留给排查：模型按角色调了几次、脚本各应答了什么。
		for i, c := range st.Model.Calls() {
			t.Logf("调用 %d: role=%q", i, c.Role)
		}
		for _, l := range scriptLog {
			t.Logf("脚本应答: %s", l)
		}
	}
	require.Equal(t, "completed", status, "任务应完成；组件错误: %v", st.failures())

	// 沙盒真实执行过命令：工具调用记录里的输出是 echo 的真实结果（观察文本出自脚本，
	// 不能证明沙盒工作过；真实输出才能）。
	var toolOutput string
	require.NoError(t, st.Pool.QueryRow(t.Context(),
		`SELECT o.content FROM tool_invocation i JOIN tool_output o ON o.digest=i.output_digest
		 WHERE i.tool_name='command_run' LIMIT 1`).Scan(&toolOutput),
		"执行者的命令调用已记录（输出按内容寻址存 tool_output）")
	require.Contains(t, toolOutput, "systest", "沙盒应真实执行 echo 并把输出交回")

	// 结局是「规划收敛」，不是预算或超时。
	var ending string
	require.NoError(t, st.Pool.QueryRow(t.Context(),
		`SELECT ending FROM task WHERE id=$1`, id).Scan(&ending))
	require.Equal(t, "converged", ending)

	// 模型调用按角色计数：规划两次（排动作、收尾），执行两次（调工具、汇报），
	// 监察一次（收尾复核）；没有假设可验证，评估者不被叫到。
	var planner, executor, monitor int
	for _, c := range st.Model.Calls() {
		switch c.Role {
		case llm.CallPlanner:
			planner++
		case llm.CallExecutor:
			executor++
		case llm.CallMonitor:
			monitor++
		}
	}
	require.Equal(t, 2, planner, "规划者应调用两次（排动作、收尾）")
	require.Equal(t, 2, executor, "执行者应调用两次（调工具、汇报）")
	require.Equal(t, 1, monitor, "监察者应只做一次收尾复核")
}

// roleScript 按角色应答：规划排一个动作之后收尾；执行者先调 command_run 再汇报；
// 监察者放行收尾。与调用先后无关。
func roleScript(plans, execs *atomic.Int32, log *[]string, mu *sync.Mutex) llmtest.Step {
	return func(call llmtest.Call) (llm.Response, error) {
		resp, err := roleAnswer(call, plans, execs)
		mu.Lock()
		*log = append(*log, fmt.Sprintf("role=%q err=%v content=%.60s", call.Role, err, resp.Content))
		mu.Unlock()
		return resp, err
	}
}

func roleAnswer(call llmtest.Call, plans, execs *atomic.Int32) (llm.Response, error) {
	switch call.Role {
	case llm.CallPlanner:
		if plans.Add(1) == 1 {
			return reply("stop", `{"should_continue":true,"actions":[`+
				`{"instruction":"在沙盒里运行 echo systest 并把输出写进报告","complexity":"simple"}]}`), nil
		}
		return reply("stop", `{"should_continue":false,"reasoning":"冒烟动作已完成，收尾"}`), nil
	case llm.CallExecutor:
		if execs.Add(1) == 1 {
			return llm.Response{
				Content: "先跑一条命令",
				ToolCalls: []llm.ToolCall{{
					ID: "call_1", Name: "command_run",
					Arguments: []byte(`{"command":"echo systest","timeout_seconds":10}`),
				}},
				FinishReason: "tool_calls",
			}, nil
		}
		return reply("stop",
			`{"status":"completed","summary":"echo 输出了 systest","observations":[`+
				`{"category":"access","statement":"沙盒里的 echo 可用，输出 systest"}]}`), nil
	case llm.CallEvaluator:
		// 没有假设可验证；万一被叫到，给一个不落结论的判定。
		return reply("stop", `{"verdict":"inconclusive","reasoning":"冒烟：没有待验证的假设"}`), nil
	case llm.CallMonitor:
		return reply("stop", `{"reasoning":"冒烟放行","objections":[]}`), nil
	case llm.CallAssistant, llm.CallCompaction, llm.CallDistill, "":
		// 会话标题、纪要蒸馏、经验沉淀都只要一段文本。
		return reply("stop", "系统测试冒烟"), nil
	default:
		return llm.Response{}, fmt.Errorf("冒烟脚本没有覆盖角色 %s 的调用", call.Role)
	}
}

func reply(finish string, content string) llm.Response {
	return llm.Response{Content: content, FinishReason: finish}
}
