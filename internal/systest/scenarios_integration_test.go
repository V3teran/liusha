//go:build integration

package systest

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/config"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/llmtest"
	"github.com/V3teran/liusha/internal/proxy"
	"github.com/V3teran/liusha/internal/worker"
)

// actionDoneMarker 是执行者汇报观察里带的标记：规划者的输入里出现它，说明动作已坐实，收尾。
const actionDoneMarker = "SYSTEST-ACTION-DONE"

// messagesText 把一次调用的全部消息内容拼起来（脚本按内容里的线索决定应答，不按调用次数——
// 暂停/停机之后重投的新 run 会再次从规划开始，按次数数就数岔了）。
func messagesText(call llmtest.Call) string {
	var b strings.Builder
	for _, m := range call.Messages {
		b.WriteString(m.Content)
		b.WriteString("\n")
	}
	return b.String()
}

// drivenScript 是一套「按图面状态应答」的脚本：规划者见到完成标记才收尾、否则排一条
// echo 动作；执行者首轮跑命令、动作被重做（输入带着「此前执行过」）时直接汇报；
// 监察者放行；其余角色给一段无害文本。
func drivenScript() llmtest.Step {
	return func(call llmtest.Call) (llm.Response, error) {
		text := messagesText(call)
		switch call.Role {
		case llm.CallPlanner:
			// 动作已在图上（在办/已完成）时不再排同一个：完成标记见了就收尾；只有指令没有
			// 标记说明动作还在办（重投续跑的常态），报告 Idle 等执行者把它做完——运行协调器
			// 等图面落定后会再叫规划者。
			const instruction = "运行 echo systest-run 并把输出写进报告"
			switch {
			case strings.Contains(text, actionDoneMarker):
				return reply("stop", `{"should_continue":false,"reasoning":"动作已坐实，收尾"}`), nil
			case strings.Contains(text, instruction):
				return reply("stop", `{"should_continue":false,"reasoning":"动作已在办，等它落定"}`), nil
			default:
				return reply("stop", `{"should_continue":true,"actions":[`+
					`{"instruction":"`+instruction+`","complexity":"simple"}]}`), nil
			}
		case llm.CallExecutor:
			// 本轮历史里已有工具结果（命令跑过了），或动作带着重做备注（被打断后交还重做），
			// 都直接汇报；否则执行命令。
			ran := false
			for _, m := range call.Messages {
				if m.Role == llm.RoleTool {
					ran = true
					break
				}
			}
			if ran || strings.Contains(text, "## 这个动作此前执行过") {
				return reply("stop", `{"status":"completed","summary":"命令已执行，按真实输出汇报","observations":[`+
					`{"category":"access","statement":"`+actionDoneMarker+` echo 可用"}]}`), nil
			}
			return llm.Response{
				Content: "先跑一条命令",
				ToolCalls: []llm.ToolCall{{
					ID: "call_1", Name: "command_run",
					Arguments: []byte(`{"command":"echo systest-run","timeout_seconds":10}`),
				}},
				FinishReason: "tool_calls",
			}, nil
		case llm.CallEvaluator:
			return reply("stop", `{"verdict":"inconclusive","reasoning":"场景脚本：没有待验证的假设"}`), nil
		case llm.CallMonitor:
			return reply("stop", `{"reasoning":"场景脚本放行","objections":[]}`), nil
		case llm.CallAssistant, llm.CallCompaction, llm.CallDistill:
			// 意图分类是 assistant 角色的单分类调用（系统提示写着「分类器」）：答裸标签 action，
			// 让点名指令走正式入口；其余（标题生成、提问回答）只要一段文本。
			if len(call.Messages) > 0 && strings.Contains(call.Messages[0].Content, "分类器") {
				return reply("stop", "action"), nil
			}
			return reply("stop", "系统测试场景"), nil
		default:
			return reply("stop", "系统测试场景"), nil
		}
	}
}

