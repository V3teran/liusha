package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	llm "github.com/V3teran/liusha/internal/framework/llm"
)

type fakeDeps struct {
	findings  string
	genReply  string
	sawSystem bool
	appended  string
	published bool
	repliedTo int64         // 落消息时带的 reply_to（0 = 不是回应）
	history   []llm.Message // History 返回的上文（nil=空）
	sawBefore int64         // History 收到的截断序号
	sawMsgs   []llm.Message // GenerateStream 实际收到的消息序列（拼装断言用）

	provider      string // 这次回答用的模型（模型配置里的哪一行）与模型名，随结果交回
	model         string
	sawStreamConv string     // GenerateStream 收到的会话编号
	answeredBy    AnsweredBy // AppendAssistant 收到的「谁答的」

	record        Record // Record 返回的公开记录
	recordErr     error  // Record 的失败（nil = 成功）
	sawRecordAt   int64  // Record 收到的截断序号
	sawRecordConv string // Record 收到的会话
}

func (f *fakeDeps) Generate(_ context.Context, msgs []llm.Message, _ []llm.ToolSchema) (llm.Result, error) {
	for _, m := range msgs {
		if m.Role == llm.RoleSystem {
			f.sawSystem = true
		}
	}
	return llm.Result{Content: f.genReply, Provider: f.provider, Model: f.model}, nil
}

// GenerateStream 模拟流式：记录收到的会话与消息序列，并把整段回复切成三块逐段
// 回调（覆盖打字机链路）。
func (f *fakeDeps) GenerateStream(_ context.Context, conversationID string, msgs []llm.Message, _ []llm.ToolSchema, onText, _ func(chunk string)) (llm.Result, error) {
	f.sawStreamConv, f.sawMsgs = conversationID, msgs
	res, err := f.Generate(context.Background(), msgs, nil)
	if err != nil {
		return res, err
	}
	if onText != nil {
		runes := []rune(res.Content)
		step := len(runes)/3 + 1
		for i := 0; i < len(runes); i += step {
			onText(string(runes[i : i+step]))
		}
	}
	return res, nil
}

func (f *fakeDeps) History(_ context.Context, _ string, beforeSeq int64) ([]llm.Message, error) {
	f.sawBefore = beforeSeq
	return f.history, nil
}

func (f *fakeDeps) Record(_ context.Context, conversationID string, beforeSeq int64) (Record, error) {
	f.sawRecordConv, f.sawRecordAt = conversationID, beforeSeq
	return f.record, f.recordErr
}

func (f *fakeDeps) PublishDelta(_ context.Context, _, _, _ string) error { return nil }

func (f *fakeDeps) AppendAssistant(_ context.Context, _, content, _ string, replyTo int64, by AnsweredBy) ([]byte, error) {
	f.appended, f.repliedTo, f.answeredBy = content, replyTo, by
	return json.Marshal(map[string]string{"content": content})
}

func (f *fakeDeps) Publish(_ context.Context, _ string, _ []byte) error {
	f.published = true
	return nil
}

// 回答按这份会话给助手选的模型来：会话编号随调用交给分发层（它读会话上的选择）；这次回答用的模型
// 随消息记下。
func TestAnswerCarriesConversationAndRecordsModel(t *testing.T) {
	d := &fakeDeps{genReply: "好。", provider: "row-1", model: "m-1"}
	if err := New(d, Scene{}).Answer(context.Background(), "conv9", 3, "在吗"); err != nil {
		t.Fatal(err)
	}
	if d.sawStreamConv != "conv9" {
		t.Errorf("生成回答时应带上会话编号，实际 %q", d.sawStreamConv)
	}
	if d.answeredBy != (AnsweredBy{Code: "row-1", ID: "m-1"}) {
		t.Errorf("落消息时应记下这次回答用的模型，实际 %+v", d.answeredBy)
	}
}

func TestAnswer(t *testing.T) {
	d := &fakeDeps{genReply: "你好，想测哪个目标？直接描述即可开始。"}
	svc := New(d, Scene{})

	err := svc.Answer(context.Background(), "conv1", 7, "在吗")
	if err != nil {
		t.Fatal(err)
	}
	if !d.sawSystem {
		t.Error("应带 system prompt")
	}
	if d.appended != "你好，想测哪个目标？直接描述即可开始。" {
		t.Errorf("应落 assistant 回答，得 %q", d.appended)
	}
	if !d.published {
		t.Error("应 publish SSE")
	}
}

