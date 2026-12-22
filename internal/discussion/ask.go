package discussion

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/framework/workgroup"
	"github.com/V3teran/liusha/internal/logx"
	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/worker"
)

// AskTool 是群内求答（group_ask）：把问题作为成员的公开发言发到工作群，停在原地等回应，再把
// 回应交还给求答的一方接着做。被点到的成员各自回应（回应轮，见 internal/coordinator），群主
// 直接回复这条消息同样算回应。
type AskTool struct {
	registry.BaseTool
	group   Group
	member  string // 求答的一方（成员代码），由装配层给定
	store   Store
	pub     Broadcaster
	respond RespondQueue
	// wait 是最多等多久：等到群主或点到的成员回应就提前结束，等满为止没有人回应也结束。
	wait time.Duration
	// poll 是隔多久回头读一次回应。
	poll   time.Duration
	budget *Budget
	logger zerolog.Logger
}

// askGrace 是等到时限之后收尾（结束求答、整理回应）留给自己的时间：工具的时限比等待长这一段，
// 到期的是等待，不是这次调用。
const askGrace = 15 * time.Second

// closeTimeout 是结束一条求答的时限：求答的一方被中断时用它自己的 ctx 已经取消，收尾另起一个短的。
const closeTimeout = 5 * time.Second

// NewAskTool 构造 member 在 group 里的求答工具：wait 是最多等多久（须为正），b 与同一轮运行里的
// 群内工具共用。
func NewAskTool(group Group, member string, store Store, pub Broadcaster, respond RespondQueue,
	wait time.Duration, b *Budget, logger zerolog.Logger) *AskTool {
	if wait <= 0 {
		wait = defaultAskWait
	}
	t := &AskTool{group: group, member: member, store: store, pub: pub, respond: respond,
		wait: wait, poll: conversation.ReplyPollInterval, budget: b, logger: logger}
	t.SetTimeout(wait + askGrace)
	return t
}

// defaultAskWait 是没有给出等待时长时的缺省：三分钟够一轮回应（读几步图面、写一段结论），也
// 够群主看到消息后回一句。
const defaultAskWait = 3 * time.Minute

func (t *AskTool) Name() string      { return "group_ask" }
func (t *AskTool) ShortDesc() string { return "在群里求答并等待回应" }

// Quiet：求答本身就是一条时间线消息，时间线上不再另记它的调用与结果。
func (t *AskTool) Quiet() bool { return true }

func (t *AskTool) Desc() string {
	return "在工作群里提出一个问题并停下来等回应：members 点到的成员会各自回应，群主也可以直接回复。" +
		fmt.Sprintf("等到回应后，回应作为结果交回，你再接着做；最多等 %s，没有人回应就按你自己的判断继续。", formatWait(t.wait)) +
		"只在不同选择会走出不同结果、图面与调用记录里又找不到答案时使用；问题要写清背景、可选的做法和你倾向的做法。"
}

func (t *AskTool) Schema() json.RawMessage {
	raw, _ := json.Marshal(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"content": map[string]any{
				"type":        "string",
				"description": fmt.Sprintf("问题：写清背景、卡在哪里、可选的做法与你倾向的做法。至多 %d 字。", maxSpeechRunes),
			},
			"members": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string", "enum": t.group.mentionable(t.member)},
				"description": "点到谁来回应（成员代码）；留空表示向群里求答、等群主回应。",
			},
		},
		"required": []string{"content"},
	})
	return raw
}

func formatWait(d time.Duration) string {
	if s := int(d.Seconds()); s >= 60 && s%60 == 0 {
		return fmt.Sprintf("%d 分钟", s/60)
	}
	return fmt.Sprintf("%d 秒", int(d.Seconds()))
}

