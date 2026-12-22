//go:build integration

package dispatch

import (
	"slices"
	"testing"
	"time"

	"github.com/V3teran/liusha/internal/assignment"
	"github.com/V3teran/liusha/internal/conversation"
	fwllm "github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/scenariostore"
	"github.com/V3teran/liusha/internal/task"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 场景跟着会话走：普通会话里带了一次选择就记在会话上，助手按它带着场景背景；之后的消息没再选时沿用，
// 刷新、隔天再来不变。从没选过是缺省场景，明确选了无场景就一直没有场景；点名的场景用不了时这条消息
// 不发、会话上也不留下它。绑定了任务的会话不改——场景以任务建时的快照为准。
func TestScenarioFollowsTheConversation(t *testing.T) {
	env := newAddressingEnv(t)
	c := env.newCase(t, "答", "答", "答", "答", "答", "答", "答")
	c.svc.Scenarios = fakeScenarioResolver{
		"pentest": {Code: "pentest", Name: "渗透测试", Body: "缺省场景的正文", Enabled: true},
		"ctf":     {Code: "ctf", Name: "CTF", Body: "CTF 场景的正文", Enabled: true},
	}
	ctx := t.Context()
	conv, err := env.convs.CreateConversation(ctx, "t", "")
	require.NoError(t, err)

	// count 数一个会话里某一类消息：role 为 assistant 且是消息的数助手的回答，role 为 user 的数人的消息
	count := func(id string, role conversation.Role) int {
		t.Helper()
		msgs, err := env.convs.ListMessages(ctx, id, 0, 100)
		require.NoError(t, err)
		n := 0
		for _, m := range msgs {
			if m.Role == role && m.Kind == conversation.KindMessage {
				n++
			}
		}
		return n
	}
	waitAnswer := func(id string, before int) {
		t.Helper()
		require.Eventually(t, func() bool { return count(id, conversation.RoleAssistant) > before },
			15*time.Second, 50*time.Millisecond, "助手没有回答")
	}
	lastPrompt := func() string {
		t.Helper()
		calls := c.model.Calls()
		require.NotEmpty(t, calls)
		for _, m := range calls[len(calls)-1].Messages {
			if m.Role == fwllm.RoleSystem {
				return m.Content
			}
		}
		t.Fatal("回答没有带系统提示词")
		return ""
	}
	stored := func(id string) *string {
		t.Helper()
		got, err := env.convs.GetConversation(ctx, id)
		require.NoError(t, err)
		return got.Scenario
	}
	// ask 在普通会话里问助手一句：chosen 是这一次带的场景选择（nil = 没带），返回助手回答用的系统提示词
	ask := func(text string, chosen *string) string {
		t.Helper()
		answers, users := count(conv.ID, conversation.RoleAssistant), count(conv.ID, conversation.RoleUser)
		_, err := c.svc.HandleMessage(ctx, conv.ID, text, nil, chosen, true, nil, nil)
		require.NoError(t, err)
		waitAnswer(conv.ID, answers)
		assert.Equal(t, users+1, count(conv.ID, conversation.RoleUser), "一条消息只落一条人的消息")
		return lastPrompt()
	}
	none, ctf, missing := "", "ctf", "nope"

	assert.Nil(t, stored(conv.ID))
	assert.Contains(t, ask("从没选过", nil), "缺省场景的正文")

	prompt := ask("明确选了无场景", &none)
	require.NotNil(t, stored(conv.ID))
	assert.Empty(t, *stored(conv.ID))
	assert.NotContains(t, prompt, "缺省场景的正文")

	prompt = ask("没再选", nil)
	require.NotNil(t, stored(conv.ID), "没带选择时沿用会话上一次选的")
	assert.Empty(t, *stored(conv.ID))
	assert.NotContains(t, prompt, "场景的正文")

	assert.Contains(t, ask("换了一个场景", &ctf), "CTF 场景的正文")
	require.NotNil(t, stored(conv.ID))
	assert.Equal(t, "ctf", *stored(conv.ID))

	prompt = ask("换过之后没再选", nil)
	require.NotNil(t, stored(conv.ID))
	assert.Equal(t, "ctf", *stored(conv.ID))
	assert.Contains(t, prompt, "CTF 场景的正文")

	msgs, err := env.convs.ListMessages(ctx, conv.ID, 0, 100)
	require.NoError(t, err)
	_, err = c.svc.HandleMessage(ctx, conv.ID, "点名的场景用不了", nil, &missing, true, nil, nil)
	require.ErrorIs(t, err, scenariostore.ErrUnavailable)
	after, err := env.convs.ListMessages(ctx, conv.ID, 0, 100)
	require.NoError(t, err)
	assert.Len(t, after, len(msgs), "场景用不了时这条消息不发")
	require.NotNil(t, stored(conv.ID))
	assert.Equal(t, "ctf", *stored(conv.ID), "也不把用不了的场景留在会话上")

	answers := count(c.convID, conversation.RoleAssistant)
	_, err = c.svc.HandleMessage(ctx, c.convID, "工作群里带了一次选择", nil, &ctf, true, nil, nil)
	require.NoError(t, err)
	waitAnswer(c.convID, answers)
	assert.Nil(t, stored(c.convID), "绑定了任务的会话不改场景：以任务建时的快照为准")
	assert.NotContains(t, lastPrompt(), "CTF 场景的正文")
}

// 会话上记下的场景也跟着被判为要执行的那条消息走：之后没带选择的消息建出的任务，用的就是它。
func TestScenarioStoredShapesTheNewTask(t *testing.T) {
	env := newAddressingEnv(t)
	// 假模型的应答按调用先后：第一句的问答、第二句的意图分类
	c := env.newCase(t, "答", "action")
	c.svc.Scenarios = fakeScenarioResolver{
		"pentest": {Code: "pentest", Name: "渗透测试", Body: "缺省场景的正文", Enabled: true},
		"ctf":     {Code: "ctf", Name: "CTF", Body: "CTF 场景的正文", Enabled: true},
	}
	c.svc.Assignments = assignment.NewStore(env.pool)
	c.svc.Sandboxes = []string{"main"}
	ctx := t.Context()
	conv, err := env.convs.CreateConversation(ctx, "t", "")
	require.NoError(t, err)
	ctf := "ctf"
	_, err = c.svc.HandleMessage(ctx, conv.ID, "先问一句", nil, &ctf, true, nil, nil)
	require.NoError(t, err)
	// 等第一句的回答落地再发第二句：两次调用按先后取应答
	require.Eventually(t, func() bool {
		msgs, err := env.convs.ListMessages(ctx, conv.ID, 0, 100)
		return err == nil && slices.ContainsFunc(msgs, func(m conversation.Message) bool {
			return m.Role == conversation.RoleAssistant && m.Kind == conversation.KindMessage
		})
	}, 15*time.Second, 50*time.Millisecond, "助手没有回答")

	_, err = c.svc.HandleMessage(ctx, conv.ID, "去测一下 a.test 的登录页", nil, nil, false, nil, nil)
	require.NoError(t, err)
	var created task.Task
	require.Eventually(t, func() bool {
		got, err := env.convs.GetConversation(ctx, conv.ID)
		if err != nil || got.TaskID == "" {
			return false
		}
		created, err = env.tasks.GetByID(ctx, got.TaskID)
		return err == nil
	}, 15*time.Second, 50*time.Millisecond, "要执行的消息没有建出任务")
	require.NotNil(t, created.Scenario, "任务带着会话上存的场景")
	assert.Equal(t, "ctf", created.Scenario.Code)
	assert.Equal(t, "CTF", created.Scenario.Name)
	assert.Equal(t, "去测一下 a.test 的登录页", created.Goal)
}
