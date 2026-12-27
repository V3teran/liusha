//go:build integration

package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	fwllm "github.com/V3teran/liusha/internal/framework/llm"

	"github.com/V3teran/liusha/internal/assignment"
	"github.com/V3teran/liusha/internal/attachment"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/cronschedule"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/httpapi"
	"github.com/V3teran/liusha/internal/llmtest"
	"github.com/V3teran/liusha/internal/scenariostore"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/worker"
)

// brokenRouterStore 是解析不出任何模型的 RouterStore 替身。
type brokenRouterStore struct{}

func (brokenRouterStore) Pools(context.Context) (map[fwllm.CallRole][]fwllm.PoolMember, error) {
	return nil, errors.New("模型配置读不了")
}
func (brokenRouterStore) GetProviderSpec(context.Context, string) (fwllm.ProviderSpec, error) {
	return fwllm.ProviderSpec{}, errors.New("模型配置读不了")
}

// refusingLLM 是永远不就绪的 LLM 前置替身。
type refusingLLM struct{}

func (refusingLLM) Ready(context.Context) error { return errors.New("未配置任何模型") }

// dispatchEnv 在寻址环境上补齐下发域要用的仓库与沙盒池，并预置应答。
func dispatchEnv(t *testing.T, replies ...string) addressingCase {
	t.Helper()
	c := newAddressingEnv(t)
	c2 := c.newCase(t, replies...)
	c2.svc.Assignments = assignment.NewStore(c.pool)
	c2.svc.Sandboxes = []string{"main"}
	return c2
}

// noticeTexts 是一个会话里的系统提示（程序交代事的 event）。
func (c addressingCase) noticeTexts(t *testing.T) []string {
	t.Helper()
	msgs, err := c.convs.ListMessages(t.Context(), c.convID, 0, 200)
	require.NoError(t, err)
	var out []string
	for _, m := range msgs {
		if m.Kind != conversation.KindEvent {
			continue
		}
		var meta struct {
			Kind string `json:"kind"`
		}
		if json.Unmarshal(m.Metadata, &meta) == nil && meta.Kind == conversation.KindNotice {
			out = append(out, m.Content)
		}
	}
	return out
}

// taskStatusCount 数一个会话里某个状态的任务节点条数。
func taskStatusCount(t *testing.T, convs *conversation.Store, convID, status string) int {
	t.Helper()
	msgs, err := convs.ListMessages(t.Context(), convID, 0, 200)
	require.NoError(t, err)
	n := 0
	for _, m := range msgs {
		var meta struct {
			Kind   string `json:"kind"`
			Status string `json:"status"`
		}
		if json.Unmarshal(m.Metadata, &meta) == nil && meta.Kind == "task_status" && meta.Status == status {
			n++
		}
	}
	return n
}