func (t *AskTool) Execute(ctx context.Context, args json.RawMessage) (registry.ToolResult, error) {
	var a struct {
		Content string   `json:"content"`
		Members []string `json:"members"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return registry.ToolResult{Error: "group_ask: 解析参数失败: " + err.Error()}, nil
	}
	content := strings.TrimSpace(a.Content)
	if content == "" {
		return registry.ToolResult{Error: "group_ask: content 必填"}, nil
	}
	if utf8.RuneCountInString(content) > maxSpeechRunes {
		return registry.ToolResult{Error: fmt.Sprintf("group_ask: 问题至多 %d 字", maxSpeechRunes)}, nil
	}
	var asked []string
	for _, code := range a.Members {
		if code == workgroup.MentionAll || !slices.Contains(t.group.Working, code) || code == t.member {
			return registry.ToolResult{Error: fmt.Sprintf("group_ask: 不能请 %s 回应（只能点别的工作成员；向群里求答就不填）", code)}, nil
		}
		if !slices.Contains(asked, code) {
			asked = append(asked, code)
		}
	}
	if !t.budget.take(workKey(ctx), t.member, maxAsksPerAction) {
		return registry.ToolResult{Error: fmt.Sprintf("group_ask: 这个动作里的求答已达上限（%d 次），按你自己的判断继续", maxAsksPerAction)}, nil
	}

	ask, err := t.store.PostSpeech(ctx, t.group.ConversationID, conversation.Speech{
		AgentName: t.member, Content: content, Mentions: asked, Ask: true,
	})
	if err != nil {
		return registry.ToolResult{Error: "group_ask: 没能把问题发到群里: " + err.Error()}, nil
	}
	if t.pub != nil {
		if err := t.pub.PublishMessage(ctx, t.group.ConversationID, ask); err != nil {
			logx.WarnUnlessCanceled(t.logger, err).Str("conversation_id", t.group.ConversationID).Msg("求答实时推送失败（已落库，刷新可见）")
		}
	}
	// 点到的成员各自回应；谁的回应没排上，这次求答就不等了——排不上多半是队列不可用，干等到时限
	// 只会让动作白停。
	for _, code := range asked {
		if err := t.respond.EnqueueRespond(ctx, worker.RespondRequest{
			ConversationID: t.group.ConversationID, TaskID: t.group.TaskID, Member: code, ReplyTo: ask.Seq,
		}); err != nil {
			t.close(ctx, ask.Seq, conversation.AskAbandoned)
			return registry.ToolResult{Error: "group_ask: 没能请到 " + displayName(t.group.Names, code) + " 回应: " + err.Error()}, nil
		}
	}

	timer := time.NewTimer(t.wait)
	defer timer.Stop()
	ticker := time.NewTicker(t.poll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			// 求答的一方被中断（任务暂停、停止、运行中断、动作被收回）：问题留在群里，状态写明
			// 没等到；迟到的回复不被当成对它的回应。
			t.close(ctx, ask.Seq, conversation.AskAbandoned)
			return registry.ToolResult{}, ctx.Err()
		case <-timer.C:
			replies := t.replies(ctx, ask.Seq)
			outcome := conversation.AskUnanswered
			if len(replies) > 0 {
				outcome = conversation.AskAnswered
			}
			t.close(ctx, ask.Seq, outcome)
			return registry.ToolResult{Output: askResult(replies, asked, t.group.Names, t.wait, true)}, nil
		case <-ticker.C:
			replies := t.replies(ctx, ask.Seq)
			if askedAnswered(replies, asked) {
				t.close(ctx, ask.Seq, conversation.AskAnswered)
				return registry.ToolResult{Output: askResult(replies, asked, t.group.Names, t.wait, false)}, nil
			}
		}
	}
}

// replies 读到目前为止群里的回应。读失败按还没有回应处理，等下一轮再读：等满仍读不到，就按没人
// 回应收场。读用自己的短 ctx：循环里传进来的 ctx 是求答一方的，它被取消时这一轮就该结束了。
func (t *AskTool) replies(ctx context.Context, seq int64) []conversation.Message {
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), replyReadTimeout)
	defer cancel()
	replies, err := t.store.Replies(readCtx, t.group.ConversationID, seq)
	if err != nil {
		logx.WarnUnlessCanceled(t.logger, err).Str("conversation_id", t.group.ConversationID).Int64("seq", seq).Msg("读取群里的回应失败（下一轮再读）")
		return nil
	}
	return replies
}

// replyReadTimeout 是回头读一次回应的时限。
const replyReadTimeout = 5 * time.Second

// askedAnswered 报告求答是否已有结果：群主回了就是结果；点到的成员都回了也是。没有点到成员的
// 求答只认群主的回应。
func askedAnswered(replies []conversation.Message, asked []string) bool {
	var pending = slices.Clone(asked)
	for _, m := range replies {
		if m.Role == conversation.RoleUser {
			return true
		}
		pending = slices.DeleteFunc(pending, func(code string) bool { return code == agentNameOf(m) })
	}
	return len(asked) > 0 && len(pending) == 0
}

// askResult 把群里的回应写成交给求答一方的结果。
func askResult(replies []conversation.Message, asked []string, names workgroup.Names, waited time.Duration, timedOut bool) string {
	if len(replies) == 0 {
		return fmt.Sprintf("等了 %s，群里没有人回应。按你自己的判断继续，并在报告里写明这个问题没有拿到回应。", formatWait(waited))
	}
	var b strings.Builder
	b.WriteString("群里的回应（按先后）：\n")
	var missing []string
	for _, code := range asked {
		if !slices.ContainsFunc(replies, func(m conversation.Message) bool { return agentNameOf(m) == code }) {
			missing = append(missing, code)
		}
	}
	for _, m := range replies {
		fmt.Fprintf(&b, "〔%s〕%s\n", authorOf(m, names), replyBody(m))
	}
	for _, code := range missing {
		fmt.Fprintf(&b, "〔%s〕没有回应。\n", displayName(names, code))
	}
	if timedOut {
		b.WriteString("（已到等待时限。）\n")
	}
	b.WriteString("这些是公开讨论里的意见，不是正式的工作安排：接下来怎么做由你结合图面判断。")
	return b.String()
}

// close 结束这条求答并把更新后的消息推给时间线（「等待回应」的状态随之变化）。已经结束的不动。
// 用自己的短 ctx：调用到这里时求答一方的 ctx 多半已经取消。
func (t *AskTool) close(ctx context.Context, seq int64, outcome string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
	defer cancel()
	msg, closed, err := t.store.CloseAsk(ctx, t.group.ConversationID, seq, outcome)
	if err != nil {
		logx.ErrorUnlessCanceled(t.logger, err).Str("conversation_id", t.group.ConversationID).Int64("seq", seq).Msg("结束求答失败")
		return
	}
	if closed && t.pub != nil {
		if err := t.pub.PublishMessage(ctx, t.group.ConversationID, msg); err != nil {
			logx.WarnUnlessCanceled(t.logger, err).Str("conversation_id", t.group.ConversationID).Msg("求答状态推送失败（已落库，刷新可见）")
		}
	}
}
