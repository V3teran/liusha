// Package taskwake 是任务唤醒事件的跨进程通道：接口层（api 进程）改了一个任务——指派动作、追加
// 要求、审批落定、请求复核、暂停、继续、停止——就在这个任务的频道上发一条事件；正在跑这个任务的
// 那一轮认知循环（runner 进程，可能是另一个进程、另一台机器）订阅着它，当场做出反应，不必等下一个
// 轮询周期。
//
// 事件只是加速，不是事实源：Redis Pub/Sub 不留消息，订阅者不在线、断线重连期间的事件都会丢。
// 任务行与探索图才是事实源，各处的轮询照旧兜底（至多晚一个周期）。
package taskwake

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// channelPrefix 是任务唤醒频道的名字前缀；完整频道 = 前缀 + 任务 ID。
const channelPrefix = "liusha:task-wake:"

// Channel 返回一个任务的唤醒频道名（发布与订阅共用，保证拼法一致）。
func Channel(taskID string) string { return channelPrefix + taskID }

// 唤醒事件的种类。
const (
	// KindActionAssigned：指派了一个动作给执行者（界面上的指派，或群里点名执行者的消息）。
	KindActionAssigned = "action.assigned"
	// KindApprovalDecided：人决定了一次审批——被拦下的动作或假设回到了待处理。
	KindApprovalDecided = "approval.decided"
	// KindGoalChanged：任务目标被调整，或追加了要求。
	KindGoalChanged = "goal.changed"
	// KindReviewRequested：群主点名监察者复核当前的工作。
	KindReviewRequested = "review.requested"
	// KindControl：暂停、继续、停止这类控制操作。
	KindControl = "task.control"
)

// Event 是一条唤醒事件：发生了哪一类变化，附带这一轮做出反应要用的东西。
type Event struct {
	Kind     string `json:"kind"`
	ActionID string `json:"action_id,omitempty"` // 涉及的动作（指派）
	Reason   string `json:"reason,omitempty"`    // 复核的理由
	// ReplyTo 是复核请求的落点：它是从群里的哪条消息来的（会话与消息序号）。复核没能进行时，监察者
	// 改以回应轮答复这条消息——群主看得到回执，就要等得到下文。不是从群里来的请求没有落点。
	ConversationID string    `json:"conversation_id,omitempty"`
	ReplyTo        int64     `json:"reply_to,omitempty"`
	At             time.Time `json:"at"`
}

// Publisher 在任务的唤醒频道上发事件（api 侧）。
type Publisher struct{ rdb *redis.Client }

// NewPublisher 构造发布器。
func NewPublisher(rdb *redis.Client) *Publisher { return &Publisher{rdb: rdb} }

// publishTimeout 是发一条事件的时限：唤醒是尽力而为，Redis 迟迟不响应不能拖住它所伴随的操作。
const publishTimeout = 2 * time.Second

// Publish 发一条唤醒事件。best-effort：没有人订阅、Redis 不可用都只返回错误，由调用方决定要不要
// 记日志——操作本身已经落库，丢了事件只是慢一个轮询周期。
func (p *Publisher) Publish(ctx context.Context, taskID string, ev Event) error {
	if p == nil || p.rdb == nil || taskID == "" {
		return nil
	}
	if ev.At.IsZero() {
		ev.At = time.Now()
	}
	body, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("taskwake: 序列化事件失败: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, publishTimeout)
	defer cancel()
	if err := p.rdb.Publish(ctx, Channel(taskID), body).Err(); err != nil {
		return fmt.Errorf("taskwake: 发送 %s 失败: %w", ev.Kind, err)
	}
	return nil
}

// Source 订阅任务的唤醒事件（runner 侧；满足 coordinator.TaskWakeSource）。
type Source struct{ rdb *redis.Client }

// NewSource 构造事件来源。
func NewSource(rdb *redis.Client) *Source { return &Source{rdb: rdb} }

// subscribeBuffer 是事件通道的缓冲：事件只用来「现在就看一眼」，排多了没有意义，满即丢。
const subscribeBuffer = 8

// Subscribe 订阅 taskID 的唤醒事件，返回的通道在 ctx 结束时关闭。连接断开后 go-redis 自动重连并
// 重新订阅，期间丢掉的事件由轮询兜底。
func (s *Source) Subscribe(ctx context.Context, taskID string) (<-chan Event, error) {
	ps := s.rdb.Subscribe(ctx, Channel(taskID))
	if _, err := ps.Receive(ctx); err != nil {
		_ = ps.Close()
		return nil, fmt.Errorf("taskwake: 订阅任务 %s 的唤醒事件失败: %w", taskID, err)
	}
	out := make(chan Event, subscribeBuffer)
	// ctx 结束要显式关掉订阅：连接的读端正阻塞在等下一条消息，只取消 ctx 它不会醒，通道也就
	// 迟迟不关。
	go func() {
		defer func() { _ = ps.Close() }()
		<-ctx.Done()
	}()
	go func() {
		defer close(out)
		for msg := range ps.Channel() {
			var ev Event
			if err := json.Unmarshal([]byte(msg.Payload), &ev); err != nil {
				continue
			}
			select {
			case out <- ev:
			default: // 满了就丢：这一轮还没来得及看的，会被之后的事件或轮询覆盖
			}
		}
	}()
	return out, nil
}
