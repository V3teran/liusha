//go:build integration

// 审批读侧对着真库：Get 补齐详情（任务目标、进行中、下发来源、会话、动作指令或假设陈述），
// 不存在返回 ErrNotFound；List 的「要人批准」筛选跟任务状态走。
package approval

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/registry"
)

func TestStore_GetFillsTheDetail(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.NewPgPool(t)
	t.Cleanup(pool.Close)
	store := NewStore(pool)

	approvalID, taskID := "11111111-1111-4111-8111-111111111111", uuid.NewString()
	// 批次、任务（进行中）、动作节点、对话。
	asg := dbtest.SeedAssignment(t, pool)
	dbtest.SeedTask(t, pool, taskID)
	_, err := pool.Exec(ctx, `UPDATE task SET assignment_id=$1 WHERE id=$2`, asg, taskID)
	require.NoError(t, err)
	nodeID := uuid.NewString()
	_, err = pool.Exec(ctx, `INSERT INTO exploration_node (id, task_id, kind, content, state, version)
		VALUES ($1,$2,'action',$3,'open',1)`, nodeID, taskID,
		json.RawMessage(`{"instruction":"删掉 /etc/shadow"}`))
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO conversation (id, title, task_id) VALUES ($1,'冒烟',$2)`,
		uuid.NewString(), taskID)
	require.NoError(t, err)

	call, _ := json.Marshal(Call{Tool: "command_run"})
	ops, _ := json.Marshal([]registry.Operation{{Tool: "command_run", Fields: map[string]string{"path": "/etc/shadow"}}})
	_, err = pool.Exec(ctx, `
		INSERT INTO approval (id, task_id, node_id, operations, requested_by, rule_code, rule_name, reason, call, status, created_at)
		VALUES ($1,$2,$3,$4,'executor','H1','高危操作','删除系统文件',$5,'pending', now())`,
		approvalID, taskID, nodeID, ops, call)
	require.NoError(t, err)

	item, err := store.Get(ctx, approvalID)
	require.NoError(t, err)
	assert.Equal(t, approvalID, item.ID)
	assert.Equal(t, taskID, item.TaskID)
	assert.Equal(t, "executor", string(item.RequestedBy))
	assert.Equal(t, "H1", item.RuleCode)
	assert.True(t, item.TaskActive, "任务进行中")
	assert.Equal(t, "direct", item.TaskSource)
	assert.NotEmpty(t, item.ConversationID, "对话经 task 关联补齐")
	assert.Equal(t, "删掉 /etc/shadow", item.Instruction, "执行者的审批带动作指令")
	assert.Equal(t, "pending", string(item.Status))

	// 不存在：ErrNotFound。
	_, err = store.Get(ctx, uuid.NewString())
	assert.ErrorIs(t, err, ErrNotFound)

	// 收件箱筛选：要人批准的含它；任务结束后不再要人批准，续接后回到收件箱。
	items, total, err := store.List(ctx, Filter{Pending: true})
	require.NoError(t, err)
	assert.Equal(t, 1, total)
	require.Len(t, items, 1)
	_, err = pool.Exec(ctx, `UPDATE task SET status='completed', ending='converged' WHERE id=$1`, taskID)
	require.NoError(t, err)
	items, total, err = store.List(ctx, Filter{Pending: true})
	require.NoError(t, err)
	assert.Zero(t, total, "任务结束后审批不再要人批准")
	_, err = pool.Exec(ctx, `UPDATE task SET status='active', ending='' WHERE id=$1`, taskID)
	require.NoError(t, err)
	items, total, err = store.List(ctx, Filter{Pending: true})
	require.NoError(t, err)
	assert.Equal(t, 1, total, "续接（状态回到 active）后回到收件箱")
	_ = items
}
