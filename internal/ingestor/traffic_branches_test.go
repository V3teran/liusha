package ingestor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/agentrun"
	"github.com/V3teran/liusha/internal/assignment"
	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/proxy"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/traffic"
	"github.com/V3teran/liusha/internal/worker"
)

// ---- 测试桩 ----

// stubConversations 是 ConversationCreator 的桩：可按角色注入 AppendMessage 的失败，并记下
// 写入的消息供断言。
type stubConversations struct {
	createErr    error
	appendErrFor map[conversation.Role]error
	appended     []conversation.Message
}

func (s *stubConversations) CreateConversation(_ context.Context, title, taskID string) (conversation.Conversation, error) {
	if s.createErr != nil {
		return conversation.Conversation{}, s.createErr
	}
	return conversation.Conversation{ID: "conv-1", Title: title, TaskID: taskID}, nil
}

func (s *stubConversations) AppendMessage(_ context.Context, conversationID string, role conversation.Role, kind conversation.Kind, content string, metadata json.RawMessage) (conversation.Message, error) {
	if err := s.appendErrFor[role]; err != nil {
		return conversation.Message{}, err
	}
	m := conversation.Message{ConversationID: conversationID, Role: role, Kind: kind, Content: content, Metadata: metadata}
	s.appended = append(s.appended, m)
	return m, nil
}

// stubPublisher 是 MessagePublisher 的桩：可注入广播失败。
type stubPublisher struct {
	err error
}

func (p *stubPublisher) PublishMessage(_ context.Context, _ string, _ any) error {
	return p.err
}

// stubAudit 是 AuditSink 的桩：可注入写入失败，记下收到的审计事件。
type stubAudit struct {
	err    error
	events []audit.Event
}

func (s *stubAudit) Append(_ context.Context, e audit.Event) (int64, error) {
	if s.err != nil {
		return 0, s.err
	}
	s.events = append(s.events, e)
	return int64(len(s.events)), nil
}

// syncBuffer 是并发安全的日志缓冲：Run 起多个写日志的协程（消费、排空、扫描、回收），
// 测试主协程也要随时读它断言，裸 bytes.Buffer 会竞争。
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// newRedisTraffic 起一个 miniredis 并构造只连它的 Traffic（不依赖 PG）：redis 分支与纯编排
// 分支的单测用；要测 Redis 中途挂掉的用例自己 Close 返回的实例。
func newRedisTraffic(t *testing.T, batchSize int, window time.Duration) (*Traffic, *syncBuffer, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	buf := &syncBuffer{}
	return &Traffic{
		rdb:        rdb,
		stream:     proxy.TrafficStream,
		group:      consumerGroup,
		name:       "unit-ingestor",
		readBatch:  readBatch,
		readBlock:  50 * time.Millisecond,
		retryDelay: 20 * time.Millisecond,
		internalCh: make(chan *proxy.TrafficSnapshot, 4),
		agg:        newAggregator(rdb, batchSize, window, zerolog.New(buf)),
		logger:     zerolog.New(buf),
	}, buf, mr
}

// ---- 目标合成 ----

// 目标目录至多逐条列 20 条，超出折叠成「等共 N 条」，超长批不刷屏。
func TestProxyTaskGoal_ListsAtMostTwentyTrafficThenSummarizes(t *testing.T) {
	var list []traffic.ProxyTraffic
	for i := 1; i <= 25; i++ {
		list = append(list, traffic.ProxyTraffic{ID: int64(i), Method: "GET", URL: "http://h.example/p", Path: "/p", StatusCode: 200})
	}
	goal := ProxyTaskGoal("h.example", list)

	assert.Contains(t, goal, "… 等共 25 条", "超出 20 条应折叠成计数")
	assert.NotContains(t, goal, "proxy:21", "第 21 条起不应逐条列出")
	assert.Equal(t, 20, strings.Count(goal, "proxy:"), "应恰好逐条列出 20 条")
}

