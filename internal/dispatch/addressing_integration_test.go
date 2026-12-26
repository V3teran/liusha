//go:build integration

package dispatch

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/V3teran/liusha/internal/cachestore"
	"github.com/alicebob/miniredis/v2"
	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/agentrun"
	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/builtin"
	"github.com/V3teran/liusha/internal/configstore"
	"github.com/V3teran/liusha/internal/constants"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/convstream"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/finding"
	"github.com/V3teran/liusha/internal/framework/core"
	fwllm "github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/framework/workgroup"
	"github.com/V3teran/liusha/internal/llmtest"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/taskwake"
	"github.com/V3teran/liusha/internal/worker"
)

// addressingEnv 是一组路由用例共用的东西（库与队列起一次），每条用例有自己的任务、会话与假模型。
type addressingEnv struct {
	pool  *pgxpool.Pool
	rdb   *redis.Client
	cfg   *configstore.Store
	tasks *task.Store
	convs *conversation.Store
	runs  *agentrun.Store
	graph *explorationgraph.Store
	audit *audit.Store
	enq   *worker.Client
	pub   *convstream.Publisher
	insp  *asynq.Inspector
	owner int64
}

type addressingCase struct {
	*addressingEnv
	svc    *Service
	model  *llmtest.Model
	taskID string
	convID string
	wakes  <-chan taskwake.Event
}

