package discussion

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/V3teran/liusha/internal/constants"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/framework/workgroup"
	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/logx"
	"github.com/V3teran/liusha/internal/reasoning"
	"github.com/V3teran/liusha/internal/registry"
)

// workKey 是一件事的标识：执行者按动作，其余角色按轮（一轮规划、一次验证、一次巡查各是一件事）。
// 都不在时是循环之外的零星调用，算同一件。
func workKey(ctx context.Context) string {
	if id := registry.ActionIDFromContext(ctx); id != "" {
		return "action:" + id
	}
	if id := reasoning.RoundID(ctx); id != "" {
		return "round:" + id
	}
	return "loose"
}

// displayName 是成员在群里的大名：代码对应的显示名，没有登记时退代码本身。
func displayName(names workgroup.Names, code string) string {
	if name := names[code]; name != "" {
		return name
	}
	return code
}

// mentionable 是 member 在群里能点到的成员：全体与别的工作成员（不能点自己，助手不收成员的点名）。
func (g Group) mentionable(member string) []string {
	out := []string{workgroup.MentionAll}
	for _, code := range g.Working {
		if code != member {
			out = append(out, code)
		}
	}
	return out
}

// SayTool 是群内发言（group_say）：把一段话作为成员的公开发言发到工作群，群主与全体成员都看得到。
type SayTool struct {
	registry.BaseTool
	group  Group
	member string // 发言的一方（成员代码），由装配层给定
	store  Store
	pub    Broadcaster
	budget *Budget
	logger zerolog.Logger
}

// NewSayTool 构造 member 在 group 里的发言工具。b 与同一轮运行里的群内工具共用：一件事里说了
// 多少按它数。
func NewSayTool(group Group, member string, store Store, pub Broadcaster, b *Budget, logger zerolog.Logger) *SayTool {
	t := &SayTool{group: group, member: member, store: store, pub: pub, budget: b, logger: logger}
	t.SetTimeout(constants.ToolTimeoutMedium)
	return t
}

func (t *SayTool) Name() string      { return "group_say" }
func (t *SayTool) ShortDesc() string { return "在工作群里公开发言" }

// Quiet：发言本身就是一条时间线消息，时间线上不再另记它的调用与结果。
func (t *SayTool) Quiet() bool { return true }

func (t *SayTool) Desc() string {
	return "在工作群里公开发一条消息，群主和全体成员都看得到：说明一件他们现在就该知道的事、对别的成员的做法提出不同意见、提醒需要人留意的情况。" +
		"结论里已经写了的不要再发一遍，也不要发「收到」这类没有内容的话。mentions 点到的成员会看到这条消息（只送达，不触发他们行动）。"
}

func (t *SayTool) Schema() json.RawMessage {
	raw, _ := json.Marshal(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"content": map[string]any{
				"type":        "string",
				"description": fmt.Sprintf("要公开发布的话：说清事情本身、你的判断与依据，不依赖别处的报告也能读懂。至多 %d 字。", maxSpeechRunes),
			},
			"mentions": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string", "enum": t.group.mentionable(t.member)},
				"description": "点到的成员（成员代码），只表示这句话写给谁看。",
			},
		},
		"required": []string{"content"},
	})
	return raw
}

func (t *SayTool) Execute(ctx context.Context, args json.RawMessage) (registry.ToolResult, error) {
	var a struct {
		Content  string   `json:"content"`
		Mentions []string `json:"mentions"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return registry.ToolResult{Error: "group_say: 解析参数失败: " + err.Error()}, nil
	}
	content := strings.TrimSpace(a.Content)
	if content == "" {
		return registry.ToolResult{Error: "group_say: content 必填"}, nil
	}
	if utf8.RuneCountInString(content) > maxSpeechRunes {
		return registry.ToolResult{Error: fmt.Sprintf("group_say: 发言至多 %d 字，长的内容写进报告", maxSpeechRunes)}, nil
	}
	allowed := t.group.mentionable(t.member)
	var mentions []string
	for _, code := range a.Mentions {
		if !slices.Contains(allowed, code) {
			return registry.ToolResult{Error: fmt.Sprintf("group_say: 不能提及 %s（只能点别的工作成员或 all）", code)}, nil
		}
		if !slices.Contains(mentions, code) {
			mentions = append(mentions, code)
		}
	}
	if !t.budget.take(workKey(ctx), t.member, maxSpeechPerWork) {
		return registry.ToolResult{Error: fmt.Sprintf("group_say: 这件事里你在群里的发言已达上限（%d 条），其余要说的写进报告", maxSpeechPerWork)}, nil
	}
	msg, err := t.store.PostSpeech(ctx, t.group.ConversationID, conversation.Speech{
		AgentName: t.member, Content: content, Mentions: mentions,
	})
	if err != nil {
		return registry.ToolResult{Error: "group_say: 没能发到群里: " + err.Error()}, nil
	}
	// 推送是尽力而为：消息已经落库，推送失败只是订阅者要刷新才看得到。不把它报给模型——
	// 报了它会以为没发出去，再发一遍。
	if t.pub != nil {
		if err := t.pub.PublishMessage(ctx, t.group.ConversationID, msg); err != nil {
			logx.WarnUnlessCanceled(t.logger, err).Str("conversation_id", t.group.ConversationID).Msg("成员发言实时推送失败（已落库，刷新可见）")
		}
	}
	return registry.ToolResult{Output: fmt.Sprintf("已在群里发出（消息 #%d）。", msg.Seq)}, nil
}