// 批量下发是一批一次：一个批次、每个目标一个任务与自己的会话（用户消息 + 下发节点都在），
// 各任务互不串扰；一行目标不合法整批拒收，错误带行号。
func TestDispatchAssignment_BatchExpandsIndependentTasks(t *testing.T) {
	c := dispatchEnv(t)
	ctx := t.Context()
	svc := c.svc

	briefs := []string{"扫描 http://a.test 的登录页", "扫描 http://b.test 的首页"}
	asgID, out, err := svc.DispatchAssignment(ctx, httpapi.Batch{
		Title:       "例行扫描",
		Briefs:      briefs,
		Constraints: " 只测内网段 ",
	})
	require.NoError(t, err)
	require.Len(t, out, 2)
	assert.NotEmpty(t, asgID)

	asg, err := svc.Assignments.GetByID(ctx, asgID)
	require.NoError(t, err)
	assert.Equal(t, "例行扫描", asg.Title)
	batchConstraints, err := svc.Assignments.Constraints(ctx, asgID)
	require.NoError(t, err)
	assert.Contains(t, batchConstraints, "只测内网段", "批次约束要落上")

	seenTasks, seenConvs := map[string]bool{}, map[string]bool{}
	for i, dispatched := range out {
		require.False(t, seenTasks[dispatched.TaskID], "每个目标一个任务")
		require.False(t, seenConvs[dispatched.ConversationID], "每个任务一个会话")
		seenTasks[dispatched.TaskID], seenConvs[dispatched.ConversationID] = true, true

		tk, err := svc.Tasks.GetByID(ctx, dispatched.TaskID)
		require.NoError(t, err)
		assert.Equal(t, asgID, tk.AssignmentID)
		assert.Equal(t, briefs[i], tk.Goal)

		conv, err := svc.Conversations.GetConversation(ctx, dispatched.ConversationID)
		require.NoError(t, err)
		assert.Equal(t, dispatched.TaskID, conv.TaskID, "任务与会话在下发时链上")

		msgs, err := svc.Conversations.ListMessages(ctx, dispatched.ConversationID, 0, 50)
		require.NoError(t, err)
		var userBrief bool
		for _, m := range msgs {
			if m.Role == conversation.RoleUser && m.Kind == conversation.KindMessage && m.Content == tk.Goal {
				userBrief = true
			}
		}
		assert.True(t, userBrief, "目标原文作为用户消息落在会话里")
		assert.Positive(t, taskStatusCount(t, svc.Conversations, dispatched.ConversationID, conversation.TaskStatusDispatched), "下发边界节点要落")
	}

	// 一行不合法整批拒收，错误带行号；空批次同样拒收。
	_, _, err = svc.DispatchAssignment(ctx, httpapi.Batch{Briefs: []string{"正常目标", strings.Repeat("长", task.MaxGoalRunes+1)}})
	require.ErrorIs(t, err, task.ErrGoalTooLong)
	assert.Contains(t, err.Error(), "第 2 行")
	_, _, err = svc.DispatchAssignment(ctx, httpapi.Batch{})
	require.Error(t, err, "空批次拒收")
}

// 定时模板只建模板不执行：cron 表达式当场校验，LLM 未就绪拒建（到点必败的模板不许创建），
// 场景选择记进模板；就绪时建出的模板带目标清单与约束。
func TestCreateSchedule_TemplateWithGuards(t *testing.T) {
	r, pool := newTestScheduler(t)
	ctx := t.Context()
	svc := r.Dispatcher
	svc.Schedules = r.Schedules
	// 模板引用的场景是库里的真行（Create 锁行核对存在且启用）：缺省与 CTF 各建一行备用。
	_, err := pool.Exec(ctx, `INSERT INTO scenario (code, name, body, enabled, is_builtin) VALUES
		('pentest', '渗透测试', '缺省场景正文', true, true),
		('ctf', 'CTF', 'CTF 正文', true, false)`)
	require.NoError(t, err)
	svc.Scenarios = fakeScenarioResolver{
		scenariostore.DefaultCode: {Code: scenariostore.DefaultCode, Name: "缺省", Body: "b", Enabled: true},
		"ctf":                     {Code: "ctf", Name: "CTF", Body: "CTF 正文", Enabled: true},
	}

	// LLM 未就绪：拒建。
	svc.LLM = refusingLLM{}
	_, err = svc.CreateSchedule(ctx, httpapi.Batch{Briefs: []string{"夜间复扫 http://a.test"}}, "0 3 * * *")
	require.ErrorContains(t, err, "LLM 尚未就绪")
	svc.LLM = nil

	// cron 表达式当场校验。
	_, err = svc.CreateSchedule(ctx, httpapi.Batch{Briefs: []string{"x"}}, "not-a-cron")
	require.Error(t, err)

	sched, err := svc.CreateSchedule(ctx, httpapi.Batch{
		Briefs:      []string{"夜间复扫 http://a.test 的登录页", "复核 http://b.test"},
		Constraints: " 只测 a.test ",
	}, "0 3 * * *")
	require.NoError(t, err)
	assert.Equal(t, "0 3 * * *", sched.CronExpr)
	assert.NotNil(t, sched.NextRunAt)
	assert.Equal(t, scenariostore.DefaultCode, sched.Scenario, "没点名时记此刻的缺省场景")

	got, err := r.Schedules.GetByID(ctx, sched.ID)
	require.NoError(t, err)
	var items []cronschedule.Item
	require.NoError(t, json.Unmarshal(got.Payload, &items))
	require.Len(t, items, 2, "模板里是逐条目标")
	assert.Equal(t, "夜间复扫 http://a.test 的登录页", items[0].Brief)
	assert.Contains(t, got.Constraints, "只测", "约束要落上")

	// 点名的场景记进模板。
	ctf := "ctf"
	named, err := svc.CreateSchedule(ctx, httpapi.Batch{Briefs: []string{"y http://a.test"}, Scenario: &ctf}, "*/5 * * * *")
	require.NoError(t, err)
	assert.Equal(t, "ctf", named.Scenario)
}

