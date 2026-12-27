package worker

import (
	"context"
	"testing"
	"time"

	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 缺 AgentRunID 的载荷没有幂等键，重复投递无法识别：入队前就拒绝，不落到队列。
func TestClient_Enqueue_RejectsEmptyRunID(t *testing.T) {
	c, _ := newTestClient(t)
	_, _, err := c.Enqueue(t.Context(), RoleAgent, Payload{TaskID: "task-1"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "AgentRunID")
}

// 队列不可达时列出 runner 实例要报错，不交回一份空的「没有实例在线」：
// 概览据此区分「没有实例」与「查不了」。
func TestClient_Runners_ErrorsWhenRedisUnreachable(t *testing.T) {
	c, mr := newTestClient(t)
	mr.Close()
	runners, err := c.Runners()
	require.Error(t, err)
	assert.Nil(t, runners)
}

// 重复投递同一回应、Redis 又坏了：幂等的判断做不成，错误如实上抛——不得当成「已投递」。
func TestEnqueueRespond_ErrorSurfacesWhenRedisDown(t *testing.T) {
	c, mr := newTestClient(t)
	r := RespondRequest{ConversationID: "c1", TaskID: "t1", Member: "executor", ReplyTo: 7}
	require.NoError(t, c.EnqueueRespond(t.Context(), r))
	mr.Close()
	require.Error(t, c.EnqueueRespond(t.Context(), r))
}

// 经验沉淀首次投递后 Redis 不可用，重投的失败如实上抛：成功与否以真实结果为准。
func TestEnqueueDistill_ErrorSurfacesWhenRedisDown(t *testing.T) {
	c, mr := newTestClient(t)
	require.NoError(t, c.EnqueueDistill(t.Context(), "task-x", time.Second))
	mr.Close()
	err := c.EnqueueDistill(t.Context(), "task-x", time.Second)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "task-x")
}

// 载荷残缺的任务（run / 沉淀）不是可重试的失败：重试读的是同一份载荷，结果不会变。
func TestMux_CorruptPayloadSkipsRetry(t *testing.T) {
	m := NewMux()
	m.HandleDistill(func(context.Context, string) error { return nil })
	mux := m.AsynqMux()

	for name, tc := range map[string]struct {
		typ  string
		body []byte
	}{
		"run 载荷不是 JSON":     {TaskTypeRun, []byte("{oops")},
		"run 载荷是别的形状":       {TaskTypeRun, []byte(`[1,2,3]`)},
		"沉淀载荷不是 JSON":       {TaskTypeDistill, []byte("nope")},
		"沉淀载荷缺任务编号":         {TaskTypeDistill, []byte(`{"task_id":""}`)},
		"沉淀载荷没有 task_id 字段": {TaskTypeDistill, []byte(`{"x":1}`)},
	} {
		t.Run(name, func(t *testing.T) {
			err := mux.ProcessTask(t.Context(), asynq.NewTask(tc.typ, tc.body))
			require.ErrorIs(t, err, asynq.SkipRetry)
		})
	}
}