func newAddressingEnv(t *testing.T) *addressingEnv {
	t.Helper()
	ctx := t.Context()
	pool := dbtest.NewPgPool(t)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	enq := worker.NewClient(asynq.RedisClientOpt{Addr: mr.Addr()})
	t.Cleanup(func() { _ = enq.Close() })
	var owner int64
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO account (username,password_hash) VALUES ('owner','') RETURNING id`).Scan(&owner))
	env := &addressingEnv{
		pool: pool, rdb: rdb, cfg: configstore.New(pool, cachestore.New(rdb, 0), configstore.ToolCatalogFrom(nil)),
		tasks: task.NewStore(pool), convs: conversation.NewStore(pool), runs: agentrun.NewStore(pool),
		graph: explorationgraph.NewStore(pool), audit: audit.NewStore(pool), enq: enq,
		pub: convstream.NewPublisher(rdb), insp: asynq.NewInspector(asynq.RedisClientOpt{Addr: mr.Addr()}), owner: owner,
	}
	t.Cleanup(func() { _ = env.insp.Close() })
	return env
}

// newCase 建一个进行中的任务（带会话）与它自己的假模型、调度服务；订阅了这个任务的唤醒频道。
func (e *addressingEnv) newCase(t *testing.T, replies ...string) addressingCase {
	t.Helper()
	ctx := t.Context()
	tk, err := e.tasks.Create(ctx, task.NewParams{AssignmentID: dbtest.SeedAssignment(t, e.pool), Sandbox: "main", Goal: "测试 http://a.test 的登录页"})
	require.NoError(t, err)
	conv, err := e.convs.CreateConversation(ctx, "t", tk.ID)
	require.NoError(t, err)
	model := llmtest.New()
	for _, r := range replies {
		model.Reply(r)
	}
	svc := &Service{
		DB: e.pool, Tasks: e.tasks, Conversations: e.convs, Publisher: e.pub, AgentRuns: e.runs, Enq: e.enq,
		Approvals: e.graph, Graph: e.graph, ActionStates: e.graph, Audit: e.audit, Findings: finding.NewStore(e.pool),
		Router: &RoleRouter{Router: model.Router(t)}, AgentNames: e.cfg, Wakes: taskwake.NewPublisher(e.rdb),
	}
	wakes, err := taskwake.NewSource(e.rdb).Subscribe(ctx, tk.ID)
	require.NoError(t, err)
	return addressingCase{addressingEnv: e, svc: svc, model: model, taskID: tk.ID, convID: conv.ID, wakes: wakes}
}

// say 落一条群主的消息；content 是模型与调度看到的正文，mentions 是输入框的提及芯片。
func (c addressingCase) say(t *testing.T, content string, mentions ...string) conversation.Message {
	t.Helper()
	msg, err := c.convs.AppendMessage(t.Context(), c.convID, conversation.RoleUser, conversation.KindMessage, content,
		humanMessageMeta(t.Context(), nil, nil, false, mentions))
	require.NoError(t, err)
	return msg
}

func (c addressingCase) followUp(t *testing.T, msg conversation.Message, askOnly bool, mentions ...string) {
	t.Helper()
	c.svc.dispatchFollowUp(c.convID, c.taskID, msg.Content, nil, msg.Seq, msg.CreatedAt, nil, "", askOnly, nil, mentions)
}

func (c addressingCase) nextWake(t *testing.T) taskwake.Event {
	t.Helper()
	select {
	case ev := <-c.wakes:
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("没有收到唤醒事件")
		return taskwake.Event{}
	}
}

func (c addressingCase) noWake(t *testing.T) {
	t.Helper()
	select {
	case ev := <-c.wakes:
		t.Fatalf("不该有唤醒事件，得 %+v", ev)
	case <-time.After(200 * time.Millisecond):
	}
}

// pendingResponds 是本会话里排着队的回应。
func (c addressingCase) pendingResponds(t *testing.T) []worker.RespondRequest {
	t.Helper()
	infos, err := c.insp.ListPendingTasks(worker.QueueRespond)
	if errors.Is(err, asynq.ErrQueueNotFound) {
		return nil // 还没有任何回应排过队
	}
	require.NoError(t, err)
	var out []worker.RespondRequest
	for _, info := range infos {
		var r worker.RespondRequest
		require.NoError(t, json.Unmarshal(info.Payload, &r))
		if r.ConversationID == c.convID {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b worker.RespondRequest) int { return int(a.ReplyTo - b.ReplyTo) })
	return out
}

func instructionOf(t *testing.T, n explorationgraph.Node) string {
	t.Helper()
	var content struct {
		Instruction string `json:"instruction"`
	}
	require.NoError(t, json.Unmarshal(n.Content, &content))
	return content.Instruction
}

// userActions 是群主指派的动作（来源 user）与它们的指令。
func (c addressingCase) userActions(t *testing.T) []string {
	t.Helper()
	nodes, err := c.graph.ListNodesByKind(t.Context(), c.taskID, core.KindAction)
	require.NoError(t, err)
	var out []string
	for _, n := range nodes {
		if n.SourceType == explorationgraph.SourceUser {
			require.NotNil(t, n.State)
			assert.Equal(t, explorationgraph.StateOpen, *n.State)
			out = append(out, instructionOf(t, n))
		}
	}
	return out
}

// stored 是落库后的那条消息：消息先落库、后分类，分类的结论要回到它身上。
func (c addressingCase) stored(t *testing.T, seq int64) conversation.Message {
	t.Helper()
	msg, err := c.convs.GetMessage(t.Context(), c.convID, seq)
	require.NoError(t, err)
	return msg
}

func (c addressingCase) goal(t *testing.T) string {
	t.Helper()
	tk, err := c.tasks.GetByID(t.Context(), c.taskID)
	require.NoError(t, err)
	return tk.Goal
}

// receipts 返回会话里的引导回执（op → 消息）。
func (c addressingCase) receipts(t *testing.T) []conversation.Message {
	t.Helper()
	msgs, err := c.convs.ListMessages(t.Context(), c.convID, 0, 100)
	require.NoError(t, err)
	var out []conversation.Message
	for _, m := range msgs {
		if m.Kind != conversation.KindEvent || len(m.Metadata) == 0 {
			continue
		}
		if metaOf(t, m)["kind"] == "steering" {
			out = append(out, m)
		}
	}
	return out
}

// notices 是会话里系统落下的提示：程序对某件事的交代，不属于任何成员。
func (c addressingCase) notices(t *testing.T) []conversation.Message {
	t.Helper()
	msgs, err := c.convs.ListMessages(t.Context(), c.convID, 0, 100)
	require.NoError(t, err)
	var out []conversation.Message
	for _, m := range msgs {
		if m.Kind == conversation.KindEvent && len(m.Metadata) > 0 && metaOf(t, m)["kind"] == conversation.KindNotice {
			out = append(out, m)
		}
	}
	return out
}

func receiptOps(t *testing.T, msgs []conversation.Message) []string {
	t.Helper()
	out := make([]string, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, metaOf(t, m)["op"].(string))
	}
	return out
}

func contentsOf(msgs []conversation.Message) []string {
	out := make([]string, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, m.Content)
	}
	return out
}

// 助手认识群里的成员：回答时的系统提示词带着工作群的名册——群主的账号名、四个工作成员与各自的职责
// （取自智能体的生效配置，与名册接口同一个来源）。群主没能确定的照实写「待确认」。
func TestAssistantKnowsTheRoster(t *testing.T) {
	env := newAddressingEnv(t)
	c := env.newCase(t, "规划者负责计划，执行者负责做事。", "群主是谁我没查到")
	_, err := env.pool.Exec(t.Context(), `UPDATE conversation SET owner_account_id=$2 WHERE id=$1`, c.convID, env.owner)
	require.NoError(t, err)

	systemPrompt := func() string {
		t.Helper()
		calls := c.model.Calls()
		require.NotEmpty(t, calls, "助手没有回答")
		for _, m := range calls[len(calls)-1].Messages {
			if m.Role == fwllm.RoleSystem {
				return m.Content
			}
		}
		t.Fatal("回答没有带系统提示词")
		return ""
	}

	c.followUp(t, c.say(t, "群里都有谁，各管什么"), true)
	planner, _ := builtin.AgentByCode("planner")
	for _, want := range []string{
		"<members>", "群主 owner：发起工作、参与交流、管理群公告、作出正式决定。", "助手（你）：",
		"规划者：" + planner.Description, "执行者：", "评估者：", "监察者：", "</members>",
	} {
		assert.Contains(t, systemPrompt(), want)
	}

	_, err = env.pool.Exec(t.Context(), `UPDATE conversation SET owner_account_id=NULL WHERE id=$1`, c.convID)
	require.NoError(t, err)
	c.followUp(t, c.say(t, "再说说群主是谁"), true)
	assert.Contains(t, systemPrompt(), "群主 （待确认）：")
	assert.Equal(t, []string{"规划者负责计划，执行者负责做事。", "群主是谁我没查到"}, c.assistantAnswers(t))
	assert.Empty(t, c.notices(t))
}

// assistantAnswers 是会话里助手落下的回答（普通消息）。
func (c addressingCase) assistantAnswers(t *testing.T) []string {
	t.Helper()
	msgs, err := c.convs.ListMessages(t.Context(), c.convID, 0, 100)
	require.NoError(t, err)
	var out []string
	for _, m := range msgs {
		if m.Role == conversation.RoleAssistant && m.Kind == conversation.KindMessage {
			out = append(out, m.Content)
		}
	}
	return out
}

// lastAssistantAnswer 是会话里助手最后落下的一条回答的序号。
func (c addressingCase) lastAssistantAnswer(t *testing.T) int64 {
	t.Helper()
	msgs, err := c.convs.ListMessages(t.Context(), c.convID, 0, 100)
	require.NoError(t, err)
	var seq int64
	for _, m := range msgs {
		if m.Role == conversation.RoleAssistant && m.Kind == conversation.KindMessage {
			seq = m.Seq
		}
	}
	require.NotZero(t, seq, "助手没有留下回答")
	return seq
}

func (c addressingCase) auditEvents(t *testing.T, action string) []audit.Event {
	t.Helper()
	page, err := c.audit.List(t.Context(), audit.Filter{Action: action, TargetID: c.taskID, Limit: 50})
	require.NoError(t, err)
	return page.Items
}

// 群里的一条消息按用途与点名走它该走的那条路：要执行的进正式入口（点到执行者是指派、只点到
// 监察者是复核、其余是补充要求），提问的由被点到的工作成员回应、助手只在没有点别人时回答。
func TestFollowUpRouting(t *testing.T) {
	env := newAddressingEnv(t)
	cases := []struct {
		name     string
		replies  []string // 假模型的应答，按调用先后：意图分类、助手的回答
		askOnly  bool
		mentions []string
		content  string
		live     bool // 任务有一轮在跑
		inFlight bool // 图上有一个待执行的动作
		check    func(t *testing.T, c addressingCase, seq int64)
	}{
		{
			name: "点到执行者、要执行：指派给它一个动作", replies: []string{"action"},
			mentions: []string{"executor"}, content: "去看一下登录页有没有验证码",
			check: func(t *testing.T, c addressingCase, seq int64) {
				t.Helper()
				assert.Equal(t, []string{"去看一下登录页有没有验证码"}, c.userActions(t))
				receipts := c.receipts(t)
				assert.Equal(t, []string{conversation.SteeringActionAssigned}, receiptOps(t, receipts))
				assert.EqualValues(t, seq, metaOf(t, receipts[0])["message_seq"])
				assert.Len(t, c.auditEvents(t, audit.ActionTaskAssignAction), 1)
				ev := c.nextWake(t)
				assert.Equal(t, taskwake.KindActionAssigned, ev.Kind)
				assert.NotEmpty(t, ev.ActionID)
				assert.Equal(t, "测试 http://a.test 的登录页", c.goal(t), "指派的动作不进目标")
				assert.Empty(t, c.pendingResponds(t))
				assert.Len(t, c.model.Calls(), 1, "只做了一次意图分类")
				assert.Equal(t, "action", metaOf(t, c.stored(t, seq))["intent"], "自动识别的结论记在消息上")
			},
		},
		{
			name: "手敲的点名也算，标记不进指令", replies: []string{"action"},
			content: "@执行者 去看一下登录页有没有验证码",
			check: func(t *testing.T, c addressingCase, seq int64) {
				t.Helper()
				assert.Equal(t, []string{"去看一下登录页有没有验证码"}, c.userActions(t))
				assert.Equal(t, taskwake.KindActionAssigned, c.nextWake(t).Kind)
			},
		},
		{
			name: "点到执行者与规划者：指派给执行者", replies: []string{"action"},
			mentions: []string{"planner", "executor"}, content: "跑一下目录字典",
			check: func(t *testing.T, c addressingCase, seq int64) {
				t.Helper()
				assert.Equal(t, []string{"跑一下目录字典"}, c.userActions(t))
				c.nextWake(t)
			},
		},
		{
			name: "只点到监察者、有在跑的一轮与在途动作：请它在运行里复核", replies: []string{"action"},
			mentions: []string{"monitor"}, content: "现在的动作还合目标吗", live: true, inFlight: true,
			check: func(t *testing.T, c addressingCase, seq int64) {
				t.Helper()
				receipts := c.receipts(t)
				assert.Equal(t, []string{conversation.SteeringReviewRequested}, receiptOps(t, receipts))
				assert.EqualValues(t, seq, metaOf(t, receipts[0])["message_seq"])
				ev := c.nextWake(t)
				assert.Equal(t, taskwake.KindReviewRequested, ev.Kind)
				assert.Equal(t, "现在的动作还合目标吗", ev.Reason)
				assert.Equal(t, c.convID, ev.ConversationID, "事件带着这条消息作落点：复核没能进行时监察者改以回应轮答复它")
				assert.Equal(t, seq, ev.ReplyTo)
				assert.Equal(t, []string{"看一下登录页有没有验证码"}, c.userActions(t), "复核不指派动作，图上只有事先种下的那一个")
				assert.Empty(t, c.pendingResponds(t))
				assert.Equal(t, "测试 http://a.test 的登录页", c.goal(t))
			},
		},
		{
			name: "只点到监察者、有在跑的一轮但图上没有在途动作：复核没有对象，它以回应轮给意见", replies: []string{"action"},
			mentions: []string{"monitor"}, content: "到现在为止做得对不对", live: true,
			check: func(t *testing.T, c addressingCase, seq int64) {
				t.Helper()
				assert.Equal(t, []worker.RespondRequest{{ConversationID: c.convID, TaskID: c.taskID, Member: "monitor", ReplyTo: seq}},
					c.pendingResponds(t))
				assert.Empty(t, c.receipts(t), "没有请它在运行里复核，就不落复核回执")
				c.noWake(t)
			},
		},
		{
			name: "只点到监察者、没有在跑的一轮：它以回应轮给意见", replies: []string{"action"},
			mentions: []string{"monitor"}, content: "按新目标看下方向对不对",
			check: func(t *testing.T, c addressingCase, seq int64) {
				t.Helper()
				assert.Equal(t, []worker.RespondRequest{{ConversationID: c.convID, TaskID: c.taskID, Member: "monitor", ReplyTo: seq}},
					c.pendingResponds(t))
				assert.Empty(t, c.receipts(t))
				c.noWake(t)
			},
		},
		{
			name: "点到规划者、要执行：补充要求", replies: []string{"action"},
			mentions: []string{"planner"}, content: "再看一下找回密码页",
			check: func(t *testing.T, c addressingCase, seq int64) {
				t.Helper()
				goal := c.goal(t)
				assert.Contains(t, goal, "再看一下找回密码页")
				assert.NotContains(t, goal, "@规划者")
				assert.Equal(t, []string{conversation.SteeringGoalAppended}, receiptOps(t, c.receipts(t)))
				receipt := c.receipts(t)[0]
				assert.EqualValues(t, seq, metaOf(t, receipt)["message_seq"], "回执记下它来自群里的哪条消息")
				assert.Equal(t, taskwake.KindGoalChanged, c.nextWake(t).Kind)
				assert.Len(t, c.auditEvents(t, audit.ActionTaskGoalAppend), 1)
				assert.Empty(t, c.userActions(t))
				assert.Empty(t, c.pendingResponds(t))
			},
		},
		{
			name: "所有人、要执行：对团队的要求", replies: []string{"action"},
			mentions: []string{"all"}, content: "都留意一下有没有弱口令",
			check: func(t *testing.T, c addressingCase, seq int64) {
				t.Helper()
				assert.Contains(t, c.goal(t), "都留意一下有没有弱口令")
				assert.NotContains(t, c.goal(t), "所有人")
				assert.Equal(t, taskwake.KindGoalChanged, c.nextWake(t).Kind)
				assert.Empty(t, c.pendingResponds(t))
			},
		},
		{
			name: "没有点名、要执行：补充要求", replies: []string{"action"},
			content: "再看一下找回密码页",
			check: func(t *testing.T, c addressingCase, seq int64) {
				t.Helper()
				assert.Contains(t, c.goal(t), "再看一下找回密码页")
				assert.Equal(t, taskwake.KindGoalChanged, c.nextWake(t).Kind)
			},
		},
		{
			name: "提问、点到规划者：规划者回应，助手不答", replies: []string{"ask"},
			mentions: []string{"planner"}, content: "为什么先测登录页",
			check: func(t *testing.T, c addressingCase, seq int64) {
				t.Helper()
				assert.Equal(t, []worker.RespondRequest{{ConversationID: c.convID, TaskID: c.taskID, Member: "planner", ReplyTo: seq}},
					c.pendingResponds(t))
				assert.Len(t, c.model.Calls(), 1, "助手没有回答")
				assert.Empty(t, c.assistantAnswers(t))
				assert.Empty(t, c.receipts(t))
				assert.Equal(t, "ask", metaOf(t, c.stored(t, seq))["intent"], "自动识别的结论记在消息上：这条按提问处理了")
			},
		},
		{
			name: "提问、没有点名：助手回答", replies: []string{"ask", "执行者正在认领第一个动作"},
			content: "现在进度如何",
			check: func(t *testing.T, c addressingCase, seq int64) {
				t.Helper()
				assert.Equal(t, []string{"执行者正在认领第一个动作"}, c.assistantAnswers(t))
				assert.Len(t, c.model.Calls(), 2, "意图分类一次、回答一次")
				assert.Empty(t, c.pendingResponds(t))
				assert.EqualValues(t, seq, metaOf(t, c.stored(t, c.lastAssistantAnswer(t)))["reply_to"], "回答挂回那条消息")
			},
		},
		{
			name: "自动识别判不出来：消息照实记为未处理，落提示，既不执行也不回答", replies: []string{"不好说", "还是不好说"},
			mentions: []string{"monitor"}, content: "那个弄一下",
			check: func(t *testing.T, c addressingCase, seq int64) {
				t.Helper()
				assert.Equal(t, "undetermined", metaOf(t, c.stored(t, seq))["intent"], "没有结论的消息不标成指令")
				// 交代是系统落下的提示，不挂在助手名下
				assert.Equal(t, []string{"（没能判断这条消息是要执行还是提问，请重试）"}, contentsOf(c.notices(t)))
				assert.Empty(t, c.assistantAnswers(t), "没有回答，助手的回答一条都没有")
				assert.Empty(t, c.receipts(t))
				assert.Empty(t, c.pendingResponds(t))
				c.noWake(t)
				assert.Equal(t, "测试 http://a.test 的登录页", c.goal(t))
			},
		},
		{
			name: "问助手、点到执行者：执行者回应，助手不答", askOnly: true,
			mentions: []string{"executor"}, content: "这条请求为什么重放",
			check: func(t *testing.T, c addressingCase, seq int64) {
				t.Helper()
				assert.Equal(t, []worker.RespondRequest{{ConversationID: c.convID, TaskID: c.taskID, Member: "executor", ReplyTo: seq}},
					c.pendingResponds(t))
				assert.Empty(t, c.model.Calls(), "问助手不分类，助手也没被点到")
				assert.Nil(t, metaOf(t, c.stored(t, seq))["intent"], "问助手不经分类，没有结论可记")
			},
		},
		{
			name: "问助手、点到所有人：助手汇总", replies: []string{"都看过了，目前没有坐实的发现"}, askOnly: true,
			mentions: []string{"all"}, content: "大家都说说进展",
			check: func(t *testing.T, c addressingCase, seq int64) {
				t.Helper()
				assert.Equal(t, []string{"都看过了，目前没有坐实的发现"}, c.assistantAnswers(t))
				assert.Len(t, c.model.Calls(), 1)
				assert.Empty(t, c.pendingResponds(t), "通知全体不等于逐个回应")
			},
		},
		{
			name: "提问、点到评估者也点到助手：评估者回应，助手也答", replies: []string{"ask", "按记录，还在验证"},
			mentions: []string{"assistant", "evaluator"}, content: "那条假设验到哪了",
			check: func(t *testing.T, c addressingCase, seq int64) {
				t.Helper()
				assert.Equal(t, []worker.RespondRequest{{ConversationID: c.convID, TaskID: c.taskID, Member: "evaluator", ReplyTo: seq}},
					c.pendingResponds(t))
				assert.Equal(t, []string{"按记录，还在验证"}, c.assistantAnswers(t))
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tc := env.newCase(t, c.replies...)
			if c.live {
				_, err := tc.runs.Create(t.Context(), agentrun.NewParams{TaskID: tc.taskID})
				require.NoError(t, err)
			}
			if c.inFlight {
				_, err := explorationgraph.AssignAction(t.Context(), env.pool, tc.taskID, "看一下登录页有没有验证码")
				require.NoError(t, err)
			}
			msg := tc.say(t, c.content, c.mentions...)
			tc.followUp(t, msg, c.askOnly, c.mentions...)
			c.check(t, tc, msg.Seq)
		})
	}
}

// 点名执行者、任务已经结束：任务重开续接，动作照常指派，时间线上写明续接。
func TestAssignFromMessageReopensEndedTask(t *testing.T) {
	env := newAddressingEnv(t)
	tc := env.newCase(t)
	_, err := tc.tasks.Abort(t.Context(), tc.taskID, task.EndingStopped, "停止")
	require.NoError(t, err)
	msg := tc.say(t, "再看一下找回密码页", "executor") // 消息落在停止之后

	require.NoError(t, tc.svc.assignFromMessage(t.Context(), tc.taskID, "再看一下找回密码页", nil, msg.Seq, msg.CreatedAt))

	tk, err := tc.tasks.GetByID(t.Context(), tc.taskID)
	require.NoError(t, err)
	assert.Equal(t, task.StatusActive, tk.Status)
	assert.Equal(t, []string{"再看一下找回密码页"}, tc.userActions(t))
	latest, err := tc.runs.LatestByTask(t.Context(), tc.taskID)
	require.NoError(t, err)
	assert.Equal(t, agentrun.StatusPending, latest.Status, "重开的任务接着跑")
	var resumed bool
	for _, m := range tc.receiptsStatus(t) {
		if m == "dispatched:任务已续接" {
			resumed = true
		}
	}
	assert.True(t, resumed, "时间线上写明任务已续接")
	events := tc.auditEvents(t, audit.ActionTaskAssignAction)
	require.Len(t, events, 1)
	var details map[string]any
	require.NoError(t, json.Unmarshal(events[0].Metadata, &details))
	assert.Equal(t, true, details["reopened"])
	assert.Equal(t, "conversation", details["via"])
	assert.Equal(t, "再看一下找回密码页", details[audit.RequirementPreviewKey])
	assert.Equal(t, taskwake.KindActionAssigned, tc.nextWake(t).Kind)
}

// 消息之后任务被停止：停止是更晚的决定，这条指派不作数。
func TestAssignFromMessageYieldsToLaterStop(t *testing.T) {
	env := newAddressingEnv(t)
	tc := env.newCase(t)
	msg := tc.say(t, "再看一下找回密码页", "executor")
	_, err := tc.tasks.Abort(t.Context(), tc.taskID, task.EndingStopped, "停止")
	require.NoError(t, err)

	err = tc.svc.assignFromMessage(t.Context(), tc.taskID, "再看一下找回密码页", nil, msg.Seq, msg.CreatedAt)
	require.ErrorIs(t, err, errStoppedAfterMessage)
	assert.Empty(t, tc.userActions(t))
	tk, err := tc.tasks.GetByID(t.Context(), tc.taskID)
	require.NoError(t, err)
	assert.Equal(t, task.StatusAborted, tk.Status, "停止的任务不因一条让位的指派重开")
	tc.noWake(t)
}

// receiptsStatus 是会话里的任务状态节点（status:正文）。
func (c addressingCase) receiptsStatus(t *testing.T) []string {
	t.Helper()
	msgs, err := c.convs.ListMessages(t.Context(), c.convID, 0, 100)
	require.NoError(t, err)
	var out []string
	for _, m := range msgs {
		meta := metaOf(t, m)
		if meta["kind"] == "task_status" {
			out = append(out, meta["status"].(string)+":"+m.Content)
		}
	}
	return out
}

// 公开讨论不改任务：被点到的工作成员公开回应，助手只在自己被点到、或没有点到别人时回答；回复
// 一条还在等回应的求答是在作答，等着的成员自己会读到。
func TestDiscussionPosted(t *testing.T) {
	env := newAddressingEnv(t)
	t.Run("点到规划者：规划者回应", func(t *testing.T) {
		tc := env.newCase(t)
		msg := tc.discuss(t, workgroup.Discussion{Content: "为什么先测登录页", Mentions: []string{"planner"}})
		tc.svc.DiscussionPosted(t.Context(), tc.convID, msg)
		require.Eventually(t, func() bool { return len(tc.pendingResponds(t)) == 1 }, 5*time.Second, 20*time.Millisecond)
		assert.Equal(t, "planner", tc.pendingResponds(t)[0].Member)
		assert.Equal(t, msg.Seq, tc.pendingResponds(t)[0].ReplyTo)
		assert.Empty(t, tc.model.Calls(), "助手没被点到，不回答")
		assert.Equal(t, "测试 http://a.test 的登录页", tc.goal(t))
		tc.noWake(t)
	})
	t.Run("没有点名：助手挂在话题下回答", func(t *testing.T) {
		tc := env.newCase(t, "执行者正在认领第一个动作")
		msg := tc.discuss(t, workgroup.Discussion{Content: "那个动作开始了吗"})
		tc.svc.DiscussionPosted(t.Context(), tc.convID, msg)
		require.Eventually(t, func() bool { return len(tc.assistantAnswers(t)) == 1 }, 5*time.Second, 20*time.Millisecond)
		msgs, err := tc.convs.ListMessages(t.Context(), tc.convID, 0, 100)
		require.NoError(t, err)
		for _, m := range msgs {
			if m.Role == conversation.RoleAssistant && m.Kind == conversation.KindMessage {
				assert.EqualValues(t, msg.Seq, metaOf(t, m)["reply_to"])
			}
		}
		assert.Empty(t, tc.pendingResponds(t))
	})
	t.Run("点到所有人：助手汇总，不逐个回应", func(t *testing.T) {
		tc := env.newCase(t, "大家都在按计划推进")
		msg := tc.discuss(t, workgroup.Discussion{Content: "都说说进展", Mentions: []string{"all"}})
		tc.svc.DiscussionPosted(t.Context(), tc.convID, msg)
		require.Eventually(t, func() bool { return len(tc.assistantAnswers(t)) == 1 }, 5*time.Second, 20*time.Millisecond)
		assert.Empty(t, tc.pendingResponds(t))
	})
	t.Run("点到评估者与助手：评估者回应，助手也答", func(t *testing.T) {
		tc := env.newCase(t, "按记录，还在验证")
		msg := tc.discuss(t, workgroup.Discussion{Content: "那条假设验到哪了", Mentions: []string{"assistant", "evaluator"}})
		tc.svc.DiscussionPosted(t.Context(), tc.convID, msg)
		require.Eventually(t, func() bool { return len(tc.assistantAnswers(t)) == 1 && len(tc.pendingResponds(t)) == 1 }, 5*time.Second, 20*time.Millisecond)
		assert.Equal(t, "evaluator", tc.pendingResponds(t)[0].Member)
	})
	t.Run("回复一条等回应的求答：是作答，不再分派", func(t *testing.T) {
		tc := env.newCase(t)
		ask := tc.speech(t, constants.AgentCodeExecutor, "换不换入口？", true)
		msg := tc.discuss(t, workgroup.Discussion{Content: "先跳过验证码，测别的入口", ReplyTo: &ask.Seq, Mentions: []string{"planner"}})
		tc.svc.DiscussionPosted(t.Context(), tc.convID, msg)
		time.Sleep(150 * time.Millisecond)
		assert.Empty(t, tc.pendingResponds(t), "点名也不分派：等回应的执行者自己会读到")
		assert.Empty(t, tc.model.Calls())
		waiting, err := tc.convs.AskWaiting(t.Context(), tc.convID, ask.Seq)
		require.NoError(t, err)
		assert.True(t, waiting, "求答由等它的那一方结束")
	})
}

// discuss 以群主的身份发一条公开讨论。
func (c addressingCase) discuss(t *testing.T, d workgroup.Discussion) conversation.Message {
	t.Helper()
	msg, err := c.convs.PostDiscussion(t.Context(), c.convID, c.owner, d)
	require.NoError(t, err)
	return msg
}

// speech 以成员的身份发一条言（求答时 ask 为真）。
func (c addressingCase) speech(t *testing.T, member, content string, ask bool) conversation.Message {
	t.Helper()
	var mentions []string
	if ask {
		mentions = []string{"planner"}
	}
	msg, err := c.convs.PostSpeech(t.Context(), c.convID, conversation.Speech{AgentName: member, Content: content, Mentions: mentions, Ask: ask})
	require.NoError(t, err)
	return msg
}
