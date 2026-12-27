//go:build integration

package ingestor

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/proxy"
	"github.com/V3teran/liusha/internal/scenariostore"
	"github.com/V3teran/liusha/internal/traffic"
)

// stubScenarios 是 ScenarioResolver 的桩：可注入读缺省场景的失败或一个具体场景。
type stubScenarios struct {
	err error
	def *scenariostore.Scenario
}

func (s *stubScenarios) DefaultScenario(context.Context) (*scenariostore.Scenario, error) {
	return s.def, s.err
}

// loggingTraffic 在既有夹具上把日志换成缓冲：既要行为，也要断言「失败要可见」的告警真的发了。
// 缓冲带锁：spawnProxyTask 的降级路径可能在别的协程写日志（排空循环），裸 bytes.Buffer 会竞争。
func loggingTraffic(t *testing.T, batchSize int) (*Traffic, *syncBuffer, *miniredis.Miniredis, *pgxpool.Pool) {
	t.Helper()
	tr, mr, pool := newTestTraffic(t, batchSize)
	buf := &syncBuffer{}
	tr.logger = zerolog.New(buf)
	return tr, buf, mr, pool
}

// 抢锁建任务前读缺省场景失败（场景库故障）：本批流量暂不下发——快照一旦落定，续跑纠正不了，
// 不能建出无场景的任务。流量保持未消费，等下一批重试。
func TestSpawnProxyTask_GivesUpWhenScenarioLookupFails(t *testing.T) {
	const host = "noscn.example.com"
	tr, buf, _, pool := loggingTraffic(t, 3)
	tr.scenarios = &stubScenarios{err: errors.New("场景库不可用")}
	ctx := t.Context()
	seedProxyTraffic(t, tr, host, 1)
	require.True(t, mustClaim(t, tr, host))

	tr.spawnProxyTask(ctx, host)

	assert.Zero(t, proxyTaskCount(t, pool), "读缺省场景失败不该建任务")
	assert.Contains(t, buf.String(), "读缺省场景失败，本批代理流量暂不下发")
	assert.EqualValues(t, 1, unconsumedCount(t, tr, host), "流量保持未消费，等下一批")
}

// 缺省场景可用时随任务落快照：任务此后读自身快照，场景之后被改、停用、删除都不影响它。
func TestSpawnProxyTask_SnapshotsDefaultScenario(t *testing.T) {
	const host = "scn.example.com"
	tr, buf, _, pool := loggingTraffic(t, 3)
	tr.scenarios = &stubScenarios{def: &scenariostore.Scenario{Code: "ctf", Name: "CTF", Body: "场景正文"}}
	ctx := t.Context()
	seedProxyTraffic(t, tr, host, 1)
	require.True(t, mustClaim(t, tr, host))

	tr.spawnProxyTask(ctx, host)

	assert.Equal(t, 1, proxyTaskCount(t, pool))
	assert.NotContains(t, buf.String(), "失败", "装配齐全时不应有降级告警")
	var code, name, body string
	require.NoError(t, pool.QueryRow(ctx, `SELECT scenario, scenario_name, scenario_body FROM task
		JOIN assignment a ON a.id = task.assignment_id WHERE a.source = 'proxy'`).
		Scan(&code, &name, &body))
	assert.Equal(t, "ctf", code)
	assert.Equal(t, "CTF", name)
	assert.Equal(t, "场景正文", body)
}

// 沙盒池为空：挑不出落点的任务建不下去，告警留痕、不留半截任务。
func TestSpawnProxyTask_WarnsWhenNoSandboxInPool(t *testing.T) {
	const host = "nosbx.example.com"
	tr, buf, _, pool := loggingTraffic(t, 3)
	tr.sandboxes = nil
	ctx := t.Context()
	seedProxyTraffic(t, tr, host, 1)
	require.True(t, mustClaim(t, tr, host))

	tr.spawnProxyTask(ctx, host)

	assert.Zero(t, proxyTaskCount(t, pool))
	assert.Contains(t, buf.String(), "挑选沙盒失败")
}

// 批次建不出来（assignment 表暂时写不进）：告警留痕，不留半截任务。
func TestSpawnProxyTask_WarnsWhenAssignmentCreateFails(t *testing.T) {
	const host = "noasg.example.com"
	tr, buf, _, pool := loggingTraffic(t, 3)
	ctx := t.Context()
	seedProxyTraffic(t, tr, host, 1)
	require.True(t, mustClaim(t, tr, host))

	renameTrafficTable(t, pool, "assignment", "assignment_hold")
	tr.spawnProxyTask(ctx, host)
	renameTrafficTable(t, pool, "assignment_hold", "assignment")

	assert.Zero(t, proxyTaskCount(t, pool))
	assert.Contains(t, buf.String(), "建代理捕获 assignment 失败")
}