// 点名执行者且带着附件的指令：附件整批落位任务 inbox、清单拼进动作指令、消息上的引用改写到新家。
func TestAssignFromMessage_MaterializesAttachments(t *testing.T) {
	c := dispatchEnv(t)
	ctx := t.Context()
	att := &stubAttachments{manifest: "\n\n附件：/inbox/report.txt"}
	c.svc.Attachments = att

	msg := c.say(t, "@执行者 先跑一轮端口扫描")
	err := c.svc.assignFromMessage(ctx, c.taskID, "先跑一轮端口扫描",
		[]attachment.Ref{{Name: "report.txt"}}, msg.Seq, msg.CreatedAt)
	require.NoError(t, err)

	nodes, err := c.graph.ListNodesByKind(ctx, c.taskID, "action")
	require.NoError(t, err)
	require.Len(t, nodes, 1)
	assert.Contains(t, instructionOf(t, nodes[0]), "先跑一轮端口扫描")
	assert.Contains(t, instructionOf(t, nodes[0]), "/inbox/report.txt", "清单拼进动作指令")

	require.Len(t, att.dests, 1)
	assert.Equal(t, c.taskID, att.dests[0].TaskID)
}

// 点名执行者的消息带着落不了位的附件：整个指派失败，动作不建。
func TestAssignFromMessage_RejectsWhenMaterializeFails(t *testing.T) {
	c := dispatchEnv(t)
	ctx := t.Context()
	c.svc.Attachments = &stubAttachments{materializeErr: errors.New("attachment: 暂存件已过期")}
	msg := c.say(t, "@执行者 看看这份报告")

	err := c.svc.assignFromMessage(ctx, c.taskID, "看看这份报告",
		[]attachment.Ref{{Name: "gone.txt"}}, msg.Seq, msg.CreatedAt)
	require.ErrorContains(t, err, "暂存件已过期")

	nodes, err := c.graph.ListNodesByKind(ctx, c.taskID, "action")
	require.NoError(t, err)
	assert.Empty(t, nodes, "落位失败不建动作")
}

// 带附件的补充要求：附件落位、清单拼进目标末尾；拼上清单后超上限时追加失败、目标不变。
func TestAppendRequirement_MaterializesAttachments(t *testing.T) {
	c := dispatchEnv(t)
	ctx := t.Context()
	c.svc.Attachments = &stubAttachments{manifest: "\n\n附件：/inbox/data.csv"}
	msg := c.say(t, "补一条：把导出也验一遍")

	err := c.svc.appendRequirement(ctx, c.taskID, "补一条：把导出也验一遍",
		[]attachment.Ref{{Name: "data.csv"}}, msg.Seq, msg.CreatedAt)
	require.NoError(t, err)

	tk, err := c.tasks.GetByID(ctx, c.taskID)
	require.NoError(t, err)
	assert.Contains(t, tk.Goal, "补充要求：补一条：把导出也验一遍")
	assert.Contains(t, tk.Goal, "/inbox/data.csv", "清单拼进目标")

	// 拼上清单后超上限：追加失败，目标不变。
	c.svc.Attachments = &stubAttachments{manifest: "\n\n" + strings.Repeat("长", task.MaxGoalRunes)}
	err = c.svc.appendRequirement(ctx, c.taskID, "再来一条",
		[]attachment.Ref{{Name: "big.txt"}}, msg.Seq, msg.CreatedAt)
	require.ErrorIs(t, err, errGoalTooLong)
	after, err := c.tasks.GetByID(ctx, c.taskID)
	require.NoError(t, err)
	assert.Equal(t, tk.Goal, after.Goal, "超上限的追加不写入")
}

