//go:build integration

package traffic

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// renameTable 在本测试自己的数据库里改表名，制造「写不进/读不到」的瞬时故障；测试库随用例
// 销毁，不必改回。
func renameTable(t *testing.T, pool *pgxpool.Pool, from, to string) {
	t.Helper()
	_, err := pool.Exec(t.Context(), `ALTER TABLE `+from+` RENAME TO `+to)
	require.NoError(t, err)
}

// appendProxy 是各用例的最小种子：一条可回读的代理捕获流量。
func appendProxy(t *testing.T, s *ProxyStore, host, path string) int64 {
	t.Helper()
	id, err := s.Append(t.Context(), ProxyTraffic{
		Host: host, Method: "GET", URL: "http://" + host + path, Path: path, StatusCode: 200,
	})
	require.NoError(t, err)
	return id
}

// host / path 缺省时从 URL 抽取：代理捕获链路上游保证有，存储层按注释的约定兜底。
func TestProxyStore_Append_DerivesHostAndPathFromURL(t *testing.T) {
	ctx := t.Context()
	pool, _ := newProxyTask(t)
	s := NewProxyStore(pool)

	id, err := s.Append(ctx, ProxyTraffic{Method: "GET", URL: "https://derived.example.com:8443/a/b?x=1", StatusCode: 200})
	require.NoError(t, err)
	got, err := s.GetByID(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, "derived.example.com", got.Host, "host 缺省时从 URL 抽取（不含端口）")
	assert.Equal(t, "/a/b", got.Path, "path 缺省时从 URL 抽取（不含查询）")
}

// 表暂不可写时 Append 的失败要上抛：调用方（ingestor）把它当瞬时故障，消息留在队列重投——
// 装成功会丢流量，装失败要留痕。
func TestProxyStore_Append_PropagatesWriteFailure(t *testing.T) {
	pool, _ := newProxyTask(t)
	s := NewProxyStore(pool)
	renameTable(t, pool, "proxy_traffic", "proxy_traffic_hold")

	_, err := s.Append(t.Context(), ProxyTraffic{Host: "h.example", Method: "GET", URL: "http://h.example/"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "append proxy_traffic")
}

// 读不存在的流量行返回包着 pgx.ErrNoRows 的错误：前端详情与工具按「没有这条」处理。
func TestProxyStore_GetByID_MissingRow(t *testing.T) {
	pool, _ := newProxyTask(t)
	s := NewProxyStore(pool)

	_, err := s.GetByID(t.Context(), 999999)
	require.Error(t, err)
	assert.ErrorIs(t, err, pgx.ErrNoRows)
}

// 消费清单查不出来（task 表被挪走）：GetByID 整体失败上抛——详情缺消费任务列表不能装成没有。
func TestProxyStore_GetByID_PropagatesConsumerQueryFailure(t *testing.T) {
	ctx := t.Context()
	pool, taskID := newProxyTask(t)
	s := NewProxyStore(pool)
	id := appendProxy(t, s, "consumers.example.com", "/")
	_, err := s.ClaimUnconsumedByHost(ctx, taskID, "consumers.example.com", 10)
	require.NoError(t, err)

	renameTable(t, pool, "task", "task_hold")
	_, err = s.GetByID(ctx, id)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "consumers", "消费清单的失败要能看出是它")
}

// 领取流量写不进（proxy_traffic 表被挪走）要上抛：ingestor 据此撤销刚建的任务，不能装作领到 0 条。
func TestProxyStore_Claim_PropagatesFailure(t *testing.T) {
	pool, taskID := newProxyTask(t)
	s := NewProxyStore(pool)
	renameTable(t, pool, "proxy_traffic", "proxy_traffic_hold")

	_, err := s.ClaimUnconsumedByHost(t.Context(), taskID, "h.example", 10)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "claim proxy_traffic")
}

// 剩余未消费计数查不到要上抛：spawnProxyTask 的积压重开依赖它，拿不到数不能当 0 处理
// （会把积压的尾批悄悄丢掉）。
func TestProxyStore_CountUnconsumed_PropagatesFailure(t *testing.T) {
	pool, _ := newProxyTask(t)
	s := NewProxyStore(pool)
	renameTable(t, pool, "proxy_traffic", "proxy_traffic_hold")

	_, err := s.CountUnconsumedByHost(t.Context(), "h.example", 10)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "count unconsumed proxy_traffic")
}

