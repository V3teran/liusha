// Package assistant 是会话里的问答身份：日常交流、介绍群里的成员、解释已有的工作记录、回答对已有结果的
// 疑问。它不参与任务控制，也没有工具——回答只依据它读得到的东西：与工作团队同一份场景、群里的成员、
// 工作群的公告、本会话的对话上文与公开记录、关联任务的已有结果。
package assistant

import (
	"context"
	"fmt"
	"strings"

	"github.com/V3teran/liusha/internal/agentbase"
	llm "github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/scenario"
	"github.com/V3teran/liusha/internal/textx"
)

// Scene 是助手回答时所处的背景，都是只读的资料，不带来任何角色的工具与权限。
type Scene struct {
	ScenarioName string // 场景的显示名
	ScenarioBody string // 场景正文（与四个智能体拿到的是同一份）
	// Members 是群里的成员与职责（nil = 这一次不带成员名册）。助手据此介绍成员：群里都有谁、谁负责什么。
	Members      *Members
	Announcement string // 工作群当前的公告（空 = 没有）
}

// Member 是工作群里一个工作成员在名册里的样子：显示名与职责，取自它的生效配置。
type Member struct {
	Name        string
	Description string
}

// Members 是助手看到的群成员。普通会话只有提问的人与助手；工作群另有群主与四个工作成员。
type Members struct {
	Workgroup bool
	// Owner 是群主的账号名；没能确定时为空（时间线上写「群主待确认」）。
	Owner string
	Team  []Member
}

// 助手在名册里的身份：成员代码、显示名与一句职责。名册上它那一行（前端）、点名时它的叫法（接口层与
// 认知循环）、它自己的角色说明都用这一份——各处各写一句，改了一处其余就对不上。
const (
	MemberCode        = "assistant"
	MemberName        = "助手"
	MemberDescription = "回答问题、介绍成员、总结群里的公开记录；不参与任务执行，也不代替人做决定。"
)

// OwnerDuty 是群主在群里的职责（固定的产品定义：群主不是一个可配置的角色）。成员抽屉里群主那一行
// 与助手看到的名册是同一句。
const OwnerDuty = "发起工作、参与交流、管理群公告、作出正式决定"

// block 把成员名册渲染成一块资料：只陈述谁在群里、各自负责什么，不附指导语。
func (m *Members) block() string {
	var b strings.Builder
	b.WriteString("<members>\n")
	if !m.Workgroup {
		b.WriteString("这是一个普通会话，没有任务：成员只有提问的人和助手（你）。提问的人发出要执行的任务后，" +
			"这里会成为工作群，提问的人就是群主，另多出规划者、执行者、评估者、监察者四个工作成员。\n")
	} else {
		owner := m.Owner
		if owner == "" {
			owner = "（待确认）"
		}
		fmt.Fprintf(&b, "群主 %s：%s。\n", owner, OwnerDuty)
		fmt.Fprintf(&b, "%s（你）：%s\n", MemberName, MemberDescription)
		for _, member := range m.Team {
			fmt.Fprintf(&b, "%s：%s\n", member.Name, member.Description)
		}
	}
	b.WriteString("</members>")
	return b.String()
}

// Entry 是公开记录里的一条：Seq 是标注出处用的编号，Author 是成员的显示名（任务状态节点是「系统」）。
type Entry struct {
	Seq    int64
	Author string
	Text   string
}

// Record 是本会话当前的公开记录（Deps.Record 的结果）。
type Record struct {
	Entries []Entry // 时间正序
	More    bool    // 还有更早的记录没有取回
}

