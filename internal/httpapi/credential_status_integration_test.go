//go:build integration

package httpapi

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/credential"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/task"
)

func TestSessionTaskStatusDistinguishesMissingFromUnavailable(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.NewPgPool(t)
	tasks := task.NewStore(pool)
	tk, err := tasks.Create(ctx, task.NewParams{AssignmentID: dbtest.SeedAssignment(t, pool), Sandbox: "main", Goal: "状态查询"})
	require.NoError(t, err)
	id := credential.Identity{Username: credential.SessionIdentityName(tk.ID)}
	require.Equal(t, string(task.StatusActive), identityView(ctx, id, tasks).TaskStatus)

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	v := identityView(canceled, id, tasks)
	require.Equal(t, tk.ID, v.TaskID)
	require.Empty(t, v.TaskStatus, "取消读取不能把已存在的任务标成已删除")

	missing := credential.Identity{Username: credential.SessionIdentityName("00000000-0000-0000-0000-000000000000")}
	require.Equal(t, "gone", identityView(ctx, missing, tasks).TaskStatus)
}