// 领取流量失败（proxy_traffic 表暂时读不了）：当场撤销刚建的任务（ending=failed），不留空任务。
func TestSpawnProxyTask_AbortsWhenClaimFails(t *testing.T) {
	const host = "noclaim.example.com"
	tr, buf, _, pool := loggingTraffic(t, 3)
	ctx := t.Context()
	seedProxyTraffic(t, tr, host, 1)
	require.True(t, mustClaim(t, tr, host))

	renameTrafficTable(t, pool, "proxy_traffic", "proxy_traffic_hold")
	tr.spawnProxyTask(ctx, host)
	renameTrafficTable(t, pool, "proxy_traffic_hold", "proxy_traffic")

	assert.Equal(t, 1, proxyTaskCount(t, pool), "任务行还在——撤销是落终态，不是删行")
	assert.Contains(t, buf.String(), "领取 proxy_traffic 失败，abort 本 task")
	var status, ending string
	require.NoError(t, pool.QueryRow(ctx, `SELECT t.status, t.ending FROM task t
		JOIN assignment a ON a.id = t.assignment_id WHERE a.source = 'proxy'`).
		Scan(&status, &ending))
	assert.Equal(t, "aborted", status)
	assert.Equal(t, "failed", ending)
}

// 领满一批而库里仍有积压时重开窗口失败（Redis 抖动）、任务入队失败（asynq 不可达）：任务已在
// 目标定稿后建成、审计已落，两处失败都只告警留痕——剩余流量等下一条新流量开窗口。
func TestSpawnProxyTask_KeepsTaskWhenBacklogReopenAndEnqueueFail(t *testing.T) {
	const host = "enqueuefail.example.com"
	tr, buf, mr, pool := loggingTraffic(t, 3)
	sink := &stubAudit{}
	tr.audit = sink
	ctx := t.Context()
	seedProxyTraffic(t, tr, host, 4) // 一批 3 条 + 积压 1 条
	require.True(t, mustClaim(t, tr, host))

	mr.Close() // 窗口重开与入队都写 Redis：先挂掉再建任务
	tr.spawnProxyTask(ctx, host)

	assert.Equal(t, 1, proxyTaskCount(t, pool), "目标定稿之后任务已建成，后续失败不撤销它")
	assert.Contains(t, buf.String(), "为剩余代理流量重开窗口失败")
	assert.Contains(t, buf.String(), "代理捕获 task 入队失败")
	require.Len(t, sink.events, 1, "审计在目标定稿时已落，不受后续失败影响")
	assert.Equal(t, "task.create", sink.events[0].Action)
}

// 入队前先建 agent_run 行：这一步失败同样是「任务已建成、入队失败」的降级——告警留痕，
// 由运行恢复器兜底重投。
func TestSpawnProxyTask_KeepsTaskWhenRunRowCreateFails(t *testing.T) {
	const host = "runrowfail.example.com"
	tr, buf, _, pool := loggingTraffic(t, 3)
	tr.audit = &stubAudit{}
	ctx := t.Context()
	seedProxyTraffic(t, tr, host, 1)
	require.True(t, mustClaim(t, tr, host))

	renameTrafficTable(t, pool, "agent_run", "agent_run_hold")
	tr.spawnProxyTask(ctx, host)

	assert.Equal(t, 1, proxyTaskCount(t, pool))
	assert.Contains(t, buf.String(), "代理捕获 task 入队失败")
}

// 聚合窗口 observe 失败（Redis 抖动）：流量已落库，返回 nil 让消息照常 ACK——
// 未触发部分等下一条流量的窗口重试。
func TestHandleExternalSnap_KeepsAckWhenAggregateObservationFails(t *testing.T) {
	const host = "obsfail.example.com"
	tr, buf, mr, pool := loggingTraffic(t, 100)
	mr.Close()

	snap := &proxy.TrafficSnapshot{Source: "external", Host: host, Method: "GET", Scheme: "http", URI: "/", Path: "/", StatusCode: 200}
	require.NoError(t, tr.handleExternalSnap(t.Context(), snap), "落库成功后聚合失败不该让消息留在 PEL")
	assert.Equal(t, 1, proxyRowCount(t, pool, host), "流量已安全落库")
	assert.Contains(t, buf.String(), "聚合窗口 observe 失败")
	assert.Zero(t, proxyTaskCount(t, pool))
}