// TestAnswer_OversizedMessageClamped 病态超长消息进上下文前被钳制：末条 user 有界。
func TestAnswer_OversizedMessageClamped(t *testing.T) {
	huge := strings.Repeat("贴", 40000) // 40k runes > 32k 上限
	d := &fakeDeps{genReply: "收到"}
	svc := New(d, Scene{})
	if err := svc.Answer(context.Background(), "conv1", 3, huge); err != nil {
		t.Fatal(err)
	}
	last := d.sawMsgs[len(d.sawMsgs)-1]
	assert.LessOrEqual(t, len([]rune(last.Content)), 32000+len("…（截断）"),
		"末条消息必须钳制到上限内")
	// 探针必须按 rune 切（huge[:30000] 是字节切片，只取到 1 万字会让计数失真）
	probe := string([]rune(huge)[:30000])
	assert.Equal(t, 1, strings.Count(strings.Join(contentOf(d.sawMsgs), "\x00"), probe),
		"当前消息只应出现一次")
}

func contentOf(msgs []llm.Message) []string {
	out := make([]string, len(msgs))
	for i, m := range msgs {
		out[i] = m.Content
	}
	return out
}

// TestAnswer_HistoryInjected 验证多轮对话：上文参与拼装（连续追问不失忆），
// 当前消息仍作为末条 user。
func TestAnswer_HistoryInjected(t *testing.T) {
	d := &fakeDeps{
		genReply: "好的，改打 8443。",
		history: []llm.Message{
			{Role: llm.RoleUser, Content: "在吗"},
			{Role: llm.RoleAssistant, Content: "你好，想测哪个目标？"},
			{Role: llm.RoleUser, Content: "扫 8080 上的 web"},
			{Role: llm.RoleAssistant, Content: "8080 是 tomcat，默认页无洞。"},
		},
	}
	svc := New(d, Scene{})
	if err := svc.Answer(context.Background(), "conv1", 9, "换 8443 再试"); err != nil {
		t.Fatal(err)
	}
	// system + 4 条上文 + 当前消息
	got := d.sawMsgs
	if len(got) != 6 {
		t.Fatalf("期望 6 条消息（system+4 上文+当前），得 %d", len(got))
	}
	if got[len(got)-1].Content != "换 8443 再试" {
		t.Errorf("末条应是当前消息，得 %q", got[len(got)-1].Content)
	}
}

// 上文按当前消息的序号截断：带可内联附件时交给回答的文本拼接过附件内容，与库里的原文不同，
// 按正文排除不掉当前消息；同一对话的同文消息按正文排除还会互相误删。
func TestAnswer_HistoryCutAtCurrentSeq(t *testing.T) {
	d := &fakeDeps{genReply: "看过了"}
	svc := New(d, Scene{})
	if err := svc.Answer(context.Background(), "conv1", 42, "看看附件\n\n【附件 a.txt】\n内容"); err != nil {
		t.Fatal(err)
	}
	if d.sawBefore != 42 {
		t.Fatalf("上文应截在当前消息（序号 42）之前，得 %d", d.sawBefore)
	}
}

func (f *fakeDeps) FindingsSummary(_ context.Context, _, _ string) (string, error) {
	return f.findings, nil
}

// 背景与工作团队同一份：场景正文整份给到助手（与四个智能体同一个写法），群公告另成一块排在
// 场景之后；两样都没有时系统提示词只有角色一句话。
func TestSceneShared(t *testing.T) {
	d := &fakeDeps{}
	scene := Scene{ScenarioName: "订单核对", ScenarioBody: "核对订单导出与页面统计是否一致", Announcement: "所有报告用中文。"}
	svc := New(d, scene)
	if err := svc.Answer(t.Context(), "one", 1, "你好"); err != nil {
		t.Fatal(err)
	}
	prompt := d.sawMsgs[0].Content
	assert.Contains(t, prompt, `<scenario name="订单核对">`+"\n核对订单导出与页面统计是否一致\n</scenario>")
	assert.Contains(t, prompt, "<announcement>\n所有报告用中文。\n</announcement>")
	assert.Less(t, strings.Index(prompt, "</scenario>"), strings.Index(prompt, "<announcement>"), "公告排在场景之后")

	plain := New(d, Scene{}).prompt()
	assert.NotContains(t, plain, "<scenario")
	assert.NotContains(t, plain, "<announcement")
	assert.Contains(t, plain, "你是助手")
}