// task 内检索查不到（proxy_traffic 表被挪走）要上抛：工具把错误交给模型，不装成空清单。
func TestProxyStore_ListByTaskFiltered_PropagatesFailure(t *testing.T) {
	pool, _ := newProxyTask(t)
	s := NewProxyStore(pool)
	renameTable(t, pool, "proxy_traffic", "proxy_traffic_hold")

	_, err := s.ListByTaskFiltered(t.Context(), "00000000-0000-0000-0000-000000000001", ProxyListFilter{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "list proxy_traffic filtered")
}

// 领取的 limit 非正时兜底 20：LIMIT 0 会一条都领不到，攒批建任务依赖这个缺省。
func TestProxyStore_Claim_DefaultsLimitWhenNonPositive(t *testing.T) {
	ctx := t.Context()
	pool, taskID := newProxyTask(t)
	s := NewProxyStore(pool)
	for range 2 {
		appendProxy(t, s, "defaultlimit.example.com", "/")
	}

	claimed, err := s.ClaimUnconsumedByHost(ctx, taskID, "defaultlimit.example.com", 0)
	require.NoError(t, err)
	assert.EqualValues(t, 2, claimed, "limit=0 应回落到缺省 20，把两条都领走")
}

// ListByTaskFiltered 的每个筛选维度都要生效：host 等值、method 大小写不敏感、path 通配
// （'*'→'%'）、状态区间；limit 非正时兜底 50。
func TestProxyStore_ListByTaskFiltered_AppliesEveryFilter(t *testing.T) {
	ctx := t.Context()
	pool, taskID := newProxyTask(t)
	s := NewProxyStore(pool)

	seed := []struct {
		method, path string
		status       int
	}{
		{"GET", "/api/login", 200},
		{"POST", "/page", 403},
		{"GET", "/api/other", 500},
		{"PUT", "/page", 200},
	}
	for _, r := range seed {
		_, err := s.Append(ctx, ProxyTraffic{
			Host: "f.example.com", Method: r.method, URL: "http://f.example.com" + r.path,
			Path: r.path, StatusCode: r.status,
		})
		require.NoError(t, err)
	}
	_, err := s.ClaimUnconsumedByHost(ctx, taskID, "f.example.com", 100)
	require.NoError(t, err)

	// host 等值（不剥端口：存储值是 host:port 时按原样比对）。
	got, err := s.ListByTaskFiltered(ctx, taskID, ProxyListFilter{Host: "f.example.com", Limit: 100})
	require.NoError(t, err)
	assert.Len(t, got, 4)

	// method 自动大写（用户可能传小写）。
	got, err = s.ListByTaskFiltered(ctx, taskID, ProxyListFilter{Method: "post", Limit: 100})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "/page", got[0].Path)

	// path 通配。
	got, err = s.ListByTaskFiltered(ctx, taskID, ProxyListFilter{Path: "/api/*", Limit: 100})
	require.NoError(t, err)
	assert.Len(t, got, 2)

	// 状态区间。
	got, err = s.ListByTaskFiltered(ctx, taskID, ProxyListFilter{StatusMin: 400, StatusMax: 499, Limit: 100})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, 403, got[0].StatusCode)

	// limit 非正兜底 50：4 条全部返回。
	got, err = s.ListByTaskFiltered(ctx, taskID, ProxyListFilter{Limit: 0})
	require.NoError(t, err)
	assert.Len(t, got, 4)
}

// 认知循环读本批流量查不到要上抛，不装成空清单——空清单会让规划者误判「没有可分析的材料」。
func TestProxyStore_ListByTask_PropagatesFailure(t *testing.T) {
	pool, _ := newProxyTask(t)
	s := NewProxyStore(pool)
	renameTable(t, pool, "proxy_traffic", "proxy_traffic_hold")

	_, err := s.ListByTask(t.Context(), "00000000-0000-0000-0000-000000000001")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "list proxy_traffic by task")
}

// 全局浏览查不到要上抛；计数与候选清单同理——三个读路径共享同一张表，一损俱损。
func TestProxyStore_GlobalReads_PropagateFailure(t *testing.T) {
	pool, _ := newProxyTask(t)
	s := NewProxyStore(pool)
	renameTable(t, pool, "proxy_traffic", "proxy_traffic_hold")

	_, err := s.ListPagedGlobal(t.Context(), ProxyListFilter{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "list proxy_traffic paged")

	_, err = s.CountGlobal(t.Context(), ProxyListFilter{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "count proxy_traffic")

	_, err = s.DistinctContentTypes(t.Context())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "distinct proxy_traffic content_types")

	_, err = s.CountSince(t.Context(), time.Now().Add(-time.Hour))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "统计代理流量")
}

