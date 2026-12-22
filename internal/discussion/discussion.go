// Package discussion 是公开讨论在工作成员这一侧的机制：成员在群里发言（group_say）、求答
// （group_ask：停在原地等群里回应，再接着做），以及被点到之后怎样回应（回应轮的输入见
// respond.go；跑一轮的装配在 internal/coordinator）。
//
// 谁被一条消息点到、点到之后怎么处理是两回事：点到谁见 framework/workgroup 的 Addressees；
// 处理由路由决定——群主的消息在接口层（internal/dispatch）按用途与意图分派，成员的发言只是
// 送达，不触发谁去处理（工作成员之间不能互相派活，要人决定的事由群主来定；要对方回应用求答）。
package discussion

import (
	"context"
	"sync"

	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/framework/workgroup"
	"github.com/V3teran/liusha/internal/worker"
)

// Store 是发言与求答用到的会话存储（*conversation.Store 满足）。
type Store interface {
	PostSpeech(ctx context.Context, id string, sp conversation.Speech) (conversation.Message, error)
	CloseAsk(ctx context.Context, id string, seq int64, outcome string) (conversation.Message, bool, error)
	Replies(ctx context.Context, id string, seq int64) ([]conversation.Message, error)
}

// Broadcaster 把一条落库的消息推给会话的实时订阅者（*convstream.Publisher 满足）。
type Broadcaster interface {
	PublishMessage(ctx context.Context, conversationID string, msg any) error
}

// RespondQueue 投递一次回应（*worker.Client 满足）。
type RespondQueue interface {
	EnqueueRespond(ctx context.Context, r worker.RespondRequest) error
}

// Group 是一轮运行所在的工作群：成员在哪个会话里说话、可以点到谁。
type Group struct {
	ConversationID string
	TaskID         string
	// Working 是会被唤起处理消息的工作成员（成员代码）。
	Working []string
	// Names 是成员在正文里的叫法：成员代码 → 显示名，另含 all → 全体的叫法。
	Names workgroup.Names
}

// 一个成员在一件事（一个动作、一轮规划、一次验证）里能在群里说多少：发言与求答都是公开消息，
// 说多了是噪音；报告里写得下的不必在群里再说。
const (
	// maxSpeechPerWork 是一件事里最多发几条言。
	maxSpeechPerWork = 5
	// maxAsksPerAction 是执行者在一个动作里最多求答几次。
	maxAsksPerAction = 3
	// maxSpeechRunes 是一条发言的长度上限（字符）：群消息说清一件事，长的写进报告。
	maxSpeechRunes = 2000
)

// Budget 数每个成员在一件事里已经发了几条言、求了几次答。进程内的软上限：一件事只在一个
// 进程里做（一轮认知循环只在一个 runner 上跑），不必落库。一轮运行里的群内工具共用一份。
type Budget struct {
	mu   sync.Mutex
	used map[string]int
}

// NewBudget 建一份空的账。
func NewBudget() *Budget { return &Budget{used: map[string]int{}} }

// take 为 member 在这件事（key）里用掉一次；超过 limit 返回 false、不计数。
func (b *Budget) take(key, member string, limit int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	k := member + "\x00" + key
	if b.used[k] >= limit {
		return false
	}
	b.used[k]++
	return true
}