// 回应排不进队列时当场交代：时间线落一条「没能请到 × 回应」的提示，带成员的显示名。
func TestRequestRespond_QueueFailureLeavesNotice(t *testing.T) {
	c := dispatchEnv(t)
	mr := miniredis.RunT(t)
	dead := worker.NewClient(asynq.RedisClientOpt{Addr: mr.Addr()})
	mr.Close()
	t.Cleanup(func() { _ = dead.Close() })
	c.svc.Enq = dead

	c.svc.requestRespond(t.Context(), c.convID, c.taskID, "executor", 7)

	notices := c.noticeTexts(t)
	require.Len(t, notices, 1, "应有一条交代提示")
	assert.Contains(t, notices[0], "没能请到")
	assert.Contains(t, notices[0], "执行者", "带成员的显示名")
}

// 意图分类做不出来（模型配置读不了）不是悄悄降级成提问：消息标成「未处理」，时间线落提示。
func TestDispatchFollowUp_ClassifyFailureLeavesNotice(t *testing.T) {
	c := dispatchEnv(t)
	ctx := t.Context()
	c.svc.Router = &RoleRouter{Router: fwllm.NewRouterWithOpts(brokenRouterStore{}, fwllm.RetryOptions{})}

	msg := c.say(t, "去测一下登录页")
	c.svc.dispatchFollowUp(c.convID, c.taskID, msg.Content, nil, msg.Seq, msg.CreatedAt, nil, "", false, nil, nil)

	notices := c.noticeTexts(t)
	require.Len(t, notices, 1)
	assert.Contains(t, notices[0], "没能判断")

	stored, err := c.convs.GetMessage(ctx, c.convID, msg.Seq)
	require.NoError(t, err)
	assert.Contains(t, string(stored.Metadata), "undetermined", "结论照实记在消息上")
}

