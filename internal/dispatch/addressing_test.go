package dispatch

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/V3teran/liusha/internal/assistant"
	"github.com/V3teran/liusha/internal/attachment"
	"github.com/V3teran/liusha/internal/constants"
	"github.com/V3teran/liusha/internal/framework/workgroup"
)

func testGroup() group {
	return group{working: slices.Clone(workingMembers), names: workgroup.Names{
		assistant.MemberCode: assistant.MemberName, workgroup.MentionAll: workgroup.MentionAllName,
		constants.AgentCodePlanner: "规划者", constants.AgentCodeExecutor: "执行者",
		constants.AgentCodeEvaluator: "评估者", constants.AgentCodeMonitor: "监察者",
	}}
}

// 点名是投递地址：芯片点的与正文里手敲的合在一起算；@所有人 是通知全体，不落到哪一个成员头上；
// 助手只在自己被点到、点了所有人、或没点到工作成员时回答。
func TestGroupAddress(t *testing.T) {
	cases := []struct {
		name       string
		mentions   []string
		content    string
		found      []string
		broadcast  bool
		responders []string
		assistant  bool
	}{
		{name: "没有点名：助手回答", content: "现在进度如何", assistant: true},
		{name: "芯片点到规划者：规划者回应，助手不答", mentions: []string{"planner"}, content: "为什么先测登录页",
			found: []string{"planner"}, responders: []string{"planner"}},
		{name: "手敲的点名也算", content: "@执行者 去看一下登录页", found: []string{"executor"}, responders: []string{"executor"}},
		{name: "点到几个按出现的先后", content: "请@评估者 和 @执行者 看一下",
			found: []string{"evaluator", "executor"}, responders: []string{"evaluator", "executor"}},
		{name: "芯片与手敲重复只算一个", mentions: []string{"planner"}, content: "@规划者 为什么",
			found: []string{"planner"}, responders: []string{"planner"}},
		{name: "芯片在前，手敲的在后", mentions: []string{"monitor"}, content: "@规划者 为什么",
			found: []string{"monitor", "planner"}, responders: []string{"monitor", "planner"}},
		{name: "所有人：通知全体，助手汇总", mentions: []string{"all"}, content: "都看一下",
			found: []string{"all"}, broadcast: true, assistant: true},
		{name: "正文里的所有人也一样", content: "@所有人 注意", found: []string{"all"}, broadcast: true, assistant: true},
		{name: "所有人盖过具体的人", mentions: []string{"executor", "all"}, content: "看",
			found: []string{"executor", "all"}, broadcast: true, assistant: true},
		{name: "只点助手", mentions: []string{"assistant"}, content: "平台能做什么", found: []string{"assistant"}, assistant: true},
		{name: "点到规划者也点到助手", mentions: []string{"planner", "assistant"}, content: "解释一下",
			found: []string{"planner", "assistant"}, responders: []string{"planner"}, assistant: true},
		{name: "邮箱里的 @ 不算点名", content: "联系 a@planner.com 看看", assistant: true},
		{name: "点不到的成员不留", mentions: []string{"stranger", "assistant"}, content: "看看", found: []string{"assistant"}, assistant: true},
		{name: "群外的名字不认", content: "@陌生人 看看", assistant: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := testGroup().address(c.mentions, c.content)
			assert.Equal(t, addressed{found: c.found, broadcast: c.broadcast, responders: c.responders, assistant: c.assistant}, got)
		})
	}
}

// 普通会话里没有工作成员：点名落不到谁头上，都是助手回答；点到工作成员的芯片也不随消息留下。
func TestGroupAddressWithoutWorkingMembers(t *testing.T) {
	g := testGroup()
	for _, code := range workingMembers {
		delete(g.names, code)
	}
	g.working = nil
	got := g.address([]string{"planner", "assistant"}, "@执行者 看看")
	assert.Equal(t, addressed{found: []string{"assistant"}, assistant: true}, got)
}

// 要执行的消息进的正式入口：点到执行者就是指派给它；只点到监察者是请它复核；其余是补充要求。
func TestAddressedFormal(t *testing.T) {
	cases := []struct {
		name       string
		responders []string
		broadcast  bool
		want       handling
	}{
		{name: "没有点名：补充要求", want: handleRequire},
		{name: "规划者：补充要求", responders: []string{"planner"}, want: handleRequire},
		{name: "评估者：补充要求", responders: []string{"evaluator"}, want: handleRequire},
		{name: "执行者：指派动作", responders: []string{"executor"}, want: handleAssign},
		{name: "执行者与规划者：指派动作", responders: []string{"executor", "planner"}, want: handleAssign},
		{name: "监察者：请它复核", responders: []string{"monitor"}, want: handleReview},
		{name: "监察者与规划者：补充要求", responders: []string{"monitor", "planner"}, want: handleRequire},
		{name: "所有人：对团队的要求", broadcast: true, want: handleRequire},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.want, addressed{responders: c.responders, broadcast: c.broadcast}.formal())
		})
	}
}

// 点名标记不进动作指令，也不进任务目标；除此之外正文原样保留。
func TestGroupBody(t *testing.T) {
	g := testGroup()
	assert.Equal(t, "去看一下登录页", g.body("@执行者 去看一下登录页"))
	assert.Equal(t, "看一下登录页", g.body("@所有人 看一下登录页"))
	assert.Equal(t, "解释一下", g.body("解释一下 "))
	assert.Equal(t, "POST /login\nHost: a.test", g.body("POST /login\nHost: a.test"), "没有点名时正文不动")
	assert.Equal(t, "联系 a@planner.com", g.body("联系 a@planner.com"))
	assert.Empty(t, g.body("@执行者"), "只剩点名时正文为空")
}

// memberName 取成员显示名（生效配置），认不出的代码原样返回——提示文案里至少能对上号。
func TestMemberName(t *testing.T) {
	s := &Service{}
	ctx := t.Context()
	name := s.memberName(ctx, "executor")
	if name == "" || name == "executor" {
		t.Fatalf("应取出厂显示名，得 %q", name)
	}
	if got := s.memberName(ctx, "no-such-member"); got != "no-such-member" {
		t.Fatalf("认不出的代码应原样返回，得 %q", got)
	}
}

// attachmentMeta 把附件引用序列化进用户消息 metadata；空引用返回 nil（metadata 列保持 NULL）。
func TestAttachmentMeta(t *testing.T) {
	if got := attachmentMeta(nil); got != nil {
		t.Fatalf("空引用应返回 nil，得 %s", got)
	}
	refs := []attachment.Ref{{Name: "报告.pdf", Size: 12, Path: ".staging/c1/u/报告.pdf"}}
	got := attachmentMeta(refs)
	if got == nil {
		t.Fatal("带引用应返回 metadata")
	}
	var meta struct {
		Attachments []attachment.Ref `json:"attachments"`
	}
	if err := json.Unmarshal(got, &meta); err != nil {
		t.Fatalf("metadata 应是合法 JSON: %v", err)
	}
	if len(meta.Attachments) != 1 || meta.Attachments[0].Name != "报告.pdf" {
		t.Fatalf("引用应原样进 metadata，得 %s", got)
	}
}
