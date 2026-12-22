package runner

import (
	"context"
	"errors"
	"fmt"

	"github.com/V3teran/liusha/internal/agentrun"
	"github.com/V3teran/liusha/internal/worker"
)

// RunQueue 投递一轮 agent_run（*worker.Client 满足）。
type RunQueue interface {
	Enqueue(ctx context.Context, role worker.TaskRole, p worker.Payload) (string, string, error)
}

// startNextRun 以全新 agent_run 起任务的下一轮（探索图历史保留，认知循环从头规划），返回新
// run 的 ID。运行恢复器的重投与 run 收尾时的当场交接共用它。任务已有存活 run 时返回
// agentrun.ErrLiveRunExists——与继续、续接等生产者的毫秒级竞态由部分唯一索引判定，先建者赢。
// 建了行却没入队时把它标 aborted（从未执行，不计中断次数）：未入队的 pending 行永远不会被
// 消费，却会让运行恢复器把任务当成「有存活 run」而不再重投。
func startNextRun(ctx context.Context, runs *agentrun.Store, queue RunQueue, taskID, conversationID string) (string, error) {
	newID, err := runs.Create(ctx, agentrun.NewParams{TaskID: taskID})
	if err != nil {
		return "", err
	}
	if _, _, err := queue.Enqueue(ctx, worker.RoleAgent, worker.Payload{
		AgentRunID:     newID,
		TaskID:         taskID,
		ConversationID: conversationID,
		TaskRole:       worker.RoleAgent,
	}); err != nil {
		if aerr := runs.SetAborted(context.WithoutCancel(ctx), newID); aerr != nil {
			err = errors.Join(err, fmt.Errorf("撤销未入队的 run %s: %w", newID, aerr))
		}
		return "", fmt.Errorf("投递 run %s: %w", newID, err)
	}
	return newID, nil
}