// 会话发起时分类器不可用是明确失败：入口返回错误，不留没有结论的首条消息之后的处理。
func TestStartConversation_ClassifyFailureSurfaces(t *testing.T) {
	c := dispatchEnv(t)
	ctx := t.Context()
	c.svc.Router = &RoleRouter{Router: fwllm.NewRouterWithOpts(brokenRouterStore{}, fwllm.RetryOptions{})}

	_, _, err := c.svc.StartConversation(ctx, "去测 http://a.test", nil, nil, false, nil, conversation.AssistantChoice{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "intent classify")
}

// 要执行的消息在任务建不出来时（LLM 未就绪）报错收场：会话已建，但没有任务。
func TestStartConversation_CreateTaskFailureSurfaces(t *testing.T) {
	c := dispatchEnv(t, "action")
	ctx := t.Context()
	c.svc.LLM = refusingLLM{}

	convID, taskID, err := c.svc.StartConversation(ctx, "去测 http://a.test 的登录页", nil, nil, false, nil, conversation.AssistantChoice{})
	require.ErrorContains(t, err, "LLM 尚未就绪")
	assert.NotEmpty(t, convID, "会话已建：失败现场可回看")
	assert.Empty(t, taskID)
}

// 会话发起的问答路径：回答异步生成落库；标题生成回填会话标题（去引号、超长硬截、失败不覆盖）。
func TestStartConversation_AskThenTitle(t *testing.T) {
	c := dispatchEnv(t, "答")
	ctx := t.Context()

	convID, taskID, err := c.svc.StartConversation(ctx, "帮我看下 http://a.test 是什么环境", nil, nil, true, nil, conversation.AssistantChoice{})
	require.NoError(t, err)
	assert.Empty(t, taskID, "问答不下发")

	require.Eventually(t, func() bool {
		msgs, err := c.convs.ListMessages(ctx, convID, 0, 50)
		if err != nil {
			return false
		}
		for _, m := range msgs {
			if m.Role == conversation.RoleAssistant && m.Kind == conversation.KindMessage {
				return true
			}
		}
		return false
	}, 15*time.Second, 50*time.Millisecond, "助手的回答没有落库")

	// 标题生成：回填会话标题，去掉引号修饰。
	titleModel := llmtest.New()
	titleModel.Reply("「环境识别」")
	c.svc.Router = &RoleRouter{Router: titleModel.Router(t)}
	c.svc.genTitle(convID, "帮我看下 http://a.test 是什么环境")
	conv, err := c.convs.GetConversation(ctx, convID)
	require.NoError(t, err)
	assert.Equal(t, "环境识别", conv.Title)

	// 模型给出的标题超长：硬截兜底。
	long := llmtest.New()
	long.Reply(strings.Repeat("标", 40))
	c.svc.Router = &RoleRouter{Router: long.Router(t)}
	c.svc.genTitle(convID, "再来一个")
	conv, err = c.convs.GetConversation(ctx, convID)
	require.NoError(t, err)
	assert.Len(t, []rune(conv.Title), 24, "超长标题硬截到 24 字")

	// 生成失败（模型没有应答）：静默保留既有标题。
	exhausted := llmtest.New()
	c.svc.Router = &RoleRouter{Router: exhausted.Router(t)}
	c.svc.genTitle(convID, "再来一个")
	conv, err = c.convs.GetConversation(ctx, convID)
	require.NoError(t, err)
	assert.Len(t, []rune(conv.Title), 24, "失败不覆盖既有标题")
}

// 助手回答失败（模型耗尽）落一条提示：异步回答的失败有交代，不静默。
func TestAnswerAsync_FailureLeavesNotice(t *testing.T) {
	c := dispatchEnv(t)
	ctx := t.Context()
	c.model.Fail(llmtest.Overloaded())
	conv, err := c.convs.CreateConversation(ctx, "t", "")
	require.NoError(t, err)
	msg, err := c.convs.AppendMessage(ctx, conv.ID, conversation.RoleUser, conversation.KindMessage, "在吗", nil)
	require.NoError(t, err)

	c.svc.answerAsync(conv.ID, msg.Seq, nil, "在吗")
	msgs, err := c.convs.ListMessages(ctx, conv.ID, 0, 50)
	require.NoError(t, err)
	var notices []string
	for _, m := range msgs {
		var meta struct {
			Kind string `json:"kind"`
		}
		if json.Unmarshal(m.Metadata, &meta) == nil && meta.Kind == conversation.KindNotice {
			notices = append(notices, m.Content)
		}
	}
	require.Len(t, notices, 1, "回答失败要有交代")
	assert.Contains(t, notices[0], "回答生成失败")
}

// 消息分派时任务已经不在（读到即删的竞态）：落「服务暂不可用」的提示，不再往下处理。
func TestDispatchFollowUp_TaskGoneLeavesNotice(t *testing.T) {
	c := dispatchEnv(t)
	c.svc.dispatchFollowUp(c.convID, "00000000-0000-0000-0000-000000000000", "在吗", nil, 1, time.Now(), nil, "", true, nil, nil)
	notices := c.noticeTexts(t)
	require.Len(t, notices, 1)
	assert.Contains(t, notices[0], "服务暂不可用")
}

// 同一会话里先到的消息已建了任务，后到的要执行的消息按追加语义处理：不另建任务。
func TestStartTaskForConversation_YieldsToExistingTask(t *testing.T) {
	c := dispatchEnv(t)
	ctx := t.Context()
	conv, err := c.convs.CreateConversation(ctx, "t", "")
	require.NoError(t, err)

	linked, err := c.svc.startTaskForConversation(ctx, conv.ID, "去测 http://a.test", nil, 0, nil)
	require.NoError(t, err)
	require.Empty(t, linked, "第一条消息建任务，返回空串")

	linked, err = c.svc.startTaskForConversation(ctx, conv.ID, "再补一条", nil, 0, nil)
	require.NoError(t, err)
	require.NotEmpty(t, linked, "已绑任务时交回那个任务，不另建")
	conv, err = c.convs.GetConversation(ctx, conv.ID)
	require.NoError(t, err)
	assert.Equal(t, linked, conv.TaskID)
}

// 助手的公开记录按角色拼装：一轮的结论按成员显示名出现、群主的讨论署名是操作者、
// 工作成员的发言按显示名署名、系统的节点署名「系统」。
func TestRecord_PublicEntries(t *testing.T) {
	c := dispatchEnv(t)
	ctx := t.Context()
	_ = c // 会话即寻址环境自带的那个（任务已绑一个会话）

	put := func(meta, content string) {
		t.Helper()
		_, err := c.convs.AppendMessage(ctx, c.convID, conversation.RoleAssistant, conversation.KindEvent, content, []byte(meta))
		require.NoError(t, err)
	}
	put(`{"kind":"reasoning","agent_name":"executor","text":"我跑完了扫描"}`, "占位")
	put(`{"kind":"discussion","actor":"群主"}`, "大家辛苦了")
	put(`{"kind":"discussion","agent_name":"planner"}`, "下一步我建议复测")
	put(`{"kind":"task_status","status":"completed"}`, "任务完成")

	rec, err := c.svc.Record(ctx, c.convID, 1<<40)
	require.NoError(t, err)
	require.Len(t, rec.Entries, 4)
	assert.Equal(t, "执行者", rec.Entries[0].Author)
	assert.Equal(t, "我跑完了扫描", rec.Entries[0].Text, "一轮的结论取记录里的正文")
	assert.Equal(t, "群主", rec.Entries[1].Author)
	assert.Equal(t, "大家辛苦了", rec.Entries[1].Text)
	assert.Equal(t, "规划者", rec.Entries[2].Author, "工作成员的发言按显示名署名")
	assert.Equal(t, "系统", rec.Entries[3].Author)
	assert.False(t, rec.More, "没有更早的记录")
}

// 没有任何公开记录的会话：记录为空不算错误。
func TestRecord_EmptyConversationIsEmptyRecord(t *testing.T) {
	c := dispatchEnv(t)
	ctx := t.Context()
	conv, err := c.convs.CreateConversation(ctx, "安静会话", "")
	require.NoError(t, err)
	rec, err := c.svc.Record(ctx, conv.ID, 0)
	require.NoError(t, err)
	assert.Empty(t, rec.Entries)
}

// 定时下发的失败有边界：单个模板触发失败（LLM 未就绪）不影响循环，模板保留待下轮重试。
func TestFireDue_ItemFailureIsContained(t *testing.T) {
	r, pool := newTestScheduler(t)
	ctx := t.Context()
	r.Dispatcher.LLM = refusingLLM{}

	sched, err := r.Schedules.Create(ctx, cronschedule.NewParams{CronExpr: "* * * * *", Title: "夜间复扫", Items: []cronschedule.Item{{Brief: "x http://a.test"}}})
	require.NoError(t, err)
	forceDue(t, pool, sched.ID)

	r.fireDue(ctx) // 触发失败只记 Warn，不炸循环

	got, err := r.Schedules.GetByID(ctx, sched.ID)
	require.NoError(t, err)
	assert.Nil(t, got.LastRunAt, "认领之前的失败不推进 next_run_at，模板待下轮重试")
}

// 普通会话里要执行的消息建不出任务（沙盒池为空，无法落位）：下发失败有交代，时间线落提示。
func TestDispatchFollowUp_TaskCreationFailureLeavesNotice(t *testing.T) {
	c := dispatchEnv(t, "action")
	ctx := t.Context()
	c.svc.Sandboxes = nil // 建任务要从沙盒池挑一台：池为空即失败
	c.svc.Assignments = assignment.NewStore(c.pool)
	conv, err := c.convs.CreateConversation(ctx, "t", "")
	require.NoError(t, err)
	msg, err := c.convs.AppendMessage(ctx, conv.ID, conversation.RoleUser, conversation.KindMessage, "去测 http://a.test", nil)
	require.NoError(t, err)

	c.svc.dispatchFollowUp(conv.ID, "", msg.Content, nil, msg.Seq, msg.CreatedAt, nil, "", false, nil, nil)

	msgs, err := c.convs.ListMessages(ctx, conv.ID, 0, 50)
	require.NoError(t, err)
	var notices []string
	for _, m := range msgs {
		var meta struct {
			Kind string `json:"kind"`
		}
		if json.Unmarshal(m.Metadata, &meta) == nil && meta.Kind == conversation.KindNotice {
			notices = append(notices, m.Content)
		}
	}
	require.NotEmpty(t, notices, "下发失败要有交代")
	assert.Contains(t, notices[len(notices)-1], "任务下发失败")
}

// 普通会话的回答生成失败（模型耗尽）：时间线落提示，问题与失败都留得住。
func TestDispatchFollowUp_PlainAnswerFailureLeavesNotice(t *testing.T) {
	c := dispatchEnv(t)
	ctx := t.Context()
	c.model.Fail(llmtest.Overloaded())
	conv, err := c.convs.CreateConversation(ctx, "t", "")
	require.NoError(t, err)
	msg, err := c.convs.AppendMessage(ctx, conv.ID, conversation.RoleUser, conversation.KindMessage, "在吗", nil)
	require.NoError(t, err)

	c.svc.dispatchFollowUp(conv.ID, "", msg.Content, nil, msg.Seq, msg.CreatedAt, nil, "", true, nil, nil)

	msgs, err := c.convs.ListMessages(ctx, conv.ID, 0, 50)
	require.NoError(t, err)
	var notices []string
	for _, m := range msgs {
		var meta struct {
			Kind string `json:"kind"`
		}
		if json.Unmarshal(m.Metadata, &meta) == nil && meta.Kind == conversation.KindNotice {
			notices = append(notices, m.Content)
		}
	}
	require.NotEmpty(t, notices)
	assert.Contains(t, notices[len(notices)-1], "回答生成失败")
}

// 工作群里问助手而回答生成失败（模型耗尽）：同样落提示，问题还在，等重试。
func TestDispatchFollowUp_TaskAnswerFailureLeavesNotice(t *testing.T) {
	c := dispatchEnv(t)
	c.model.Fail(llmtest.Overloaded())
	c.svc.dispatchFollowUp(c.convID, c.taskID, "现在进展如何", nil, 1, time.Now(), nil, "", true, nil, nil)

	notices := c.noticeTexts(t)
	require.NotEmpty(t, notices)
	assert.Contains(t, notices[len(notices)-1], "回答生成失败")
}

// 会话发起被判为要执行且一切就绪：同步建出任务，标题生成随后异步回填。
func TestStartConversation_ActionDispatchesTask(t *testing.T) {
	c := dispatchEnv(t, "action")
	ctx := t.Context()

	convID, taskID, err := c.svc.StartConversation(ctx, "去测 http://a.test 的登录页", nil, nil, false, nil, conversation.AssistantChoice{})
	require.NoError(t, err)
	require.NotEmpty(t, taskID)
	conv, err := c.convs.GetConversation(ctx, convID)
	require.NoError(t, err)
	assert.Equal(t, taskID, conv.TaskID)
	assert.Positive(t, taskStatusCount(t, c.convs, convID, conversation.TaskStatusDispatched), "下发边界节点要落")
}

// 审计详情序列化失败（详情里有编不了 JSON 的值）：审计跳过并留痕，不阻断业务。
func TestAuditTask_MarshalFailureIsLoggedNotFatal(t *testing.T) {
	c := dispatchEnv(t)
	c.svc.auditTask(t.Context(), "task.create", c.taskID, map[string]any{"bad": make(chan int)})
	// 不 panic、不写审计即通过（写入失败走 Warn 留痕）。
}

// 没有会话的任务同样吃得到运行中引导：引导照常生效，只是不写时间线回执。
func TestSteering_OnTaskWithoutConversation(t *testing.T) {
	c := dispatchEnv(t)
	ctx := t.Context()
	tk, err := c.tasks.Create(ctx, task.NewParams{AssignmentID: dbtest.SeedAssignment(t, c.pool), Sandbox: "main", Goal: "没有会话的任务"})
	require.NoError(t, err)

	adjusted, err := c.svc.AdjustGoal(ctx, tk.ID, "改后的目标")
	require.NoError(t, err)
	assert.True(t, adjusted)

	got, err := c.tasks.GetByID(ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, "改后的目标", got.Goal)
}
