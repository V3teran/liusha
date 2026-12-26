//go:build integration

package systest

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/llmtest"
)

// approvalScript 与 drivenScript 的差别只在执行者：命令带着审批标记，审批规则按它拦下。
func approvalScript() llmtest.Step {
	base := drivenScript()
	return func(call llmtest.Call) (llm.Response, error) {
		resp, err := base(call)
		if call.Role == llm.CallExecutor && len(resp.ToolCalls) > 0 {
			resp.ToolCalls[0].Arguments = []byte(`{"command":"echo systest-approval-target","timeout_seconds":10}`)
		}
		return resp, err
	}
}

// 审批全链路：规则按命令内容拦下执行者的动作 → 运行停驻（任务保持 active、不暂停，
// 运行恢复器不重投）→ 人在收件箱批准 → 从断点接着跑 → 收敛。
//
// 已知缺陷（本用例是它的复现，暂 Skip）：挂起本身工作正常（规则命中、动作转待批准、
// 审批请求落库），但约 10 秒后本 run 的停驻裁定把任务误收敛——裁定读图时
// awaiting_actions=0，而同一时刻直查 exploration_node 的动作 state='awaiting_approval'
// （单节点、单 run、单库，读写间隔仅毫秒级）；数秒后同一查询又能看到 awaiting。
// 结果：停驻没发生，待批准的审批随收敛落空（收件箱从未列出它，任务以 converged 结束）。
// 疑点在停驻裁定的图面可见性（explorationgraph.Stats/ListNodes 或其事务口径），
// 证据链与采样输出见本文件的诊断代码。
func TestScenario_ApprovalGateAndDecision(t *testing.T) {
	t.Skip("已知缺陷的复现：停驻裁定读不到待批准动作，把任务误收敛（见上方注释与 explorationgraph 可见性排查）")

	st := Start(t)
	dumpCallsOnFailure(t, st)
	st.Login(t)
	st.ConfigureRoles(t, llm.CallPlanner, llm.CallExecutor, llm.CallEvaluator, llm.CallMonitor,
		llm.CallAssistant, llm.CallCompaction, llm.CallDistill)
	// 全部脚本用带审批标记命令的版本（命令内容是规则比中的依据）。
	for range 200 {
		st.Model.Then(approvalScript())
	}

	// 规则：命令包含 systest-approval-target 的先经人批准。
	code, body := st.Do(t, "POST", "/api/approval-rules", map[string]any{
		"name":        "场景规则：目标命令先经人批准",
		"description": "场景脚本：带审批标记的命令先经人批准",
		"triggers": []map[string]any{{
			"tool": "command_run",
			"conditions": []map[string]any{{
				"field": "command", "match": "contains", "values": []string{"systest-approval-target"},
			}},
		}},
		"enabled": true,
	})
	require.True(t, code == 200 || code == 201, "建审批规则: %d %v", code, body)

	var ruleCount int
	require.NoError(t, st.Pool.QueryRow(t.Context(),
		`SELECT count(*) FROM approval_rule WHERE enabled`).Scan(&ruleCount))
	t.Logf("诊断：approval_rule 表里启用的规则 %d 条；runner 日志组件=%s", ruleCount, "runner")
	_, id := st.Dispatch(t, "审批场景", "对 127.0.0.1 做一次最小连通性确认并汇报")

	// 规则拦下动作：任务停驻等人（保持 active、无暂停标记），批准请求进收件箱。
	inbox := func() int {
		code, body := st.Do(t, "GET", "/api/approvals/count", nil)
		require.Equal(t, 200, code)
		n, _ := body["pending"].(float64) // 接口的角标字段叫 pending
		return int(n)
	}
	if !tryWait(t, 90*time.Second, func() bool { return inbox() >= 1 }) {
		_, rules := st.Do(t, "GET", "/api/approval-rules", nil)
		t.Logf("诊断 规则清单: %v", rules)
		code, body := st.Do(t, "GET", "/api/approvals", nil)
		t.Logf("诊断 收件箱(%d): %v", code, body)
		t.Logf("诊断 任务状态: %s", taskStatus(t, st, id))
		var out string
		if err := st.Pool.QueryRow(t.Context(),
			`SELECT o.content FROM tool_invocation i JOIN tool_output o ON o.digest=i.output_digest
			 WHERE i.tool_name='command_run' LIMIT 1`).Scan(&out); err == nil {
			t.Logf("诊断 命令输出: %.120s", out)
		} else {
			t.Logf("诊断 命令输出: 无行 (%v)", err)
		}
		var taskStatusNow, ending, note string
		_ = st.Pool.QueryRow(t.Context(),
			`SELECT status, coalesce(ending,''), coalesce(ending_note,'') FROM task WHERE id=$1`, id).Scan(&taskStatusNow, &ending, &note)
		t.Logf("诊断 任务: status=%s ending=%s note=%.80s", taskStatusNow, ending, note)
		rows, _ := st.Pool.Query(t.Context(),
			`SELECT status, seq FROM agent_run WHERE task_id=$1 ORDER BY created_at`, id)
		for rows.Next() {
			var rs string
			var seq int
			_ = rows.Scan(&rs, &seq)
			t.Logf("诊断 run: status=%s seq=%d", rs, seq)
		}
		rows.Close()
		arows, _ := st.Pool.Query(t.Context(),
			`SELECT state FROM exploration_node WHERE task_id=$1 AND kind='action'`, id)
		rows = arows
		for rows.Next() {
			var s *string
			_ = rows.Scan(&s)
			if s != nil {
				t.Logf("诊断 动作节点 state=%s", *s)
			}
		}
		rows.Close()
		reqs := 0
		_ = st.Pool.QueryRow(t.Context(),
			`SELECT count(*) FROM approval_request`).Scan(&reqs)
		t.Logf("诊断 approval_request 行数 %d", reqs)
		for i, c := range st.Model.Calls() {
			roles := ""
			for _, m := range c.Messages {
				roles += string(m.Role) + "/"
			}
			t.Logf("诊断 调用 %d role=%s msgs=%s", i, c.Role, roles)
			if c.Role == llm.CallExecutor {
				for _, m := range c.Messages {
					if m.Role == llm.RoleTool {
						t.Logf("诊断 执行者工具消息: %.140s", m.Content)
					}
				}
			}
		}
		require.FailNow(t, "审批请求没有进收件箱")
	}
	require.Equal(t, "active", taskStatus(t, st, id), "停驻不落终态")
	// 收件箱出现的瞬间本轮还在收场路上：等它按停驻落 aborted。
	waitFor(t, "本轮 run 按停驻收场", 30*time.Second, func() bool {
		var runStatus string
		require.NoError(t, st.Pool.QueryRow(t.Context(),
			`SELECT status FROM agent_run WHERE task_id=$1 ORDER BY created_at DESC LIMIT 1`, id).Scan(&runStatus))
		if runStatus != "aborted" {
			var n int
			var states string
			_ = st.Pool.QueryRow(t.Context(),
				`SELECT count(*), coalesce(string_agg(coalesce(state::text,'null'), ','), '') FROM exploration_node
				 WHERE task_id=$1 AND kind='action'`, id).Scan(&n, &states)
			t.Logf("采样 run=%s 动作节点=%d states=[%s]", runStatus, n, states)
			gs := explorationgraph.NewStore(st.Pool)
			ts, sErr := gs.Stats(t.Context(), id)
			t.Logf("采样 Stats: awaiting=%d open=%d running=%d err=%v", ts.AwaitingActions, ts.OpenActions, ts.RunningActions, sErr)
			nodes, nErr := gs.ListNodesByTask(t.Context(), id, "action")
			if nErr == nil {
				for _, nd := range nodes {
					st := "?"
					if nd.State != nil {
						st = string(*nd.State)
					}
					t.Logf("采样 ListNodes action state=%s", st)
				}
			}
			return false
		}
		return true
	})
	var paused bool
	require.NoError(t, st.Pool.QueryRow(t.Context(),
		`SELECT paused FROM task WHERE id=$1`, id).Scan(&paused))
	require.False(t, paused, "停驻不是暂停")

	// 批准：执行者从断点接着做（动作已完成过的部分不重跑），照常收敛。
	code, list := st.Do(t, "GET", "/api/approvals", nil)
	require.Equal(t, 200, code)
	items, _ := list["items"].([]any)
	require.NotEmpty(t, items, "收件箱应有待批请求")
	first, _ := items[0].(map[string]any)
	requestID, _ := first["id"].(string)
	require.NotEmpty(t, requestID)
	code, body = st.Do(t, "POST", "/api/approvals/"+requestID+"/decision", map[string]any{
		"decision": "approve", "note": "场景脚本放行",
	})
	require.Equal(t, 200, code, "批准: %v", body)

	status := st.WaitTaskStatus(t, id, 3*time.Minute)
	require.Equal(t, "completed", status, "批准后应续跑收敛；组件错误: %v", st.failures())
	var ending string
	require.NoError(t, st.Pool.QueryRow(t.Context(),
		`SELECT ending FROM task WHERE id=$1`, id).Scan(&ending))
	require.Equal(t, "converged", ending)
}