// dumpCallsOnFailure 在用例失败时转储模型调用清单（现场留给排查）。
func dumpCallsOnFailure(t *testing.T, st *Stack) {
	t.Helper()
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		for i, c := range st.Model.Calls() {
			t.Logf("调用 %d: role=%q", i, c.Role)
			if c.Role == llm.CallExecutor && len(c.Messages) > 0 {
				for _, m := range c.Messages {
					t.Logf("  执行者消息(role=%s): %.220s", m.Role, m.Content)
					for _, tc := range m.ToolCalls {
						t.Logf("  工具调用 %s args=%.160s", tc.Name, tc.Arguments)
					}
				}
			}
			if c.Role == llm.CallPlanner {
				// 每次规划调用都留下「最后一次输入」的开头：分得清是排动作、重述、追问还是收尾。
				// CI 的慢机器上规划者偶发多出一次调用，只看角色分不出是哪一条路。
				if len(c.Messages) > 0 {
					last := c.Messages[len(c.Messages)-1]
					t.Logf("  规划输入: %d 条消息，最后一条(role=%s): %.200s", len(c.Messages), last.Role, last.Content)
				} else {
					t.Log("  规划输入: 没有消息")
				}
				if text := messagesText(c); strings.Contains(text, actionDoneMarker) {
					at := strings.Index(text, actionDoneMarker)
					lo, hi := max(0, at-120), min(len(text), at+160)
					t.Logf("  规划输入含标记，上下文: %q", text[lo:hi])
				}
			}
		}
	})
}

// withScripts 给假模型排 n 步同一段脚本（每步可应答一次调用）。
func withScripts(st *Stack, n int) {
	for range n {
		st.Model.Then(drivenScript())
	}
}

// countRole 数某角色被调用的次数。
func countRole(st *Stack, role llm.CallRole) int {
	n := 0
	for _, c := range st.Model.Calls() {
		if c.Role == role {
			n++
		}
	}
	return n
}

// waitFor 轮询到条件成立或超时。
func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("等待超时：%s", what)
}

// tryWait 轮询到条件成立；超时返回 false（不失败）——调用方要现场时用它。
func tryWait(t *testing.T, timeout time.Duration, cond func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(200 * time.Millisecond)
	}
	return false
}

// runState 查 run 行状态与任务行的暂停标记。
func runState(t *testing.T, st *Stack, taskID string) (string, bool) {
	t.Helper()
	var runStatus string
	var paused bool
	require.NoError(t, st.Pool.QueryRow(t.Context(),
		`SELECT r.status, t.paused FROM agent_run r JOIN task t ON t.id=r.task_id
		 WHERE r.task_id=$1 ORDER BY r.created_at DESC LIMIT 1`, taskID).Scan(&runStatus, &paused))
	return runStatus, paused
}

// 暂停与继续走真实的控制面：暂停写任务行、运行中的循环观察到就收场；继续重投新 run
// 从探索图续跑，动作被重做的执行者直接按既有输出汇报，任务照常收敛。
func TestScenario_PauseResumeConverges(t *testing.T) {
	st := Start(t)
	dumpCallsOnFailure(t, st)
	withScripts(st, 200)
	st.Login(t)
	st.ConfigureRoles(t, llm.CallPlanner, llm.CallExecutor, llm.CallEvaluator, llm.CallMonitor,
		llm.CallAssistant, llm.CallCompaction, llm.CallDistill)

	_, id := st.Dispatch(t, "暂停续跑场景", "对 127.0.0.1 做一次最小连通性确认并汇报")

	// 跑到执行者把命令真正执行过：工具调用记录里的输出含 echo 的真实结果
	// （失败的调用也记行，只数行数证明不了沙盒工作过）。
	waitFor(t, "执行者执行命令", 2*time.Minute, func() bool {
		var n int
		_ = st.Pool.QueryRow(t.Context(),
			`SELECT count(*) FROM tool_invocation i JOIN tool_output o ON o.digest=i.output_digest
			 WHERE i.tool_name='command_run' AND o.content LIKE '%systest-run%'`).Scan(&n)
		return n > 0
	})

	code, body := st.Do(t, "POST", "/api/tasks/"+id+"/control", map[string]any{"action": "pause"})
	require.Equal(t, 200, code, "暂停: %v", body)
	waitFor(t, "任务行带暂停标记", 30*time.Second, func() bool {
		_, paused := runState(t, st, id)
		return paused
	})

	code, body = st.Do(t, "POST", "/api/tasks/"+id+"/control", map[string]any{"action": "resume"})
	require.Equal(t, 200, code, "继续: %v", body)
	waitFor(t, "暂停标记清掉", 30*time.Second, func() bool {
		_, paused := runState(t, st, id)
		return !paused
	})

	status := st.WaitTaskStatus(t, id, 3*time.Minute)
	if status != "completed" {
		for i, c := range st.Model.Calls() {
			t.Logf("调用 %d: role=%q", i, c.Role)
			if c.Role == llm.CallExecutor && len(c.Messages) > 0 {
				for _, m := range c.Messages {
					t.Logf("  执行者消息(role=%s): %.220s", m.Role, m.Content)
					for _, tc := range m.ToolCalls {
						t.Logf("  工具调用 %s args=%.160s", tc.Name, tc.Arguments)
					}
				}
			}
			if c.Role == llm.CallPlanner {
				// 每次规划调用都留下「最后一次输入」的开头：分得清是排动作、重述、追问还是收尾。
				// CI 的慢机器上规划者偶发多出一次调用，只看角色分不出是哪一条路。
				if len(c.Messages) > 0 {
					last := c.Messages[len(c.Messages)-1]
					t.Logf("  规划输入: %d 条消息，最后一条(role=%s): %.200s", len(c.Messages), last.Role, last.Content)
				} else {
					t.Log("  规划输入: 没有消息")
				}
				if text := messagesText(c); strings.Contains(text, actionDoneMarker) {
					at := strings.Index(text, actionDoneMarker)
					lo, hi := max(0, at-120), min(len(text), at+160)
					t.Logf("  规划输入含标记，上下文: %q", text[lo:hi])
				}
			}
		}
	}
	require.Equal(t, "completed", status, "续跑应收敛；组件错误: %v", st.failures())
	var ending string
	require.NoError(t, st.Pool.QueryRow(t.Context(),
		`SELECT ending FROM task WHERE id=$1`, id).Scan(&ending))
	require.Equal(t, "converged", ending)
}