// 助手认识群里的成员：工作群的名册（群主、助手自己、四个工作成员与各自的职责）排在场景之后、公告之前，
// 成员与职责取自智能体配置（由调用方给进 Scene）；群主没能确定时照实写「待确认」。普通会话写明只有
// 提问的人和助手、发出任务后才成为工作群。没给成员名册就不出这一块。
func TestMembersBlock(t *testing.T) {
	d := &fakeDeps{}
	svc := New(d, Scene{
		ScenarioName: "订单核对", ScenarioBody: "核对订单导出与页面统计是否一致", Announcement: "所有报告用中文。",
		Members: &Members{Workgroup: true, Owner: "alice", Team: []Member{
			{Name: "规划者", Description: "制订及修订工作计划"},
			{Name: "执行者", Description: "完成分配的工作并报告实际情况"},
		}},
	})
	if err := svc.Answer(t.Context(), "one", 1, "群里都有谁？"); err != nil {
		t.Fatal(err)
	}
	prompt := d.sawMsgs[0].Content
	assert.Contains(t, prompt, "<members>\n群主 alice："+OwnerDuty+"。\n"+MemberName+"（你）："+MemberDescription+"\n")
	assert.Contains(t, prompt, "规划者：制订及修订工作计划\n执行者：完成分配的工作并报告实际情况\n</members>")
	assert.Less(t, strings.Index(prompt, "</scenario>"), strings.Index(prompt, "<members>"), "成员排在场景之后")
	assert.Less(t, strings.Index(prompt, "</members>"), strings.Index(prompt, "<announcement>"), "公告排在成员之后")

	pending := New(d, Scene{Members: &Members{Workgroup: true}}).prompt()
	assert.Contains(t, pending, "群主 （待确认）："+OwnerDuty)

	plain := New(d, Scene{Members: &Members{}}).prompt()
	assert.Contains(t, plain, "这是一个普通会话")
	assert.Contains(t, plain, "规划者、执行者、评估者、监察者四个工作成员")
	assert.NotContains(t, plain, "群主 ")

	assert.NotContains(t, New(d, Scene{}).prompt(), "<members>")
}

// 公开记录排在问题之前交给助手，每条带着可照抄的出处编号；截断序号与上文同一个（当前消息之前）。
func TestRecordPrecedesQuestion(t *testing.T) {
	d := &fakeDeps{genReply: "执行者报告导出 126 条。〔#18〕", record: Record{
		Entries: []Entry{
			{Seq: 15, Author: "alice", Text: "请核对订单汇总。"},
			{Seq: 18, Author: "执行者", Text: "订单导出共 126 条，页面统计 128 条。"},
			{Seq: 20, Author: "系统", Text: "任务已暂停（进度保留）"},
		},
		More: true,
	}}
	if err := New(d, Scene{}).Answer(t.Context(), "c1", 21, "目前整体情况怎么样？"); err != nil {
		t.Fatal(err)
	}
	last := d.sawMsgs[len(d.sawMsgs)-1].Content
	head, question, ok := strings.Cut(last, "</records>\n\n")
	assert.True(t, ok, "记录块之后应是当前问题，得 %q", last)
	assert.True(t, strings.HasPrefix(head, "<records>\n"), "记录块在最前，得 %q", head)
	assert.Contains(t, head, "〔#18 执行者〕订单导出共 126 条，页面统计 128 条。")
	assert.Contains(t, head, "〔#15 alice〕请核对订单汇总。")
	assert.Contains(t, head, "〔#20 系统〕任务已暂停（进度保留）")
	assert.Contains(t, head, "〔#序号〕")
	assert.Contains(t, head, "更早的记录没有列出")
	assert.Equal(t, "目前整体情况怎么样？", question)
	if d.sawRecordAt != 21 || d.sawRecordConv != "c1" {
		t.Errorf("公开记录应截在当前消息（序号 21）之前，得会话 %q 序号 %d", d.sawRecordConv, d.sawRecordAt)
	}
}

// 没有公开记录（新会话的第一句）时不出现记录块，问题原样交给助手。
func TestNoRecordNoBlock(t *testing.T) {
	d := &fakeDeps{genReply: "你好"}
	if err := New(d, Scene{}).Answer(t.Context(), "c1", 1, "在吗"); err != nil {
		t.Fatal(err)
	}
	assert.Equal(t, "在吗", d.sawMsgs[len(d.sawMsgs)-1].Content)
}

// 读不到公开记录就不回答：带着残缺的记录总结，比明说答不了更糟。
func TestRecordReadFailureFailsAnswer(t *testing.T) {
	d := &fakeDeps{genReply: "不该到这里", recordErr: errors.New("库不可用")}
	err := New(d, Scene{}).Answer(t.Context(), "c1", 5, "总结一下")
	assert.ErrorContains(t, err, "读公开记录")
	assert.Empty(t, d.sawMsgs, "读不到记录就不该发起生成")
}

