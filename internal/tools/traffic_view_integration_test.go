//go:build integration

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/traffic"
)

// traffic_view 只给本任务的流量：编号是全局自增的，换一个数字就是别的任务的记录——请求头、
// 正文与会话都在里面。两种来源都要拒绝，且不透露那条记录是否存在。
func TestTrafficView_OtherTasksTrafficIsNotFound(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	mine, other := uuid.NewString(), uuid.NewString()
	dbtest.SeedTask(t, pool, mine)
	dbtest.SeedTask(t, pool, other)

	agents := traffic.NewAgentStore(pool)
	proxies := traffic.NewProxyStore(pool)

	agentID := func(task string) int64 {
		id, err := agents.Append(ctx, traffic.AgentTraffic{TaskID: task, Method: "GET", URL: "http://t.test/a", StatusCode: 200})
		require.NoError(t, err)
		return id
	}
	proxyID := func(task string) int64 {
		id, err := proxies.Append(ctx, traffic.ProxyTraffic{Method: "GET", URL: "http://t.test/p", StatusCode: 200, RequestRaw: []byte("GET /p HTTP/1.1")})
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `INSERT INTO traffic_task (traffic_id, task_id) VALUES ($1, $2::uuid)`, id, task)
		require.NoError(t, err)
		return id
	}

	view := newTrafficViewTool(Deps{TaskID: mine, AgentStore: agents, ProxyStore: proxies}, 0)
	call := func(ref string) (string, string) {
		args, _ := json.Marshal(map[string]string{"id": ref})
		res, err := view.Execute(ctx, args)
		require.NoError(t, err)
		return res.Output, res.Error
	}

	for name, ref := range map[string]string{
		"agent 本任务": fmt.Sprintf("agent:%d", agentID(mine)),
		"proxy 本任务": fmt.Sprintf("proxy:%d", proxyID(mine)),
	} {
		out, errText := call(ref)
		assert.Empty(t, errText, name)
		assert.NotEmpty(t, out, name)
	}
	for name, ref := range map[string]string{
		"agent 别的任务": fmt.Sprintf("agent:%d", agentID(other)),
		"proxy 别的任务": fmt.Sprintf("proxy:%d", proxyID(other)),
		"proxy 没有任务认领": func() string {
			id, err := proxies.Append(ctx, traffic.ProxyTraffic{Method: "GET", URL: "http://t.test/u"})
			require.NoError(t, err)
			return fmt.Sprintf("proxy:%d", id)
		}(),
	} {
		out, errText := call(ref)
		assert.Empty(t, out, name)
		assert.Contains(t, errText, "不存在", name)
	}
}