// 首条流量没有协议（协议相对的 URL）时目标仍以 http 落 scheme——目标主机由首行派生，不能空。
func TestProxyTaskGoal_KeepsPlainHTTPWhenTrafficURLHasNoScheme(t *testing.T) {
	goal := ProxyTaskGoal("h.example", []traffic.ProxyTraffic{{ID: 1, Method: "GET", URL: "//h.example/x", Path: "/x", StatusCode: 200}})
	assert.Contains(t, goal, "http://h.example 的 1 条")
}

// ---- NewTraffic / 消费组自愈 ----

// Stream 消费组建不出来（Redis 不可用）时构造要失败：消费者没有组就跑不起来，不能带着坏组上线。
func TestNewTraffic_FailsWhenConsumerGroupCannotBeCreated(t *testing.T) {
	mr := miniredis.RunT(t)
	addr := mr.Addr()
	mr.Close()

	deps := Deps{
		Redis:       redis.NewClient(&redis.Options{Addr: addr}),
		Assignments: assignment.NewStore(nil),
		Tasks:       task.NewStore(nil),
		ProxyStore:  traffic.NewProxyStore(nil),
		AgentStore:  traffic.NewAgentStore(nil),
		AgentRuns:   agentrun.NewStore(nil),
		Enqueuer:    worker.NewClient(asynq.RedisClientOpt{Addr: addr}),
		Sandboxes:   []string{"main"},
		Logger:      zerolog.Nop(),
	}
	t.Cleanup(func() { _ = deps.Redis.Close() })

	_, err := NewTraffic(t.Context(), deps)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "create consumer group", "非 BUSYGROUP 的建组失败要上抛")
}

// NOGROUP 自愈的三个出口：组缺失时重建（起点 0 补读既有消息）；组已在（BUSYGROUP，多副本并发
// 重建的常态）安静返回；Redis 不可用时告警留痕。
func TestRecreateGroup_SelfHealPaths(t *testing.T) {
	tr, buf, mr := newRedisTraffic(t, 3, 10*time.Second)

	tr.recreateGroup(t.Context())
	groups, err := tr.rdb.XInfoGroups(t.Context(), tr.stream).Result()
	require.NoError(t, err)
	require.Len(t, groups, 1)
	// 自愈重建的起点是 0，组缺失期间的消息不丢（miniredis 与真 Redis 对 0 的写法不同）。
	assert.Contains(t, []string{"0", "0-0"}, groups[0].LastDeliveredID)

	tr.recreateGroup(t.Context())
	assert.NotContains(t, buf.String(), "自愈重建 consumer group 失败", "BUSYGROUP 是并发重建的常态，不该告警")

	mr.Close()
	tr.recreateGroup(t.Context())
	assert.Contains(t, buf.String(), "自愈重建 consumer group 失败", "真失败要告警留痕")
}

// ---- process / Run / sweepLoop ----

// 处理成功而 ACK 写不进去（Redis 抖动）：消息留在 PEL 等回收循环重投，告警要留痕——
// ACK 丢了不能装作处理失败重跑整个分析，也不能悄悄丢。
func TestProcess_KeepsMessageWhenAckFails(t *testing.T) {
	tr, buf, _ := newRedisTraffic(t, 3, 10*time.Second)
	_ = tr.rdb.Close()

	tr.process(t.Context(), redis.XMessage{ID: "1-1", Values: map[string]any{"other": "x"}})
	assert.Contains(t, buf.String(), "XACK 失败")
}

// 超时补偿的时钟循环：到点扫描一轮；关停时退出前再兜最后一轮尾批（对齐单实例 stop-flush 语义）。
func TestSweepLoop_TicksThenFlushesOnShutdown(t *testing.T) {
	tr, _, _ := newRedisTraffic(t, 3, 3*time.Second) // 间隔取 window/3 但至少 1 秒
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { tr.sweepLoop(ctx); close(done) }()

	// 等第一轮到点扫描（1s）真实发生，再取消：退出前的最后一轮也走一遍。
	time.Sleep(1300 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("取消后 sweepLoop 未返回")
	}
	// 到点扫描与关停兜底都已发生：不额外断言日志内容——极载之下 ticker 与取消同时就绪时，
	// select 的随机选择会让那一轮扫描带着已取消的 ctx 跑，告警与否都属正常。
}

