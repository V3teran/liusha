package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/hibiken/asynq"
)

// 回应（工作成员被群里点名后公开回应一条消息，见 internal/discussion）是持久化的队列任务：要调
// 模型、可能读几轮图面，耗时几十秒到几分钟。放在队列里，停机中断或调用失败都会重试；它跑在
// 自己的队列与并发上（见 RespondConcurrency），不被动辄几十分钟的任务运行挤占——群主点名的
// 时候，任务运行常常正把 runner 的处理位占满。
const (
	// QueueRespond 是回应的队列。
	QueueRespond = "respond"
	// TaskTypeRespond 是回应的任务类型。
	TaskTypeRespond = "workgroup.respond"
	// respondMaxRetry 是回应失败（含停机中断）后的重试次数。回应是只读的一轮，重试没有副作用：
	// 一次回应只落一条结论，重试的那次落在它自己的一轮里。
	respondMaxRetry = 2
	// respondTimeout 是单次回应在队列层的时限：只读的几步推理，超过它就是卡住了。
	respondTimeout = 5 * time.Minute
)

// RespondRequest 是一次回应：成员 Member 在会话 ConversationID（属于任务 TaskID）里公开回应
// 序号为 ReplyTo 的那条消息。
type RespondRequest struct {
	ConversationID string `json:"conversation_id"`
	TaskID         string `json:"task_id"`
	Member         string `json:"member"`
	ReplyTo        int64  `json:"reply_to"`
}

func respondTaskID(r RespondRequest) string {
	return fmt.Sprintf("respond:%s:%d:%s", r.ConversationID, r.ReplyTo, r.Member)
}

// EnqueueRespond 投递一次回应。按「哪条消息、哪个成员」幂等：同一成员对同一条消息只回应一次，
// 还在队列里或已经处理过都返回成功，不重复入队——群主重发同一条消息是另一条消息（另一个序号），
// 自然会再触发一次。
func (c *Client) EnqueueRespond(ctx context.Context, r RespondRequest) error {
	if r.ConversationID == "" || r.TaskID == "" || r.Member == "" || r.ReplyTo <= 0 {
		return errors.New("worker: 回应要指明会话、任务、成员与回应的消息序号")
	}
	body, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("worker: 序列化回应载荷失败: %w", err)
	}
	_, err = c.c.EnqueueContext(ctx, asynq.NewTask(TaskTypeRespond, body,
		asynq.Queue(QueueRespond),
		asynq.TaskID(respondTaskID(r)),
		asynq.MaxRetry(respondMaxRetry),
		asynq.Timeout(respondTimeout),
	))
	if err != nil && !errors.Is(err, asynq.ErrTaskIDConflict) {
		return fmt.Errorf("worker: 投递回应失败: %w", err)
	}
	return nil
}

// RespondHandler 处理一次回应；返回错误即按重试策略重试。
type RespondHandler func(ctx context.Context, r RespondRequest) error
