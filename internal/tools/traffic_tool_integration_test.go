//go:build integration

// traffic_list / traffic_view 两个工具对着真流量库（共享容器里的库）：
// 列表的过滤与跨表引用 id、视图的来源分发与「别的任务的流量与不存在同样回答」。
package tools

import (
	"encoding/json"
	"strconv"
	"testing"

	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/traffic"
)

func TestTrafficTools_ListFilterAndView(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	t.Cleanup(pool.Close)
	dbtest.SeedAssignment(t, pool)

	// agent 流量挂在本任务上；任务行由种子助手建（流量表带 task 外键）。
	taskID := uuid.NewString()
	dbtest.SeedTask(t, pool, taskID)

	agents := traffic.NewAgentStore(pool)
	proxies := traffic.NewProxyStore(pool)

	a1, err := agents.Append(t.Context(), traffic.AgentTraffic{
		TaskID: taskID, Identity: "admin", Tool: "browser", Host: "t.example",
		Method: "GET", URL: "http://t.example/api/x", Path: "/api/x", StatusCode: 200,
	})
	require.NoError(t, err)
	_, err = agents.Append(t.Context(), traffic.AgentTraffic{
		TaskID: taskID, Host: "t.example",
		Method: "POST", URL: "http://t.example/api/y", Path: "/api/y", StatusCode: 404,
	})
	require.NoError(t, err)

	pid, err := proxies.Append(t.Context(), traffic.ProxyTraffic{
		Host: "p.example", Method: "GET", URL: "http://p.example/x", Path: "/x",
		StatusCode: 200, RequestRaw: []byte("GET /x"), ResponseRaw: []byte("ok"), ContentType: "text/plain",
	})
	require.NoError(t, err)
	// 代理流量与本任务建立关联（多对多）。
	n, err := proxies.ClaimUnconsumedByHost(t.Context(), taskID, "p.example", 10)
	require.NoError(t, err)
	assert.EqualValues(t, 1, n)

	deps := Deps{TaskID: taskID, AgentStore: agents, ProxyStore: proxies, Logger: zerolog.Nop()}
	list := newTrafficListTool(deps, 0)
	view := newTrafficViewTool(deps, 0)
	agentRef := "agent:" + strconv.FormatInt(a1, 10)
	proxyRef := "proxy:" + strconv.FormatInt(pid, 10)

	// 列表：两来源各一条（共 3 条），引用 id 自带来源前缀。
	res, err := list.Execute(t.Context(), []byte(`{}`))
	require.NoError(t, err)
	require.Empty(t, res.Error)
	var rows []map[string]any
	require.NoError(t, json.Unmarshal([]byte(res.Output), &rows))
	require.Len(t, rows, 3)
	refs := map[string]bool{}
	for _, r := range rows {
		refs[r["id"].(string)] = true
	}
	assert.Contains(t, refs, agentRef)
	assert.Contains(t, refs, proxyRef)

	// 过滤：只看 agent 来源、只看 200。
	res, err = list.Execute(t.Context(), []byte(`{"source":"agent","status_min":200,"status_max":200}`))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(res.Output), &rows))
	require.Len(t, rows, 1)
	assert.Equal(t, "/api/x", rows[0]["path"])
	assert.Equal(t, "admin", rows[0]["identity"])

	// 视图：按引用 id 读 agent 流量。
	res, err = view.Execute(t.Context(), []byte(`{"id":"`+agentRef+`"}`))
	require.NoError(t, err)
	assert.Empty(t, res.Error)
	assert.Contains(t, res.Output, "/api/x")

	// 视图：代理流量经关联可读。
	res, err = view.Execute(t.Context(), []byte(`{"id":"`+proxyRef+`"}`))
	require.NoError(t, err)
	assert.Contains(t, res.Output, "http://p.example/x")

	// 视图：编造的编号回答不存在，不透露那条记录是否存在。
	res, err = view.Execute(t.Context(), []byte(`{"id":"agent:999999"}`))
	require.NoError(t, err)
	assert.NotEmpty(t, res.Error)
}