// Deps 不包含执行或任务控制接口。
type Deps interface {
	// FindingsSummary 返回该 (conversationID, taskID) 关联 task 的 finding 文本摘要。
	FindingsSummary(ctx context.Context, conversationID, taskID string) (string, error)
	// History 取本会话里序号小于 beforeSeq（当前这条消息）的对话上文（user/assistant，
	// 排除 agent 过程事件，时间正序、已钳制）——多轮会话记忆的来源。读取失败返回 error。
	History(ctx context.Context, conversationID string, beforeSeq int64) ([]llm.Message, error)
	// Record 取本会话里序号小于 beforeSeq 的最近公开记录：公开讨论、各智能体一轮的结论、任务状态。
	// 读取失败返回 error——答不了可以明说，凭不全的记录回答不行。
	Record(ctx context.Context, conversationID string, beforeSeq int64) (Record, error)
	// GenerateStream 流式生成：正文与扩展思考增量分别回调（可空）。按这份会话给助手选的模型来
	// （conversationID）：没另选就是助手的模型池。
	GenerateStream(ctx context.Context, conversationID string, msgs []llm.Message, tools []llm.ToolSchema, onText, onThinking func(chunk string)) (llm.Result, error)
	// PublishDelta 广播一帧增量（channel ∈ {text, thinking}）。
	PublishDelta(ctx context.Context, conversationID, channel, text string) error
	// AppendAssistant 落 assistant 消息（KindMessage，metadata.thinking 携带
	// 思考终稿供前端折叠区回看），返回该消息的 SSE JSON payload。replyTo 大于 0 表示这是对
	// 公开讨论里那一条消息的回应：随消息记下 reply_to，回答挂在它的话题下。by 是这次回答
	// 用的模型，随消息记下（显示名由实现方补上，见 AnsweredBy）：同一个会话里换过模型时，
	// 看得出哪条回答是谁答的。
	AppendAssistant(ctx context.Context, conversationID, content, thinking string, replyTo int64, by AnsweredBy) ([]byte, error)
	// Publish 把消息 payload 推 SSE。
	Publish(ctx context.Context, conversationID string, payload []byte) error
}

