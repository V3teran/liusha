package explorationgraph

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 节点编号要是合法的 UUID（完整编号先按 UUID 认）；前缀查找按本任务的节点比对。
const (
	paRoot    = "aaaaaaaa-0000-4000-8000-000000000001"
	paAction  = "bbbbbbbb-0000-4000-8000-000000000002"
	paFact    = "cccccccc-0000-4000-8000-000000000003"
	paHyp     = "cccccccc-1111-4000-8000-000000000004" // 与 paFact 共享前 8 位
	paResult  = "dddddddd-0000-4000-8000-000000000005"
	paForeign = "eeeeeeee-0000-4000-8000-000000000006"
)

// 产出一个节点的动作沿推导关系往上找：动作是它自己，观察是执行它的动作，结果往上经过假设到产出
// 假设的动作；目标不是动作产出的；不存在的、别的任务的节点读不到。
func TestProducingAction(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	seedNode(t, store, rootObjective(paRoot))
	seedNode(t, store, plannedAction(paAction, StateCompleted))
	fact := observation(paFact, "access", "探到一个入口")
	require.NoError(t, store.CreateNodeWithEdges(ctx, fact, generatedBy(paAction, fact)))
	hyp := observation(paHyp, "hypothesis", "这里可以绕过校验")
	require.NoError(t, store.CreateNodeWithEdges(ctx, hyp, generatedBy(paAction, hyp)))
	res := resultNode(paResult)
	res.TaskID = revTask
	require.NoError(t, store.CreateNodeWithEdges(ctx, res, []Edge{{TaskID: revTask, SrcID: paHyp, Rel: RelGenerates, DstID: paResult}}))
	other := plannedAction(paForeign, StateCompleted)
	other.TaskID = "task-other"
	seedNode(t, store, other)

	for _, id := range []string{paAction, paFact, paHyp, paResult} {
		got, err := store.ProducingAction(ctx, revTask, id)
		require.NoError(t, err, id)
		require.NotNil(t, got, "%s 应追到动作", id)
		assert.Equal(t, paAction, got.ID, id)
	}

	got, err := store.ProducingAction(ctx, revTask, paRoot)
	require.NoError(t, err)
	assert.Nil(t, got, "目标不是动作产出的")

	for _, id := range []string{"ffffffff-0000-4000-8000-000000000009", paForeign, "not-a-node"} {
		_, err := store.ProducingAction(ctx, revTask, id)
		assert.ErrorIs(t, err, ErrNodeNotInTask, id)
	}
}

// 引用节点时常只写编号的开头：本任务里唯一的前缀（至少 8 位、不分大小写）照样认；对应不止一个节点
// 的要写全；太短的、别的任务的前缀不认。
func TestProducingAction_ByPrefix(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	seedNode(t, store, plannedAction(paAction, StateCompleted))
	fact := observation(paFact, "access", "探到一个入口")
	require.NoError(t, store.CreateNodeWithEdges(ctx, fact, generatedBy(paAction, fact)))
	hyp := observation(paHyp, "hypothesis", "这里可以绕过校验")
	require.NoError(t, store.CreateNodeWithEdges(ctx, hyp, generatedBy(paAction, hyp)))
	other := plannedAction(paForeign, StateCompleted)
	other.TaskID = "task-other"
	seedNode(t, store, other)

	for _, ref := range []string{"bbbbbbbb", "BBBBBBBB", " bbbbbbbb-0000 ", "cccccccc-0000"} {
		got, err := store.ProducingAction(ctx, revTask, ref)
		require.NoError(t, err, ref)
		require.NotNil(t, got, ref)
		assert.Equal(t, paAction, got.ID, ref)
	}
	_, err := store.ProducingAction(ctx, revTask, "cccccccc")
	assert.ErrorIs(t, err, ErrNodeRefAmbiguous, "前 8 位对应事实与假设两个节点")
	for _, ref := range []string{"bbbbbbb", "eeeeeeee"} {
		_, err := store.ProducingAction(ctx, revTask, ref)
		assert.ErrorIs(t, err, ErrNodeNotInTask, ref)
	}
}

// NodeByRef 是模型给出节点编号的读取共用的解析。实测 graph_read 的 260 次调用里 14 次只写了编号的前
// 8 位（另有把 L1、H33 这类不是节点编号的代号当编号填的），拿它直接查库全部失败：数据库报「不是
// 合法的编号」，每次还记一条错误日志。现在完整编号、本任务里唯一的前缀都认；编号不是 UUID 形式又
// 不足 8 位的只认完全相同的；解析不了的不碰数据库。
func TestNodeByRef(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	seedNode(t, store, plannedAction(paAction, StateCompleted))
	seedNode(t, store, observation(paFact, "access", "探到一个入口"))
	seedNode(t, store, observation(paHyp, "hypothesis", "这里可以绕过校验"))
	seedNode(t, store, observation("lead-1", "access", "编号不是 UUID 形式的节点"))
	other := plannedAction(paForeign, StateCompleted)
	other.TaskID = "task-other"
	seedNode(t, store, other)

	for _, tc := range []struct{ ref, want string }{
		{paAction, paAction}, {"bbbbbbbb", paAction}, {" BBBBBBBB-0000 ", paAction},
		{"lead-1", "lead-1"}, {" LEAD-1 ", "lead-1"},
	} {
		got, err := store.NodeByRef(ctx, revTask, tc.ref)
		require.NoError(t, err, tc.ref)
		assert.Equal(t, tc.want, got.ID, tc.ref)
	}
	_, err := store.NodeByRef(ctx, revTask, paFact[:MinNodeRefLen])
	assert.ErrorIs(t, err, ErrNodeRefAmbiguous, "前 8 位对应事实与假设两个节点")
	for _, ref := range []string{"", "bbbbbbb", "lead", "lead-", paForeign, "ffffffff-0000-4000-8000-000000000009", "L1", "H33"} {
		_, err := store.NodeByRef(ctx, revTask, ref)
		assert.ErrorIs(t, err, ErrNodeNotInTask, ref)
	}
}

// NodeRefMessage 把解析不了的编号写成给模型的说明：怎么改写才解析得了；其余失败如实带上原因。
func TestNodeRefMessage(t *testing.T) {
	assert.Equal(t, "本任务里不止一个节点的编号以 cccccccc 开头，写全编号", NodeRefMessage("cccccccc", ErrNodeRefAmbiguous))
	assert.Equal(t, "本任务里没有节点 L1（填完整编号，或编号开头至少 8 位）", NodeRefMessage("L1", ErrNodeNotInTask))
	assert.Equal(t, "读取节点 x 失败：boom", NodeRefMessage("x", errors.New("boom")))
}