// 留存批删写不进要上抛：清理循环据此停下来，不能把失败当「删完了」。
func TestProxyStore_DeleteOlderThan_PropagatesFailure(t *testing.T) {
	pool, _ := newProxyTask(t)
	s := NewProxyStore(pool)
	renameTable(t, pool, "proxy_traffic", "proxy_traffic_hold")

	_, err := s.DeleteOlderThan(t.Context(), time.Now().Add(-24*time.Hour))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "delete proxy_traffic older than")
}

// agent_traffic 表暂不可写时 Append 的失败要上抛：ingestor 丢弃该条并告警，不能装成功。
func TestAgentStore_Append_PropagatesWriteFailure(t *testing.T) {
	pool, taskID := newProxyTask(t)
	s := NewAgentStore(pool)
	renameTable(t, pool, "agent_traffic", "agent_traffic_hold")

	_, err := s.Append(t.Context(), AgentTraffic{TaskID: taskID, Method: "GET", URL: "http://h.example/"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "append agent_traffic")
}

// 读不存在的 agent 流量行返回包着 pgx.ErrNoRows 的错误。
func TestAgentStore_GetByID_MissingRow(t *testing.T) {
	pool, _ := newProxyTask(t)
	s := NewAgentStore(pool)

	_, err := s.GetByID(t.Context(), 999999)
	require.Error(t, err)
	assert.ErrorIs(t, err, pgx.ErrNoRows)
}

// agent 流量的每个筛选维度都要生效：身份、发起工具、状态上下界、时间下界、method 大小写
// 不敏感与 path 通配；limit 非正时兜底 50。
func TestAgentStore_ListByTaskFiltered_AppliesEveryFilter(t *testing.T) {
	ctx := t.Context()
	pool, taskID := newProxyTask(t)
	s := NewAgentStore(pool)

	now := time.Now()
	seed := []struct {
		tool, identity, method, path string
		status                       int
	}{
		{"curl", "admin", "GET", "/api/a", 200},
		{"browser", "admin", "POST", "/form", 500},
		{"curl", "", "GET", "/api/b", 404},
	}
	for _, r := range seed {
		_, err := s.Append(ctx, AgentTraffic{
			TaskID: taskID, Tool: r.tool, Identity: r.identity, Method: r.method,
			URL: "http://h.example.com" + r.path, Path: r.path, StatusCode: r.status,
		})
		require.NoError(t, err)
	}

	// 身份等值。
	got, err := s.ListByTaskFiltered(ctx, taskID, AgentListFilter{Identity: "admin", Limit: 100})
	require.NoError(t, err)
	assert.Len(t, got, 2)

	// 发起工具等值。
	got, err = s.ListByTaskFiltered(ctx, taskID, AgentListFilter{Tool: "browser", Limit: 100})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "/form", got[0].Path)

	// 状态区间。
	got, err = s.ListByTaskFiltered(ctx, taskID, AgentListFilter{StatusMin: 400, StatusMax: 499, Limit: 100})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, 404, got[0].StatusCode)

	// 时间下界：只统计「未来」的查询应为空（种子都在过去）。
	got, err = s.ListByTaskFiltered(ctx, taskID, AgentListFilter{Since: now.Add(time.Minute), Limit: 100})
	require.NoError(t, err)
	assert.Empty(t, got)

	// method 自动大写 + path 通配。
	got, err = s.ListByTaskFiltered(ctx, taskID, AgentListFilter{Method: "get", Path: "/api/*", Limit: 100})
	require.NoError(t, err)
	assert.Len(t, got, 2)

	// limit 非正兜底 50。
	got, err = s.ListByTaskFiltered(ctx, taskID, AgentListFilter{})
	require.NoError(t, err)
	assert.Len(t, got, 3)
}

// agent 流量的 task 内检索查不到要上抛。
func TestAgentStore_ListByTaskFiltered_PropagatesFailure(t *testing.T) {
	pool, _ := newProxyTask(t)
	s := NewAgentStore(pool)
	renameTable(t, pool, "agent_traffic", "agent_traffic_hold")

	_, err := s.ListByTaskFiltered(t.Context(), "00000000-0000-0000-0000-000000000001", AgentListFilter{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "list agent_traffic filtered")
}

// agent 流量的留存批删写不进要上抛。
func TestAgentStore_DeleteOlderThan_PropagatesFailure(t *testing.T) {
	pool, _ := newProxyTask(t)
	s := NewAgentStore(pool)
	renameTable(t, pool, "agent_traffic", "agent_traffic_hold")

	_, err := s.DeleteOlderThan(t.Context(), time.Now().Add(-24*time.Hour))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "delete agent_traffic older than")
}
