package conversation

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// AppendTaskStarted 落「任务已开始」节点，一个任务只落一次。「任务已下发」只说明入了队，真正开始
// 执行时才有这一条。以时间线上有没有它为准，不数运行：排队中被回收、重投之后才真正跑起来的那一轮，
// 同样是最早开始的一轮。锁会话行再判断与落库，先后两轮同时开跑也只落一条。
// appended 为假表示时间线上已经有了，msg 零值。
func (s *Store) AppendTaskStarted(ctx context.Context, id string) (msg Message, appended bool, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var locked string
		if err := tx.QueryRow(ctx, `SELECT id::text FROM conversation WHERE id=$1 FOR NO KEY UPDATE`, id).Scan(&locked); err != nil {
			return err
		}
		var exists bool
		err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM message WHERE conversation_id=$1
			AND metadata->>'kind'='task_status' AND metadata->>'status'=$2)`, id, TaskStatusStarted).Scan(&exists)
		if err != nil || exists {
			return err
		}
		m, err := AppendMessageTx(ctx, tx, id, RoleAssistant, KindEvent, TaskStartedSummary, TaskStatusMeta(TaskStatusStarted, nil))
		if err != nil {
			return err
		}
		msg, appended = m, true
		return nil
	})
	if err != nil {
		return Message{}, false, fmt.Errorf("落「任务已开始」节点: %w", err)
	}
	return msg, appended, nil
}