// 预算从最新的一条往回装：装不下的丢、标记还有更早的；只有最新的一条且它自己超预算时留开头。
func TestFitRecord(t *testing.T) {
	long := strings.Repeat("字", 3000) // 约 4500 token，单独一条就超过 4000 的预算
	r := Record{Entries: []Entry{
		{Seq: 1, Author: "执行者", Text: long},
		{Seq: 2, Author: "规划者", Text: strings.Repeat("字", 2000)},
		{Seq: 3, Author: "评估者", Text: "两处差异已坐实。"},
	}}
	got := fitRecord(r, recordTokens)
	if len(got.Entries) != 2 || got.Entries[0].Seq != 2 || got.Entries[1].Seq != 3 {
		t.Fatalf("应丢掉最旧的一条、保住最新两条，得 %+v", got.Entries)
	}
	assert.True(t, got.More, "丢了条目要标明还有更早的记录")

	alone := fitRecord(Record{Entries: []Entry{{Seq: 9, Author: "执行者", Text: long}}}, recordTokens)
	if len(alone.Entries) != 1 {
		t.Fatalf("最新的一条自己超预算时留开头，得 %+v", alone.Entries)
	}
	assert.True(t, strings.HasSuffix(alone.Entries[0].Text, "…（截断）"))
	assert.LessOrEqual(t, llm.EstimateTokens(alone.Entries[0].Text), recordTokens+8, "截断说明几个字不计入预算")
	assert.False(t, alone.More, "截断写在条目自己的末尾，不是说还有更早的记录")
}

func TestAnswerTask(t *testing.T) {
	d := &fakeDeps{
		findings: "1. [high] SQLi at /login",
		genReply: "那个 SQLi 在登录框，参数 user 未过滤。",
	}
	svc := New(d, Scene{})
	err := svc.AnswerTask(context.Background(), "conv1", "scan1", 12, "解释下那个 SQLi")
	if err != nil {
		t.Fatal(err)
	}
	if d.sawBefore != 12 {
		t.Errorf("上文应截在当前消息（序号 12）之前，得 %d", d.sawBefore)
	}
	if d.appended != "那个 SQLi 在登录框，参数 user 未过滤。" {
		t.Errorf("应落 assistant 回答，得 %q", d.appended)
	}
	if !d.published {
		t.Error("应 publish SSE")
	}
}

// 回答公开讨论里的一条消息：依据不变，结论挂在那条消息的话题下；普通问答不挂。
func TestAsReply(t *testing.T) {
	for _, c := range []struct {
		name string
		opts []Option
		want int64
	}{{name: "普通问答不挂", want: 0}, {name: "公开讨论挂在原消息下", opts: []Option{AsReply()}, want: 31}} {
		t.Run(c.name, func(t *testing.T) {
			d := &fakeDeps{genReply: "还没有，执行者正在认领"}
			if err := New(d, Scene{}).Answer(t.Context(), "c1", 31, "那个动作开始了吗", c.opts...); err != nil {
				t.Fatal(err)
			}
			if d.repliedTo != c.want {
				t.Fatalf("reply_to 应为 %d，得 %d", c.want, d.repliedTo)
			}
		})
	}
}

// 前端名册里助手的那一行与这里是同一份身份：新对话的输入框还没有会话可查，成员选择器用的是前端自己的
// 一份常量。它的代码、名字、职责必须与这里逐字相同，否则群主在抽屉里看到的、别人点名用的与助手自述的
// 对不上。
func TestFrontendRosterShowsTheSameAssistant(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "web", "src", "features", "workgroup", "useWorkgroup.ts"))
	if err != nil {
		t.Fatalf("读前端的成员名册: %v", err)
	}
	source := string(src)
	start := strings.Index(source, "export const ASSISTANT_MEMBER")
	if start < 0 {
		t.Fatal("前端的成员名册里找不到 ASSISTANT_MEMBER")
	}
	block, _, ok := strings.Cut(source[start:], "\n}\n")
	if !ok {
		t.Fatal("ASSISTANT_MEMBER 没有收尾")
	}
	for field, want := range map[string]string{"code": MemberCode, "name": MemberName, "description": MemberDescription} {
		m := regexp.MustCompile(`(?m)^\s*` + field + `:\s*['"](.*)['"],?\s*$`).FindStringSubmatch(block)
		if m == nil || m[1] != want {
			t.Errorf("前端 ASSISTANT_MEMBER 的 %s 应为 %q，与助手包里的定义一致", field, want)
		}
	}
}
