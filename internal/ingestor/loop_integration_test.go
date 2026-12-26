//go:build integration

package ingestor

import (
	"context"
	"encoding/json"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/agentrun"
	"github.com/V3teran/liusha/internal/assignment"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/proxy"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/traffic"
	"github.com/V3teran/liusha/internal/worker"
)

// addExternalSnap 投放一条代理捕获的外部流量快照（阈值之下只落库不建任务，除非批量=1）。
func addExternalSnap(t *testing.T, rdb *redis.Client, host string) {
	t.Helper()
	raw, err := json.Marshal(proxy.TrafficSnapshot{
		Source: "external", Host: host, Method: "GET", Scheme: "http",
		URI: "/login", Path: "/login", StatusCode: 200, Timestamp: time.Now(),
	})
	require.NoError(t, err)
	require.NoError(t, rdb.XAdd(t.Context(), &redis.XAddArgs{
		Stream: proxy.TrafficStream,
		Values: map[string]any{"snap": string(raw)},
	}).Err())
}

// snapMessage 把快照按生产的写法包成一条 Stream 消息（snap 字段 = JSON）。
func snapMessage(t *testing.T, snap *proxy.TrafficSnapshot) redis.XMessage {
	t.Helper()
	raw, err := json.Marshal(snap)
	require.NoError(t, err)
	return redis.XMessage{ID: "1-1", Values: map[string]any{"snap": string(raw)}}
}

// internalSnap 造一条沙盒自产流量快照（URL 用带端口的 HostPort，便于断言 fullURL 的取法）。
func internalSnap(runID, host string) *proxy.TrafficSnapshot {
	return &proxy.TrafficSnapshot{
		Source: "internal", AgentRunID: runID, Host: host, HostPort: host + ":8443",
		Method: "GET", Scheme: "https", URI: "/console?a=1", Path: "/console", StatusCode: 200,
		ResponseBody: []byte("页面内容"), Duration: 1500 * time.Millisecond,
	}
}

// seedRun 给快照反查准备归属：assignment → task → 一条 agent_run，返回 run 编号。
func seedRun(t *testing.T, tr *Traffic, pool *pgxpool.Pool) string {
	t.Helper()
	asg := dbtest.SeedAssignment(t, pool)
	tk, err := tr.tasks.Create(t.Context(), task.NewParams{AssignmentID: asg, Goal: "x", Sandbox: "main"})
	require.NoError(t, err)
	runID, err := tr.agentRuns.Create(t.Context(), agentrun.NewParams{TaskID: tk.ID})
	require.NoError(t, err)
	return runID
}

// proxyTaskCount 数本库由代理捕获建成的任务数（一切代理捕获任务挂在 source=proxy 的 assignment 下）。
func proxyTaskCount(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(t.Context(), `SELECT count(*) FROM task t
		JOIN assignment a ON a.id = t.assignment_id WHERE a.source = 'proxy'`).Scan(&n))
	return n
}

func proxyRowCount(t *testing.T, pool *pgxpool.Pool, host string) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(t.Context(),
		`SELECT count(*) FROM proxy_traffic WHERE host = $1`, host).Scan(&n))
	return n
}

func agentRowCount(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(t.Context(),
		`SELECT count(*) FROM agent_traffic`).Scan(&n))
	return n
}

// readGroup 以指定消费者从消费组领新消息。
func readGroup(t *testing.T, tr *Traffic, consumer string) []redis.XMessage {
	t.Helper()
	res, err := tr.rdb.XReadGroup(t.Context(), &redis.XReadGroupArgs{
		Group:    tr.group,
		Consumer: consumer,
		Streams:  []string{tr.stream, ">"},
	}).Result()
	require.NoError(t, err)
	require.Len(t, res, 1)
	return res[0].Messages
}

// pendingCount 是消费组 PEL 里的消息数（处理失败未 ACK 的消息滞留在这里）。
func pendingCount(t *testing.T, tr *Traffic) int64 {
	t.Helper()
	n, err := tr.rdb.XPending(t.Context(), tr.stream, tr.group).Result()
	require.NoError(t, err)
	return n.Count
}