// 别的实例已持锁：本实例安静跳过（幂等），不建任务、不告警。
func TestHandleExternalSnap_SkipsWhenAnotherInstanceHoldsLock(t *testing.T) {
	const host = "locked.example.com"
	tr, buf, mr, pool := loggingTraffic(t, 2)
	ctx := t.Context()
	require.NoError(t, mr.Set(tr.agg.lockKey(host), "1"))
	mr.SetTTL(tr.agg.lockKey(host), 10*time.Second)

	snap := &proxy.TrafficSnapshot{Source: "external", Host: host, Method: "GET", Scheme: "http", URI: "/", Path: "/", StatusCode: 200}
	require.NoError(t, tr.handleExternalSnap(ctx, snap))
	require.NoError(t, tr.handleExternalSnap(ctx, snap))

	assert.Zero(t, proxyTaskCount(t, pool))
	assert.NotContains(t, buf.String(), "聚合抢锁失败", "抢不到锁是常态，不该告警")
}

// agent_traffic 暂时写不进（表被挪走）：internal 流量丢弃并告警——消息已 ACK，best-effort
// 副产物不为瞬时故障重投。
func TestHandleInternalSnap_WarnsWhenAgentTrafficWriteFails(t *testing.T) {
	const host = "agentwritefail.example.com"
	tr, buf, _, pool := loggingTraffic(t, 100)
	runID := seedRun(t, tr, pool)
	ctx := t.Context()

	renameTrafficTable(t, pool, "agent_traffic", "agent_traffic_hold")
	tr.handleInternalSnap(ctx, internalSnap(runID, host))
	renameTrafficTable(t, pool, "agent_traffic_hold", "agent_traffic")

	assert.Zero(t, agentRowCount(t, pool))
	assert.Contains(t, buf.String(), "agent_traffic 落库失败")
}

// 停机排空撞上写不动的 sink（agent_traffic 拨号被拖住）：时限一到，剩余已收下的流量按条数
// 记日志放弃——已回过 200 的流量不能悄悄丢，也不能无限等。
func TestCloseInternal_DropsTrafficWhenSinkStalls(t *testing.T) {
	const host = "stallsink.example.com"
	tr, buf, _, pool := loggingTraffic(t, 100)
	runID := seedRun(t, tr, pool)

	// 慢速池：拨号睡 30 秒，靠 closeInternal 的 5 秒时限先到——不依赖黑洞地址，确定性地慢。
	cfg, err := pgxpool.ParseConfig(pool.Config().ConnConfig.ConnString())
	require.NoError(t, err)
	cfg.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(30 * time.Second):
			return nil, errors.New("慢速池：拨号被测试拖住")
		}
	}
	slowPool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(slowPool.Close)
	tr.agentStore = traffic.NewAgentStore(slowPool)

	require.True(t, tr.SubmitInternal(internalSnap(runID, host)))
	require.True(t, tr.SubmitInternal(internalSnap(runID, host)))

	start := time.Now()
	tr.closeInternal()
	assert.Less(t, time.Since(start), 15*time.Second, "排空时限（5s）一到就放弃，不无限等")
	assert.Contains(t, buf.String(), "停机排空 internal 流量超时，剩余流量未落库")
	assert.False(t, tr.SubmitInternal(internalSnap(runID, host)), "关闸后拒收")
}

// mustClaim 让测试以「本实例赢了抢锁」的状态进入 spawnProxyTask：先经聚合器真实抢锁。
func mustClaim(t *testing.T, tr *Traffic, host string) bool {
	t.Helper()
	won, err := tr.agg.claimAndReset(t.Context(), host)
	if err != nil {
		t.Fatalf("claimAndReset: %v", err)
	}
	return won
}

// unconsumedCount 数某 host 还剩多少未消费流量（给「暂不下发、等下一批」的断言用）。
func unconsumedCount(t *testing.T, tr *Traffic, host string) int64 {
	t.Helper()
	n, err := tr.proxyStore.CountUnconsumedByHost(t.Context(), host, 100)
	if err != nil {
		t.Fatalf("count unconsumed: %v", err)
	}
	return n
}