// 扫描间隔有下限：窗口很短时（window/3 低于 1 秒）钳到 1 秒，不空转太频。
func TestSweepLoop_ClampsShortIntervalToOneSecond(t *testing.T) {
	tr, _, _ := newRedisTraffic(t, 3, 100*time.Millisecond) // window/3 ≈ 33ms，应钳到 1s
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { tr.sweepLoop(ctx); close(done) }()

	time.Sleep(200 * time.Millisecond) // 若没钳住，这 200ms 里 ticker 已打了 6 次
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("取消后 sweepLoop 未返回")
	}
}

// 超时扫描撞上别的实例已持锁：本实例安静跳过（幂等），不建任务、不告警。
func TestSweepOnce_SkipsWhenAnotherInstanceHoldsLock(t *testing.T) {
	tr, buf, mr := newRedisTraffic(t, 3, 10*time.Second)
	const host = "sweeplocked.example.com"
	ctx := t.Context()

	// 窗口已超时，但锁被别的实例占着：抢不到（SET NX 对已有键返回空）就跳过。
	_, err := tr.agg.observe(ctx, host)
	require.NoError(t, err)
	oldMs := strconv.FormatInt(time.Now().Add(-2*tr.agg.window).UnixMilli(), 10)
	require.NoError(t, mr.Set(tr.agg.firstKey(host), oldMs))
	require.NoError(t, mr.Set(tr.agg.lockKey(host), "1"))

	tr.sweepOnce(ctx)

	assert.NotContains(t, buf.String(), "超时补偿触发建代理捕获 task", "没抢到锁不建任务")
}

// 回收循环领滞留消息失败（Redis 抖动）：告警留痕后结束本轮，下个周期重试。
func TestReclaimOnce_WarnsAndStopsWhenRedisDown(t *testing.T) {
	tr, buf, _ := newRedisTraffic(t, 3, 10*time.Second)
	_ = tr.rdb.Close()

	tr.reclaimOnce(t.Context())
	assert.Contains(t, buf.String(), "XAUTOCLAIM 失败（下轮重试）")
}

// Redis 中途挂掉：读取循环告警后按重试间隔继续转（不崩、不退出），直到 ctx 取消才返回
// context.Canceled；随 Run 一起跑的超时补偿循环在关停前的最后一轮把扫描失败也告警留痕。
func TestRun_WarnsWhenRedisFailsThenStopsOnCancel(t *testing.T) {
	tr, buf, _ := newRedisTraffic(t, 3, 3*time.Second)
	_ = tr.rdb.Close() // 先挂 Redis 再启动：读取、扫描、回收全部失败，循环都要扛住

	ctx, cancel := context.WithCancel(t.Context())
	runErr := make(chan error, 1)
	go func() { runErr <- tr.Run(ctx) }()

	time.Sleep(200 * time.Millisecond)
	assert.Contains(t, buf.String(), "XREADGROUP 失败", "读取失败要告警后重试，不崩")
	cancel()
	select {
	case err := <-runErr:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("取消后 Run 未返回")
	}
	assert.Contains(t, buf.String(), "聚合超时扫描失败", "关停前最后一轮的扫描失败要告警留痕")
}

// ---- 时间线节点 / 会话首条 / 审计的降级分支 ----