// 停止落终态带原因；停止后立刻续接，任务重开、被中断的动作重做后照常收敛。
func TestScenario_StopThenReopen(t *testing.T) {
	st := Start(t)
	dumpCallsOnFailure(t, st)
	withScripts(st, 200)
	st.Login(t)
	st.ConfigureRoles(t, llm.CallPlanner, llm.CallExecutor, llm.CallEvaluator, llm.CallMonitor,
		llm.CallAssistant, llm.CallCompaction, llm.CallDistill)

	_, id := st.Dispatch(t, "停止续接场景", "对 127.0.0.1 做一次最小连通性确认并汇报")
	waitFor(t, "执行者执行命令", 2*time.Minute, func() bool {
		var n int
		_ = st.Pool.QueryRow(t.Context(),
			`SELECT count(*) FROM tool_invocation i JOIN tool_output o ON o.digest=i.output_digest
			 WHERE i.tool_name='command_run' AND o.content LIKE '%systest-run%'`).Scan(&n)
		return n > 0
	})

	code, body := st.Do(t, "POST", "/api/tasks/"+id+"/control", map[string]any{"action": "stop"})
	require.Equal(t, 200, code, "停止: %v", body)
	waitFor(t, "任务落 aborted", 30*time.Second, func() bool {
		code, body := st.Do(t, "GET", "/api/tasks/"+id, nil)
		require.Equal(t, 200, code)
		status, _ := body["status"].(string)
		return status == "aborted"
	})
	var ending string
	require.NoError(t, st.Pool.QueryRow(t.Context(),
		`SELECT ending FROM task WHERE id=$1`, id).Scan(&ending))
	require.Equal(t, "stopped", ending, "人停止的结束原因")

	// 停止后立刻续接：控制口的继续对终态任务是冲突（409）；续接走会话——点名执行者的
	// 指令把任务重开（assignFromMessage：任务已结束则重开续接），被中断的动作重做后照常收敛。
	var convID string
	require.NoError(t, st.Pool.QueryRow(t.Context(),
		`SELECT id FROM conversation WHERE task_id=$1`, id).Scan(&convID))
	code, body = st.Do(t, "POST", "/api/conversations/"+convID+"/messages", map[string]any{
		"content":  "继续做刚才没做完的连通性确认",
		"mentions": []string{"executor"},
	})
	require.Equal(t, 200, code, "会话里续接: %v", body)
	waitFor(t, "任务重开为 active", 30*time.Second, func() bool {
		return taskStatus(t, st, id) == "active"
	})
	status := st.WaitTaskStatus(t, id, 3*time.Minute)
	require.Equal(t, "completed", status, "续接后应收敛；组件错误: %v", st.failures())
}