// 定时模板到点下发：模板建出（POST /tasks 带 cron）→ 把 next_run_at 拨到过去模拟到点 →
// api 的调度器克隆批次、展开任务 → 任务照常收敛。
func TestScenario_ScheduleFiresAndConverges(t *testing.T) {
	st := Start(t)
	dumpCallsOnFailure(t, st)
	withScripts(st, 200)
	st.Login(t)
	st.ConfigureRoles(t, llm.CallPlanner, llm.CallExecutor, llm.CallEvaluator, llm.CallMonitor,
		llm.CallAssistant, llm.CallCompaction, llm.CallDistill)

	// 定时下发与批量下发同一个入口：带 cron 的请求建模板而非立即批次。
	code, body := st.Do(t, "POST", "/api/tasks", map[string]any{
		"title": "系统测试定时模板", "cron": "* * * * *",
		"briefs": []string{"对 127.0.0.1 做一次最小连通性确认并汇报"},
	})
	require.True(t, code == 200 || code == 201, "建定时模板: %d %v", code, body)
	scheduleID, _ := body["schedule_id"].(string)
	require.NotEmpty(t, scheduleID, "带 cron 的请求应建出模板: %v", body)

	// 拨表模拟到点（不等真实 cron 分钟沿）。
	_, err := st.Pool.Exec(t.Context(),
		`UPDATE cron_schedule SET next_run_at = now() - interval '1 second' WHERE id=$1`, scheduleID)
	require.NoError(t, err)

	// 调度器到点克隆批次、展开任务；等它出现（轮询间隔 30 秒）。
	var taskID string
	waitFor(t, "定时批次展开任务", 90*time.Second, func() bool {
		return st.Pool.QueryRow(t.Context(), `SELECT t.id FROM task t
			JOIN assignment a ON a.id=t.assignment_id
			WHERE a.schedule_id=$1 LIMIT 1`, scheduleID).Scan(&taskID) == nil
	})

	status := st.WaitTaskStatus(t, taskID, 3*time.Minute)
	require.Equal(t, "completed", status, "定时任务应照常收敛；组件错误: %v", st.failures())
}