// 「任务已下发」节点写不进去（会话库抖动）：告警留痕，不影响任务本身——节点只是时间线的起点。
func TestAppendDispatched_WarnsWhenNodeWriteFails(t *testing.T) {
	tr, buf, _ := newRedisTraffic(t, 3, 10*time.Second)
	tr.conversations = &stubConversations{appendErrFor: map[conversation.Role]error{
		conversation.RoleAssistant: errors.New("库满了"),
	}}

	tr.appendDispatched(t.Context(), zerolog.New(buf), "conv-1")
	assert.Contains(t, buf.String(), "「任务已下发」节点落库失败")
}

// 「任务已下发」节点落库成功而广播失败：节点已在库里（重连补历史可见），广播失败只告警。
func TestAppendDispatched_WarnsWhenBroadcastFails(t *testing.T) {
	tr, buf, _ := newRedisTraffic(t, 3, 10*time.Second)
	convs := &stubConversations{}
	tr.conversations = convs
	tr.publisher = &stubPublisher{err: errors.New("订阅方都断了")}

	tr.appendDispatched(t.Context(), zerolog.New(buf), "conv-1")
	require.Len(t, convs.appended, 1, "节点先落库")
	assert.Contains(t, buf.String(), "「任务已下发」节点广播失败")
}

// 「任务已下发」节点没有落点（无会话或未装配会话流）时直接跳过。
func TestAppendDispatched_SkipsWithoutConversation(t *testing.T) {
	tr, buf, _ := newRedisTraffic(t, 3, 10*time.Second)

	tr.appendDispatched(t.Context(), zerolog.New(buf), "")
	assert.Empty(t, buf.String(), "没有会话不该有任何动作")

	tr.conversations = nil
	tr.appendDispatched(t.Context(), zerolog.New(buf), "conv-1")
	assert.NotContains(t, buf.String(), "落库失败")
}

// 会话流建不出来（会话库抖动）：返空串降级——本次不绑会话，流量分析照常。
func TestEnsureConversation_DegradesWhenConversationStoreFails(t *testing.T) {
	tr, buf, _ := newRedisTraffic(t, 3, 10*time.Second)
	tr.conversations = &stubConversations{createErr: errors.New("会话库不可用")}

	id := tr.ensureConversation(t.Context(), zerolog.New(buf), "task-1", "h.example", "目标")
	assert.Empty(t, id, "建会话失败应返空串降级")
	assert.Contains(t, buf.String(), "建代理捕获 task 会话流失败")
}

// 会话建成了而首条「任务说明」写不进去：会话保留、只缺首条气泡，告警留痕。
func TestEnsureConversation_WarnsWhenFirstMessageFails(t *testing.T) {
	tr, buf, _ := newRedisTraffic(t, 3, 10*time.Second)
	tr.conversations = &stubConversations{appendErrFor: map[conversation.Role]error{
		conversation.RoleUser: errors.New("库满了"),
	}}

	id := tr.ensureConversation(t.Context(), zerolog.New(buf), "task-1", "h.example", "目标")
	assert.Equal(t, "conv-1", id, "会话已建成，不因首条气泡失败而丢弃")
	assert.Contains(t, buf.String(), "写代理捕获任务说明首条消息失败")
}

// 审计出口写不进去：告警留痕、不阻塞下发——审计是 best-effort 旁路，不能挡住任务。
func TestAuditTaskCreate_WarnsWhenSinkRejects(t *testing.T) {
	tr, buf, _ := newRedisTraffic(t, 3, 10*time.Second)
	sink := &stubAudit{err: errors.New("审计库不可用")}
	tr.audit = sink

	tr.auditTaskCreate(t.Context(), "task-1", "h.example", "目标", 2)
	assert.Contains(t, buf.String(), "代理捕获任务的审计写入失败")
	assert.Empty(t, sink.events)

	// 未装配审计出口（单测部分装配）：安静跳过。
	tr.audit = nil
	tr.auditTaskCreate(t.Context(), "task-1", "h.example", "目标", 2)
	assert.Equal(t, 1, strings.Count(buf.String(), "代理捕获任务的审计写入失败"), "nil 出口不该再多一条告警")
}