// runner 停机重启：在途 run 随停机中断、任务保持 active；新 runner 的运行恢复器把搁浅
// 任务重投，从探索图续跑到收敛。
func TestScenario_RunnerRestartRecovers(t *testing.T) {
	st := Start(t, func(c *config.AppConfig) {
		c.Runner.RunRecoveryIntervalSeconds = 1
		c.Runner.RunRecoveryTimeoutSeconds = 3
	})
	withScripts(st, 200)
	st.Login(t)
	st.ConfigureRoles(t, llm.CallPlanner, llm.CallExecutor, llm.CallEvaluator, llm.CallMonitor,
		llm.CallAssistant, llm.CallCompaction, llm.CallDistill)

	_, id := st.Dispatch(t, "停机续跑场景", "对 127.0.0.1 做一次最小连通性确认并汇报")
	waitFor(t, "规划已开始", 2*time.Minute, func() bool { return countRole(st, llm.CallPlanner) >= 1 })

	// 第一份 runner 按生产停机顺序退出；任务行保持 active。
	st.StopRunner(t)
	require.Equal(t, "active", taskStatus(t, st, id), "停机只中断运行，不动任务行")

	// 起第二份 runner：运行恢复器把搁浅任务重投。
	st.StartRunner(t)
	status := st.WaitTaskStatus(t, id, 3*time.Minute)
	if status != "completed" {
		var note string
		_ = st.Pool.QueryRow(t.Context(),
			`SELECT coalesce(ending_note,'') FROM task WHERE id=$1`, id).Scan(&note)
		t.Logf("结局备注: %s", note)
		rows, _ := st.Pool.Query(t.Context(),
			`SELECT status, coalesce(note,''), to_char(created_at,'HH24:MI:SS') FROM agent_run WHERE task_id=$1 ORDER BY created_at`, id)
		for rows.Next() {
			var rs, note, at string
			_ = rows.Scan(&rs, &note, &at)
			t.Logf("run: status=%s at=%s note=%.120s", rs, at, note)
		}
		rows.Close()
		for i, c := range st.Model.Calls() {
			t.Logf("调用 %d: role=%q", i, c.Role)
			if c.Role == llm.CallExecutor && len(c.Messages) > 0 {
				last := c.Messages[len(c.Messages)-1]
				t.Logf("  执行者末条(role=%s): %.160s", last.Role, last.Content)
			}
		}
	}
	require.Equal(t, "completed", status, "重启后应续跑收敛；组件错误: %v", st.failures())
	var ending string
	require.NoError(t, st.Pool.QueryRow(t.Context(),
		`SELECT ending FROM task WHERE id=$1`, id).Scan(&ending))
	require.Equal(t, "converged", ending)
}

func taskStatus(t *testing.T, st *Stack, id string) string {
	t.Helper()
	code, body := st.Do(t, "GET", "/api/tasks/"+id, nil)
	require.Equal(t, 200, code)
	status, _ := body["status"].(string)
	return status
}