// renameTrafficTable 在本测试自己的数据库里改表名，制造「落库写不进」的瞬时故障；恢复即改回。
func renameTrafficTable(t *testing.T, pool *pgxpool.Pool, from, to string) {
	t.Helper()
	_, err := pool.Exec(t.Context(), `ALTER TABLE `+from+` RENAME TO `+to)
	require.NoError(t, err)
}

// waitFor 轮询等待后台循环的可见效果（真实时间：消费循环的阻塞读取与自愈重试是秒级）。
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("等待超时：%s", what)
}

// NewTraffic 校验依赖齐全才构造；消费组幂等创建（已存在即容忍 BUSYGROUP）。
func TestNewTraffic(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	ctx := t.Context()

	full := Deps{
		Redis:       rdb,
		Assignments: assignment.NewStore(pool),
		Tasks:       task.NewStore(pool),
		ProxyStore:  traffic.NewProxyStore(pool),
		AgentStore:  traffic.NewAgentStore(pool),
		AgentRuns:   agentrun.NewStore(pool),
		Enqueuer:    worker.NewClient(asynq.RedisClientOpt{Addr: mr.Addr()}),
		Sandboxes:   []string{"main"},
		Logger:      zerolog.Nop(),
	}
	missing := full
	missing.Sandboxes = nil
	_, err := NewTraffic(ctx, missing)
	require.Error(t, err, "缺一项即拒绝构造")

	_, err = NewTraffic(ctx, full)
	require.NoError(t, err)
	// 组已建出：再次创建应报 BUSYGROUP。
	_, err = rdb.XGroupCreateMkStream(ctx, proxy.TrafficStream, consumerGroup, "$").Result()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "BUSYGROUP")
	// 已存在的组不报错（多副本同时构造是常态）。
	_, err = NewTraffic(ctx, full)
	require.NoError(t, err)
}

// process 的 ACK 纪律：成功才 ACK；瞬时失败（落库写不进）留在 PEL，回收循环重投——
// at-least-once，短暂故障恢复后同一批流量补上，不丢。
func TestProcess_AckDisciplineAndReclaim(t *testing.T) {
	const host = "replay.example.com"
	tr, mr, pool := newTestTraffic(t, 100) // 高阈值：只落库不触发建任务
	ctx := t.Context()

	// 成功即 ACK：PEL 清空，流量落库。
	addExternalSnap(t, tr.rdb, host)
	msgs := readGroup(t, tr, tr.name)
	require.Len(t, msgs, 1)
	tr.process(ctx, msgs[0])
	assert.Zero(t, pendingCount(t, tr))
	assert.Equal(t, 1, proxyRowCount(t, pool, host))

	// 瞬时失败不 ACK：表暂不可写 → 消息滞留 PEL。
	renameTrafficTable(t, pool, "proxy_traffic", "proxy_traffic_hold")
	addExternalSnap(t, tr.rdb, host)
	msgs = readGroup(t, tr, tr.name)
	require.Len(t, msgs, 1)
	tr.process(ctx, msgs[0])
	assert.EqualValues(t, 1, pendingCount(t, tr), "落库失败的消息应留在 PEL")

	// 故障恢复后，回收循环把滞留消息重投补上：闲置超阈值 → XAUTOCLAIM 领走重处理 → ACK。
	// （miniredis 的 FastForward 只缩 TTL 不动投递时刻，拨时钟造闲置时长。）
	renameTrafficTable(t, pool, "proxy_traffic_hold", "proxy_traffic")
	mr.SetTime(time.Now().Add(2 * reclaimMinIdle))
	tr.reclaimOnce(ctx)
	assert.Zero(t, pendingCount(t, tr), "恢复后重投应处理成功并 ACK")
	assert.Equal(t, 2, proxyRowCount(t, pool, host), "重投补上丢失的那条")
}