// AnsweredBy 是这次回答用的模型：模型配置里的哪一行（Code）与模型名（ID）。Name 是那一行的显示名，
// 由落消息的一方在落的那一刻取定（它看得到模型配置）——行之后被停用、改名或删掉，这条回答上的
// 标签不变；取不到显示名时界面退回显示模型名。
type AnsweredBy struct {
	Code string `json:"code"`
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

type Service struct {
	deps  Deps
	scene Scene
}

func New(deps Deps, scene Scene) *Service { return &Service{deps: deps, scene: scene} }

const maxUserMessageRunes = 32000

// recordTokens 是公开记录的总预算（估算 token）：记录是回答的背景而不是主体，与对话上文
// 同一预算（dispatch 的 recentTurnTokens），超出即从最旧的丢起。
const recordTokens = 4000

// RecordEntries 是一次取回公开记录的条数上限：预算之内装不下的不必取，任务状态节点只有十来个 token，
// 这个条数下预算用不满的情况只在时间线几乎全是状态节点时出现。
const RecordEntries = 100

const role = "你是助手，负责日常交流与只读答疑。用简洁中文回答，不冒充其他成员，不声称已执行操作或获得批准。依据不足时说明缺少哪些信息，不编造工作进展。"

// 系统提示词：角色 → 场景 → 成员 → 群公告。场景、成员与公告都是包在边界标签里的资料；场景与公告
// 和四个智能体拿到的同一份、同一个写法，各自成块，不混在一起。
func (s *Service) prompt() string {
	prompt := scenario.Append(role, scenario.Render(s.scene.ScenarioName, s.scene.ScenarioBody))
	if s.scene.Members != nil {
		prompt += "\n\n" + s.scene.Members.block()
	}
	if block := agentbase.RenderAnnouncement(s.scene.Announcement); block != "" {
		prompt += "\n\n" + block
	}
	return prompt
}

// Option 是回答的一个可选做法。
type Option func(*options)

type options struct {
	reply bool
}

// AsReply 表示这条消息是公开讨论里的一条：回答挂在它的话题下（reply_to），不另起一问一答。
func AsReply() Option { return func(o *options) { o.reply = true } }

// Answer 回答一条不需要查任务结果的消息（普通会话里的交流与提问）。
func (s *Service) Answer(ctx context.Context, conversationID string, msgSeq int64, message string, opts ...Option) error {
	return s.answer(ctx, conversationID, msgSeq, message, apply(opts), nil)
}

// AnswerTask 回答对关联任务已有结果的疑问：已有结果（finding 摘要）与公开记录一起作为依据。
func (s *Service) AnswerTask(ctx context.Context, conversationID, taskID string, msgSeq int64, question string, opts ...Option) error {
	findings, err := s.deps.FindingsSummary(ctx, conversationID, taskID)
	if err != nil {
		return fmt.Errorf("读已有结果: %w", err)
	}
	return s.answer(ctx, conversationID, msgSeq, question, apply(opts), []string{"已有结果：\n" + findings})
}

func apply(opts []Option) options {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// answer 的一次调用：上文 → 公开记录 → 其余依据（已有结果）→ 当前这条消息，依次拼进最后一条
// user 消息。公开记录与已有结果都排在问题之前，是资料；问题在最后。
func (s *Service) answer(ctx context.Context, conversationID string, msgSeq int64, message string, o options, facts []string) error {
	history, err := s.deps.History(ctx, conversationID, msgSeq)
	if err != nil {
		return fmt.Errorf("读会话上文: %w", err)
	}
	record, err := s.deps.Record(ctx, conversationID, msgSeq)
	if err != nil {
		return fmt.Errorf("读公开记录: %w", err)
	}
	parts := make([]string, 0, len(facts)+2)
	if block := recordBlock(fitRecord(record, recordTokens)); block != "" {
		parts = append(parts, block)
	}
	parts = append(parts, facts...)
	parts = append(parts, textx.TruncateRunes(message, maxUserMessageRunes, "…（截断）"))
	msgs := make([]llm.Message, 0, len(history)+2)
	msgs = append(msgs, llm.Message{Role: llm.RoleSystem, Content: s.prompt()})
	msgs = append(msgs, history...)
	msgs = append(msgs, llm.Message{Role: llm.RoleUser, Content: strings.Join(parts, "\n\n")})

	// 流式生成：思考增量与正文增量分道广播（前端思考折叠区 + 打字机），
	// 全文以落库的 assistant 消息为准。
	res, err := s.deps.GenerateStream(ctx, conversationID, msgs, nil,
		func(chunk string) { _ = s.deps.PublishDelta(ctx, conversationID, "text", chunk) },
		func(chunk string) { _ = s.deps.PublishDelta(ctx, conversationID, "thinking", chunk) },
	)
	if err != nil {
		return fmt.Errorf("生成回答: %w", err)
	}
	thinking := ""
	if res.Thinking != nil {
		thinking = res.Thinking.Text
	}
	replyTo := int64(0)
	if o.reply {
		replyTo = msgSeq
	}
	payload, err := s.deps.AppendAssistant(ctx, conversationID, res.Content, thinking, replyTo, AnsweredBy{Code: res.Provider, ID: res.Model})
	if err != nil {
		return fmt.Errorf("落 assistant 消息: %w", err)
	}
	// publish best-effort：已落 PG，重连补历史可见，失败不返回错误
	// （推送失败在 dispatch.Service.Publish 单点留痕）。
	_ = s.deps.Publish(ctx, conversationID, payload)
	return nil
}

// recordBlock 把公开记录渲染成一条资料块：每条以 〔#序号 成员〕 开头，回答据此标注出处。
// 引用要能点回原消息，所以让助手照抄记录里的编号；没引用的不标注，免得出处泛滥。
func recordBlock(r Record) string {
	if len(r.Entries) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<records>\n")
	b.WriteString("以下是本群最近的公开记录，每条以 〔#序号 成员〕 开头。回答里引用其中某条时，在相应的句子末尾标注同一个 〔#序号〕；没有引用就不要标注。\n")
	for _, e := range r.Entries {
		fmt.Fprintf(&b, "〔#%d %s〕%s\n", e.Seq, e.Author, e.Text)
	}
	if r.More {
		b.WriteString("（更早的记录没有列出）\n")
	}
	b.WriteString("</records>")
	return b.String()
}

// fitRecord 把公开记录收进预算：从最新的一条往回装，装不下的丢；最新的一条自己就超预算时
// 只留它的开头——宁可少一条，也不让一条长报告挤掉其余记录。
func fitRecord(r Record, budget int) Record {
	used := 0
	kept := make([]Entry, 0, len(r.Entries))
	for i := len(r.Entries) - 1; i >= 0; i-- {
		e := r.Entries[i]
		cost := llm.EstimateTokens(e.Text)
		if used+cost > budget {
			if len(kept) > 0 {
				continue
			}
			e.Text = truncateToTokens(e.Text, budget)
			cost = llm.EstimateTokens(e.Text)
		}
		used += cost
		kept = append(kept, e)
	}
	for i, j := 0, len(kept)-1; i < j; i, j = i+1, j-1 {
		kept[i], kept[j] = kept[j], kept[i]
	}
	out := Record{Entries: kept, More: r.More}
	if len(kept) < len(r.Entries) {
		out.More = true
	}
	return out
}

// truncateToTokens 把正文截到估算 token 数不超过 budget：每次去掉约八分之一再估，结果一定在
// 预算之内，末尾写明截断。
func truncateToTokens(text string, budget int) string {
	runes := []rune(text)
	n := len(runes)
	for n > 0 && llm.EstimateTokens(string(runes[:n])) > budget {
		n = n*7/8 - 1
	}
	if n <= 0 {
		return ""
	}
	if n == len(runes) {
		return text
	}
	return string(runes[:n]) + "…（截断）"
}