// 代理捕获流量自动建任务：快照进 Stream → 摄入器按主机攒批达阈值 → 建代理捕获任务
// （审计 system）→ 四个智能体照常把它分析到收敛。
func TestScenario_ProxyCaptureSpawnsTask(t *testing.T) {
	st := Start(t, func(c *config.AppConfig) {
		c.Ingestor = config.IngestorConfig{AggregateBatchSize: 2, AggregateWindowSeconds: 3600}
	})
	withScripts(st, 200)
	st.Login(t)
	st.ConfigureRoles(t, llm.CallPlanner, llm.CallExecutor, llm.CallEvaluator, llm.CallMonitor,
		llm.CallAssistant, llm.CallCompaction, llm.CallDistill)

	// 模拟代理的责任链放行：两条同一主机的快照进 Stream（达攒批阈值 2）。
	rdb := redis.NewClient(&redis.Options{Addr: st.RedisAddr()})
	t.Cleanup(func() { _ = rdb.Close() })
	for range 2 {
		raw, err := json.Marshal(proxy.TrafficSnapshot{
			Source: "external", Host: "capture.example.com", Method: "GET", Scheme: "http",
			URI: "/login", Path: "/login", StatusCode: 200, Timestamp: time.Now(),
		})
		require.NoError(t, err)
		require.NoError(t, rdb.XAdd(t.Context(), &redis.XAddArgs{
			Stream: proxy.TrafficStream,
			Values: map[string]any{"snap": string(raw)},
		}).Err())
	}

	// 代理捕获的任务建出来并落审计（审计在目标定稿之后才写：等任务行会查到空，等审计行才稳）。
	var taskID, actor string
	waitFor(t, "代理捕获任务建成并落审计", 2*time.Minute, func() bool {
		if st.Pool.QueryRow(t.Context(), `SELECT t.id FROM task t
			JOIN assignment a ON a.id=t.assignment_id WHERE a.source='proxy' LIMIT 1`).Scan(&taskID) != nil {
			return false
		}
		return st.Pool.QueryRow(t.Context(),
			`SELECT actor FROM audit_log WHERE action='task.create' AND target_id=$1`, taskID).Scan(&actor) == nil
	})
	require.Equal(t, "system", actor, "代理捕获自动建任务的操作者是 system")

	status := st.WaitTaskStatus(t, taskID, 3*time.Minute)
	require.Equal(t, "completed", status, "代理捕获任务应照常收敛；组件错误: %v", st.failures())
}

// 多副本：两份 runner 共用一个队列与库，任务只被其中一份执行（调用计数与单副本一致），
// 存活心跳与运行恢复器不互相打架。
func TestScenario_TwoRunnersExecuteOnce(t *testing.T) {
	st := Start(t, func(c *config.AppConfig) {
		c.Runner.RunRecoveryIntervalSeconds = 2
	})
	dumpCallsOnFailure(t, st)
	withScripts(st, 200)
	st.Login(t)
	st.ConfigureRoles(t, llm.CallPlanner, llm.CallExecutor, llm.CallEvaluator, llm.CallMonitor,
		llm.CallAssistant, llm.CallCompaction, llm.CallDistill)
	st.StartRunner(t)

	// 每份副本还会登记一台回应消费者，不能把它计作第二台任务消费者。
	inspector := asynq.NewInspector(asynq.RedisClientOpt{Addr: st.RedisAddr()})
	t.Cleanup(func() { require.NoError(t, inspector.Close()) })
	active := func() int {
		t.Helper()
		servers, err := inspector.Servers()
		require.NoError(t, err)
		n := 0
		for _, server := range servers {
			if server.Status == worker.RunnerStatusActive && server.Queues[worker.RoleAgent.Queue()] > 0 {
				n++
			}
		}
		return n
	}
	waitFor(t, "两份任务消费者均已登记", 30*time.Second, func() bool {
		require.Empty(t, st.failures())
		return active() == 2
	})

	_, id := st.Dispatch(t, "多副本场景", "对 127.0.0.1 做一次最小连通性确认并汇报")
	status := st.WaitTaskStatus(t, id, 3*time.Minute)
	require.Equal(t, "completed", status, "组件错误: %v", st.failures())
	require.Empty(t, st.failures(), "不能让一份副本提前退出，由另一份独自跑完测试")
	require.Equal(t, 2, active(), "完成时两份任务消费者仍应在线")

	// 调用次数本身不能证明只执行了一轮：副本停机后重投也可能在次数上限内。
	var runs int
	err := st.Pool.QueryRow(t.Context(), `SELECT count(*) FROM agent_run WHERE task_id=$1`, id).Scan(&runs)
	require.NoError(t, err)
	require.Equal(t, 1, runs, "双副本不应中断重投")
	require.LessOrEqual(t, countRole(st, llm.CallPlanner), 2, "规划至多两次（排动作、收尾）")
	require.LessOrEqual(t, countRole(st, llm.CallExecutor), 3, "执行至多三次（调工具、汇报；CI 偶发重做）")
	require.LessOrEqual(t, countRole(st, llm.CallMonitor), 2, "监察至多两次（收尾复核）")
	require.Positive(t, countRole(st, llm.CallPlanner))
	require.Positive(t, countRole(st, llm.CallExecutor))
	require.Positive(t, countRole(st, llm.CallMonitor))
}