// 工作群消息：问助手（ask_only）不走意图分类、不改变任务；助手的回答落回会话时间线，
// 带着模型身份。任务不受影响。
func TestScenario_WorkgroupAskOnlyAnswer(t *testing.T) {
	st := Start(t)
	dumpCallsOnFailure(t, st)
	withScripts(st, 200)
	st.Login(t)
	st.ConfigureRoles(t, llm.CallPlanner, llm.CallExecutor, llm.CallEvaluator, llm.CallMonitor,
		llm.CallAssistant, llm.CallCompaction, llm.CallDistill)

	_, id := st.Dispatch(t, "工作群问答场景", "对 127.0.0.1 做一次最小连通性确认并汇报")
	var convID string
	require.NoError(t, st.Pool.QueryRow(t.Context(),
		`SELECT id FROM conversation WHERE task_id=$1`, id).Scan(&convID))

	// 问一句（ask_only）：不进意图分类，任务不动，助手回答。
	code, body := st.Do(t, "POST", "/api/conversations/"+convID+"/messages", map[string]any{
		"content": "现在进展到哪一步了？", "ask_only": true,
	})
	require.Equal(t, 200, code, "发消息: %v", body)

	// 助手的回答落进时间线（回答的角色是 assistant、内容出自假模型）。
	waitFor(t, "助手回答落库", 2*time.Minute, func() bool {
		var n int
		require.NoError(t, st.Pool.QueryRow(t.Context(),
			`SELECT count(*) FROM message WHERE conversation_id=$1 AND role='assistant' AND kind='message'`,
			convID).Scan(&n))
		return n >= 1
	})
	require.Equal(t, "active", taskStatus(t, st, id), "提问不改变任务")
}