// 消息分流：snap 字段缺失、JSON 解析失败是毒消息，直接丢弃并返回可 ACK；internal 流量反查
// run 落 agent_traffic，external 流量落 proxy_traffic——两条路互不触发对方。
func TestHandleMessage_Routing(t *testing.T) {
	tr, _, pool := newTestTraffic(t, 100)
	ctx := t.Context()
	runID := seedRun(t, tr, pool)

	// 毒消息：缺 snap 字段 / JSON 坏——返回 nil（可安全 ACK），不落任何表。
	assert.NoError(t, tr.handleMessage(ctx, redis.XMessage{ID: "1-1", Values: map[string]any{"other": "x"}}))
	assert.NoError(t, tr.handleMessage(ctx, redis.XMessage{ID: "1-2", Values: map[string]any{"snap": "{不是JSON"}}))
	assert.Zero(t, proxyRowCount(t, pool, "route.example.com"))
	assert.Zero(t, agentRowCount(t, pool))

	// internal：反查到 run → 落 agent_traffic（task_id 来自反查，URL 与时长一并带上）。
	require.NoError(t, tr.handleMessage(ctx, snapMessage(t, internalSnap(runID, "route.example.com"))))
	assert.Equal(t, 1, agentRowCount(t, pool))
	var gotTask, gotURL string
	var gotMs int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT task_id::text, url, duration_ms FROM agent_traffic WHERE agent_run_id = $1`, runID).
		Scan(&gotTask, &gotURL, &gotMs))
	assert.NotEmpty(t, gotTask, "task_id 来自 run 反查")
	assert.Equal(t, "https://route.example.com:8443/console?a=1", gotURL, "URL 用带端口的 HostPort 拼完整")
	assert.Equal(t, 1500, gotMs)

	// external：落 proxy_traffic（不进 agent_traffic），阈值之下不建任务。
	require.NoError(t, tr.handleMessage(ctx, snapMessage(t, &proxy.TrafficSnapshot{
		Source: "external", Host: "route.example.com", Method: "GET", Scheme: "http",
		URI: "/", Path: "/", StatusCode: 200,
	})))
	assert.Equal(t, 1, proxyRowCount(t, pool, "route.example.com"))
	assert.Equal(t, 0, proxyTaskCount(t, pool), "阈值之下不建任务")
}

// handleInternalSnap 的丢弃分支：缺 agent_run_id、反查不到 run 的沙盒流量直接丢弃，不落库。
func TestHandleInternalSnap_DropsUnattributable(t *testing.T) {
	tr, _, pool := newTestTraffic(t, 100)
	ctx := t.Context()

	tr.handleInternalSnap(ctx, &proxy.TrafficSnapshot{Source: "internal", Host: "x.example.com"})
	tr.handleInternalSnap(ctx, internalSnap("00000000-0000-0000-0000-000000000000", "x.example.com"))
	assert.Zero(t, agentRowCount(t, pool), "归不了属的流量应丢弃")
}

// external 快照：落库 + 喂窗口；攒够一批即抢锁建代理捕获任务并把本批流量认领到它名下；
// 落库失败是瞬时故障，返回 error 让调用方留 PEL 重投。
func TestHandleExternalSnap_BatchesIntoTask(t *testing.T) {
	const host = "batch.example.com"
	tr, _, pool := newTestTraffic(t, 2) // 阈值 2
	ctx := t.Context()
	snap := &proxy.TrafficSnapshot{
		Source: "external", Host: host, Method: "POST", Scheme: "http",
		URI: "/api", Path: "/api", StatusCode: 403,
	}

	// 第 1 条：只落库，不建任务。
	require.NoError(t, tr.handleExternalSnap(ctx, snap))
	assert.Equal(t, 1, proxyRowCount(t, pool, host))
	assert.Equal(t, 0, proxyTaskCount(t, pool))

	// 第 2 条达阈值：落库 + 建任务 + 本批两条全部认领。
	require.NoError(t, tr.handleExternalSnap(ctx, snap))
	assert.Equal(t, 1, proxyTaskCount(t, pool))
	n, err := tr.proxyStore.CountUnconsumedByHost(ctx, host, 100)
	require.NoError(t, err)
	assert.Zero(t, n, "本批流量应已认领到任务名下")

	// 落库失败是瞬时故障：返回 error（调用方留 PEL 重投），不继续走聚合与建任务。
	renameTrafficTable(t, pool, "proxy_traffic", "proxy_traffic_hold")
	err = tr.handleExternalSnap(ctx, snap)
	renameTrafficTable(t, pool, "proxy_traffic_hold", "proxy_traffic")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "proxy_traffic 落库失败")
	assert.Equal(t, 1, proxyTaskCount(t, pool))
}

// 超时补偿：攒了但没攒满、窗口已过期的静默主机由 sweepOnce 兜底建任务；窗口抢锁清零后
// 再扫一轮不会重复建。
func TestSweepOnce_SpawnsTaskForExpiredWindow(t *testing.T) {
	const host = "silent.example.com"
	tr, mr, pool := newTestTraffic(t, 3)
	ctx := t.Context()

	// 攒 2 条（阈值 3，永不触发），把窗口首条时间改老模拟超时。
	for range 2 {
		_, err := tr.agg.observe(ctx, host)
		require.NoError(t, err)
	}
	oldMs := strconv.FormatInt(time.Now().Add(-2*tr.agg.window).UnixMilli(), 10)
	require.NoError(t, mr.Set(tr.agg.firstKey(host), oldMs))

	tr.sweepOnce(ctx)
	assert.Equal(t, 1, proxyTaskCount(t, pool), "超时补偿应兜底建任务")

	tr.sweepOnce(ctx)
	assert.Equal(t, 1, proxyTaskCount(t, pool), "窗口已清零，再扫不重复建")
}

// 停机排空：ctx 取消先关闸（之后一律拒收），已收下的流量照常落库；关闸动作与排空同一个
// 处理路径，恢复时不会丢已回过 200 的流量。
func TestDrainInternal_ClosesGateAndDrains(t *testing.T) {
	tr, _, pool := newTestTraffic(t, 100)
	runID := seedRun(t, tr, pool)
	ctx, cancel := context.WithCancel(t.Context())

	go tr.drainInternal(ctx)
	require.True(t, tr.SubmitInternal(internalSnap(runID, "drain.example.com")), "开闸时应收下")
	waitFor(t, "流量落库", func() bool { return agentRowCount(t, pool) == 1 })

	cancel()
	waitFor(t, "闸门关闭", func() bool {
		tr.internalMu.RLock()
		defer tr.internalMu.RUnlock()
		return tr.internalClosed
	})
	assert.False(t, tr.SubmitInternal(internalSnap(runID, "drain.example.com")), "关闸后应拒收")
}

// 直接关闸（不经排空协程）：队列里已囤下的流量在时限内逐条处理（可归属的落库、缺 run 的
// 丢弃），随后闸门关闭、新流量拒收。
func TestCloseInternal_DrainsRemaining(t *testing.T) {
	tr, _, pool := newTestTraffic(t, 100)
	runID := seedRun(t, tr, pool)
	// 不起 drainInternal：先囤两条，其中一条缺 agent_run_id。
	require.True(t, tr.SubmitInternal(internalSnap(runID, "close.example.com")))
	tr.SubmitInternal(&proxy.TrafficSnapshot{Source: "internal", Host: "close.example.com"})

	tr.closeInternal()

	assert.Equal(t, 1, agentRowCount(t, pool), "可归属的已收下流量应落库，缺 run 的照常丢弃")
	assert.False(t, tr.SubmitInternal(internalSnap(runID, "close.example.com")), "关闸后应拒收")
}

// Run 的 NOGROUP 自愈：消费组被清掉后（Stream 清空是 Redis 运维的常见 aftermath），重建组以
// 起点补读既有消息——组缺失期间投放的消息不丢，处理成功照常 ACK。
func TestRun_SelfHealsMissingGroup(t *testing.T) {
	const host = "nogroup.example.com"
	tr, _, pool := newTestTraffic(t, 1) // 阈值 1：一条即建任务
	// 拆组模拟运维误清；随后投放的消息落在组缺失的 Stream 上。
	require.NoError(t, tr.rdb.XGroupDestroy(t.Context(), proxy.TrafficStream, consumerGroup).Err())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	addExternalSnap(t, tr.rdb, host) // 组不存在时投放——消息已进 Stream

	runErr := make(chan error, 1)
	go func() { runErr <- tr.Run(ctx) }()

	waitFor(t, "代理捕获任务建成", func() bool { return proxyTaskCount(t, pool) == 1 })
	waitFor(t, "消息 ACK（PEL 清空）", func() bool { return pendingCount(t, tr) == 0 })
	assert.Equal(t, 1, proxyRowCount(t, pool, host))

	cancel()
	select {
	case err := <-runErr:
		require.ErrorIs(t, err, context.Canceled, "ctx 取消即返回")
	case <-time.After(5 * time.Second):
		buf := make([]byte, 1<<20)
		buf = buf[:runtime.Stack(buf, true)]
		t.Fatalf("取消后 Run 未返回\n%s", buf)
	}
}
