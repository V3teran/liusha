package llminvocation

import (
	"bytes"
	"context"
	"fmt"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/constants"
	"github.com/V3teran/liusha/internal/logx"
)

// Store 封装 llm_invocation 表的持久化操作：调用记录的写入与按筛选的查询。
//
// 写入采用 channel + 后台 worker 批量 INSERT 模式（性能优化）：
//   - Append 把 Invocation 推到 buffered channel 立即返回，Generate 路径 0 阻塞
//   - 后台 worker 累积 batchSize=100 行或 flushInterval=1s 触发一次批量 INSERT
//   - Close() 优雅关闭：停 worker + 清空剩余 buffer + 最后一次 flush
//
// 设计取舍：
//   - Append 只回报入队结果，不回传 id（异步路径无 RETURNING）。
//   - 进程崩溃可能丢 buffer 内未 flush 的行（最差 100 行 / 1s）；这是行为日志非交易，可接受。
//   - 读到最新记录的场景（查询前要看到缓冲里的行）调用方需先调 Flush() 同步等待。
type Store struct {
	pool          *pgxpool.Pool
	ch            chan Invocation
	flushReq      chan chan struct{} // Flush() 请求 worker 立即落库；worker 处理完向回传的 chan 发信号
	closed        chan struct{}
	wg            sync.WaitGroup
	log           zerolog.Logger
	batchSize     int
	flushInterval time.Duration
	insertTimeout time.Duration
}

// 批量写入参数：缓冲满则丢一行并告警；累积 batchSize 行或每 flushInterval 写一次。
// 写入机制的内部参数，不是部署方需要决定的事。
const (
	bufferSize    = 1024
	batchSize     = 100
	flushInterval = time.Second
	insertTimeout = constants.DBQueryTimeout
)

// NewStore 构造 Store 并启动后台批量写入。进程退出前必须调用 Close() 排空缓冲，否则丢失最近写入。
func NewStore(pool *pgxpool.Pool) *Store {
	s := &Store{
		pool:          pool,
		ch:            make(chan Invocation, bufferSize),
		flushReq:      make(chan chan struct{}),
		closed:        make(chan struct{}),
		log:           logx.New("llminvocation.store"),
		batchSize:     batchSize,
		flushInterval: flushInterval,
		insertTimeout: insertTimeout,
	}
	s.wg.Add(1)
	go s.run()
	return s
}

// Append 把 Invocation 推到内部 channel，异步落库，不回传 id；channel 满则丢这一行并
// 告警。入队不看调用方的 ctx：这里记的常常正是一次超时或被取消的调用，它的 ctx 到这里
// 时已经结束——入队若随它一起放弃，丢掉的偏偏是失败现场。
func (s *Store) Append(c Invocation) {
	c = storable(c)
	select {
	case s.ch <- c:
	default:
		// channel 满（>1024 条）→ 丢这条，说明 LLM 调用速率超 worker batch 写盘吞吐。
		s.log.Warn().
			Str("provider", c.Provider).Str("model", c.Model).Str("role", c.Role).
			Msg("llm_invocation buffer 满，丢弃一条审计记录")
	}
}

// Flush 请求 worker 立即落库当前 batch 并等其确认；测试与要求最新口径的查询前用。
//
// 请求-确认语义：向 worker 发一个「立即 flush」信号 + 回传 chan，worker 处理到这条信号
// 时立即落库当前 batch 再关闭回传 chan，Flush 一收到就返回。不盲等 flushInterval：查询
// 前调用时 channel 通常为空，几乎零延迟（一次 channel round-trip）。
func (s *Store) Flush(ctx context.Context) error {
	// 先判 ctx：已取消时「发出请求」与「ctx.Done」两个 select 分支可能同时就绪，
	// Go 随机选择，会时而照常 flush 返回 nil，违背「取消即返回 ctx.Err()」的契约。
	if err := ctx.Err(); err != nil {
		return err
	}
	done := make(chan struct{})
	select {
	case s.flushReq <- done:
	case <-s.closed:
		return nil // worker 已停（Close 中），无需再等
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close 停止 worker 并 flush 剩余 buffer。幂等。
func (s *Store) Close() error {
	select {
	case <-s.closed:
		return nil
	default:
		close(s.closed)
	}
	s.wg.Wait()
	return nil
}

// run 是后台 worker：一轮一轮地消费，直到收到 closed 并排空。
//
// 一轮 panic 之后开新一轮接着消费。审计是旁路，既不该因一条脏数据拖垮进程，也不该因它从此
// 停摆：此前 panic 后只记日志、协程退出，没有人重启——之后每次查询前的 Flush 都等不到确认、
// 挂到调用方超时，缓冲填满后记录全部丢弃，直到进程重启。panic 那一轮攒下、还没落库的记录
// 随之丢弃（已经出队，追不回来），最坏情况是一条脏数据丢一轮。
func (s *Store) run() {
	defer s.wg.Done()
	for s.consume() {
	}
}

// consume 是批写循环的一轮：累积 batch 满 / 定时 flush，收到 closed 则排空后返回 false。
// 循环体 panic 时记下现场、放行正等着确认的调用方，返回 true 让 run 再开一轮。
func (s *Store) consume() (keepRunning bool) {
	defer func() {
		if r := recover(); r != nil {
			s.log.Error().Interface("panic", r).Bytes("stack", debug.Stack()).
				Msg("llm_invocation 批写循环 panic：丢弃本轮未落库的记录，开新一轮继续")
			keepRunning = true
		}
	}()

	ticker := time.NewTicker(s.flushInterval)
	defer ticker.Stop()

	batch := make([]Invocation, 0, s.batchSize)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		// 用独立 ctx：caller 路径 ctx 取消不应阻断埋点。
		ctx, cancel := context.WithTimeout(context.Background(), s.insertTimeout)
		defer cancel()
		if err := s.copyFromBatch(ctx, batch); err != nil {
			// 成批写入一行出错整批作废：逐行重写，只丢真正写不进去的行（如任务已删除撞外键）
			s.log.Warn().Err(err).Int("rows", len(batch)).Msg("模型调用记录批量写入失败，逐行重写")
			s.insertEach(ctx, batch)
		}
		batch = batch[:0]
	}

	// drainAndFlush 非阻塞收走 channel 里已入队的行（Append 是 fire-and-forget，
	// 此刻 channel 里的都是「已提交」的行）后落库一次；Flush()/closed 分支共用。
	// done 是等着确认的 Flush 调用方：不论这一轮成不成都要关——panic 时那批记录已丢弃，
	// 让调用方等到自己的 ctx 到期只会把一次查询拖满预算。
	drainAndFlush := func(done chan<- struct{}) {
		defer func() {
			if done != nil {
				close(done)
			}
		}()
		for {
			select {
			case c := <-s.ch:
				batch = append(batch, c)
			default:
				flush()
				return
			}
		}
	}

	for {
		select {
		case c := <-s.ch:
			batch = append(batch, c)
			if len(batch) >= s.batchSize {
				flush()
			}
		case <-ticker.C:
			flush()
		case done := <-s.flushReq:
			// Flush() 请求：立即落库当前 batch，再关 done 通知调用方——
			// 不再靠盲等 flushInterval（那曾让每次查询前白等 1.1s）。
			drainAndFlush(done)
		case <-s.closed:
			drainAndFlush(nil)
			return false
		}
	}
}

// storable 把一条记录规范成库能收的形态：空载荷补成空数组 / 空对象；text 列去掉 NUL 字节，
// jsonb 列把 \u0000 换成替换字符——工具结果里的二进制输出常带 NUL，库拒收它会让整条记录、
// 成批写入时连同整批一起写不进去。
func storable(c Invocation) Invocation {
	if len(c.Messages) == 0 {
		c.Messages = []byte("[]")
	}
	if len(c.Result) == 0 {
		c.Result = []byte("{}")
	}
	c.Messages, c.Result = jsonWithoutNUL(c.Messages), jsonWithoutNUL(c.Result)
	for _, f := range []*string{&c.Provider, &c.Model, &c.FinishReason, &c.Error, &c.ErrorKind, &c.Role} {
		*f = strings.ReplaceAll(*f, "\x00", "")
	}
	return c
}

// jsonWithoutNUL 把 JSON 文本里的 \u0000 转义换成 \ufffd。按转义逐个扫描：\\u0000 是字面的
// 反斜杠加 u0000，不是 NUL，原样保留。没有 NUL 时原样返回（不复制）。
func jsonWithoutNUL(b []byte) []byte {
	if !bytes.Contains(b, []byte(`\u0000`)) {
		return b
	}
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); i++ {
		if b[i] != '\\' || i+1 >= len(b) {
			out = append(out, b[i])
			continue
		}
		if b[i+1] == 'u' && i+6 <= len(b) && string(b[i+2:i+6]) == "0000" {
			out = append(out, `\ufffd`...)
			i += 5
			continue
		}
		out = append(out, b[i], b[i+1]) // 其余转义成对照抄（含 \\）
		i++
	}
	return out
}

// insertEach 逐行写入一批记录（批量写入失败后的退路）：写不进去的行记日志后丢弃，不连累其余行。
func (s *Store) insertEach(ctx context.Context, batch []Invocation) {
	for _, c := range batch {
		if err := s.copyFromBatch(ctx, []Invocation{c}); err != nil {
			s.log.Warn().Err(err).Str("role", c.Role).Str("model", c.Model).Msg("丢弃一条写不进去的模型调用记录")
		}
	}
}

// copyFromBatch 用 pgx CopyFrom 批量写入；比逐行 INSERT 快 10-100x。
func (s *Store) copyFromBatch(ctx context.Context, batch []Invocation) error {
	rows := make([][]any, len(batch))
	for i, c := range batch {
		rows[i] = []any{
			c.AgentRunID, c.TaskID, c.ConversationID,
			c.Provider, c.Model,
			c.InTokens, c.OutTokens, c.CachedTokens,
			c.LatencyMs,
			c.FinishReason, c.Error, c.ErrorKind, c.Role,
			c.Messages, c.Result,
		}
	}
	_, err := s.pool.CopyFrom(
		ctx,
		pgx.Identifier{"llm_invocation"},
		[]string{
			"agent_run_id", "task_id", "conversation_id",
			"provider", "model",
			"in_tokens", "out_tokens", "cached_tokens",
			"latency_ms",
			"finish_reason", "error_message", "error_kind", "role",
			"messages", "result",
		},
		pgx.CopyFromRows(rows),
	)
	if err != nil {
		return fmt.Errorf("copyFrom llm_invocation: %w", err)
	}
	return nil
}

// maxListLimit 是列表单页硬上限——防无界查询（无论调用方传多大 limit，都不超它）。
const maxListLimit = 1000

// defaultListLimit 是列表的默认页大小；Limit 没给时用它。
const defaultListLimit = 200

// ListFilter 是列表、计数、合计、分面共用的筛选条件（零值 = 不筛，等价于全量）。
//
// 关键：列表与统计吃同一份筛选，否则筛选后"明细 3 条、合计仍是全量"会互相打脸。
type ListFilter struct {
	// TaskID 限定任务：智能体运行里属于它的调用（调用自己记下的 task_id）。对话里直接发起的调用
	// （问答、意图分类、标题生成）不属于任务，不在内——与任务用量合计（GET /tasks/:id/usage）
	// 同一口径，任务详情上的调用次数与按任务筛出的条数对得上。
	TaskID string
	// ConversationID 限定对话：这个对话里的全部调用——对话里直接发起的，和它的任务的智能体运行
	// 产生的（调用所属的对话见 invocationConversation）。
	ConversationID string
	Role           string     // 精确匹配调用者角色；空 = 不筛
	Model          string     // 精确匹配模型名；空 = 不筛
	OnlyErr        bool       // true = 只看失败调用（见 FailedPredicate：有错误、且不是调用方主动取消）
	Start          *time.Time // created_at >= Start；nil = 不限
	End            *time.Time // created_at <= End；nil = 不限
	Search         string     // 全局搜索：匹配 task_id/conversation_id/assignment_id；空 = 不筛
	Limit          int        // 本页上限；<=0 或超 maxListLimit 收敛到 maxListLimit
	Offset         int        // 本页起点（offset 分页——对齐流量/漏洞模块的总数+跳页体验）
}

// where 把筛选拼成 SQL 条件与参数（列名带 li. 前缀，供带归属联表的查询使用）。
//
// 范围条件直接写在 llm_invocation 自己的列上（task_id、conversation_id 都有索引），不经归属
// 联表的派生列——照派生列筛要先把全表的行连出来。无条件时返回 TRUE（全量）。
func (f ListFilter) where() (conds []string, args []any) {
	add := func(cond string, val any) {
		args = append(args, val)
		conds = append(conds, fmt.Sprintf(cond, len(args)))
	}
	if f.TaskID != "" {
		add("li.task_id = $%d::uuid", f.TaskID)
	}
	if f.ConversationID != "" {
		// 与 invocationConversation 同一归属口径：自己记下的对话优先，否则是所属任务的对话
		add("(li.conversation_id = $%d::uuid OR (li.conversation_id IS NULL AND li.task_id IN "+
			"(SELECT task_id FROM conversation WHERE id = $%[1]d::uuid)))", f.ConversationID)
	}
	if f.Search != "" {
		// 搜索：匹配 task_id/conversation_id/assignment_id（对话与批次按 invocationJoins 的归属口径）
		add("(li.task_id::text = $%d OR "+invocationConversation+"::text = $%[1]d OR t.assignment_id::text = $%[1]d)", f.Search)
	}
	if f.Role != "" {
		add("li.role = $%d", f.Role)
	}
	if f.Model != "" {
		add("li.model = $%d", f.Model)
	}
	if f.OnlyErr {
		conds = append(conds, FailedPredicate("li."))
	}
	if f.Start != nil {
		add("li.created_at >= $%d", *f.Start)
	}
	if f.End != nil {
		add("li.created_at <= $%d", *f.End)
	}
	if len(conds) == 0 {
		conds = append(conds, "TRUE") // 无条件时返回所有数据
	}
	return conds, args
}

// limitOrDefault 收敛分页上限，防无界查询。
func (f ListFilter) limitOrDefault() int {
	if f.Limit <= 0 {
		return defaultListLimit
	}
	if f.Limit > maxListLimit {
		return maxListLimit
	}
	return f.Limit
}

// invocationJoins 是全部查询共用的归属联表：
//   - tc：任务的对话（智能体运行的调用经 task_id 找对话；一个任务至多一个对话）
//   - cc：调用自己记下的对话（对话里直接发起的调用：问答、意图分类、标题生成）
//   - t / a：归属任务与批次——调用自己的任务，没有时取所在对话的任务（来源据此定标签页）
const invocationJoins = `
	LEFT JOIN conversation tc ON tc.task_id = li.task_id
	LEFT JOIN conversation cc ON cc.id = li.conversation_id
	LEFT JOIN task t ON t.id = COALESCE(li.task_id, cc.task_id)
	LEFT JOIN assignment a ON a.id = t.assignment_id`

// invocationConversation 是调用所属对话的表达式：自己记下的对话优先，否则是任务的对话。
const invocationConversation = "COALESCE(cc.id, tc.id)"

// listSelect 是列表查询的列序与 JOIN：业务键（conversation/assignment）经 invocationJoins 派生。
// 新增列时同步改 scanListRow。
const listSelect = `
	SELECT li.id, li.agent_run_id, li.task_id::text,
	       li.provider, li.model,
	       li.in_tokens, li.out_tokens, li.cached_tokens,
	       li.latency_ms,
	       li.finish_reason, li.error_message, li.error_kind, li.role,
	       li.created_at,
	       ` + invocationConversation + `::text AS conversation_id,
	       t.assignment_id::text AS assignment_id
	FROM llm_invocation li` + invocationJoins

// scanListRow 是 listSelect 列序的统一反序列化点。
func scanListRow(rows pgx.Rows, v *Invocation) error {
	var tid, cid, aid *string
	if err := rows.Scan(
		&v.ID, &v.AgentRunID, &tid,
		&v.Provider, &v.Model,
		&v.InTokens, &v.OutTokens, &v.CachedTokens,
		&v.LatencyMs,
		&v.FinishReason, &v.Error, &v.ErrorKind, &v.Role,
		&v.CreatedAt,
		&cid, &aid,
	); err != nil {
		return err
	}
	v.TaskID = tid
	v.ConversationID = cid
	v.AssignmentID = aid
	return nil
}

// ListAll 按筛选列出调用，offset 分页。
//
// 用 id 而非 created_at 排序：批量 worker 同一 flush 内的行 created_at 几乎相同（写入时刻，
// 非调用时刻），排序不稳定；bigserial id 在同一批 CopyFrom 内严格单调，才是可靠的排序键。
// 调用方有责任先 Flush() 等异步 buffer commit，否则可能缺最近 0-1s 的记录。
//
// 列表不选 messages/result（大字段，详情另走 GetDetailByID 按需拉）：审计表要能一眼看出
// 一次调用属于哪个任务、用了什么模型、成败如何；「这次调用干了什么」点开详情才看。
func (s *Store) ListAll(ctx context.Context, f ListFilter) ([]Invocation, error) {
	conds, args := f.where()
	args = append(args, f.limitOrDefault(), f.Offset)
	q := fmt.Sprintf(listSelect+`
		WHERE %[1]s
		ORDER BY li.id DESC
		LIMIT $%[2]d OFFSET $%[3]d`,
		strings.Join(conds, " AND "), len(args)-1, len(args))
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list llm_invocation: %w", err)
	}
	defer rows.Close()

	var out []Invocation
	for rows.Next() {
		var v Invocation
		if err := scanListRow(rows, &v); err != nil {
			return nil, fmt.Errorf("scan llm_invocation: %w", err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// GetDetailByID 通过 ID 直接获取详情（不需要 task_id），用于全局搜索后点击详情。
// 包含 messages/result 大字段，以及 JOIN 获取的 conversation_id/assignment_id。
func (s *Store) GetDetailByID(ctx context.Context, id int64) (Invocation, error) {
	var v Invocation
	var tid, cid, aid *string
	err := s.pool.QueryRow(ctx, `
		SELECT li.id, li.agent_run_id, li.task_id::text,
		       li.provider, li.model,
		       li.in_tokens, li.out_tokens, li.cached_tokens,
		       li.latency_ms,
		       li.finish_reason, li.error_message, li.error_kind, li.role,
		       li.messages, li.result, li.created_at,
		       `+invocationConversation+`::text AS conversation_id,
		       t.assignment_id::text AS assignment_id,
		       COALESCE(a.source, '')
		FROM llm_invocation li`+invocationJoins+`
		WHERE li.id=$1`, id).Scan(
		&v.ID, &v.AgentRunID, &tid,
		&v.Provider, &v.Model,
		&v.InTokens, &v.OutTokens, &v.CachedTokens,
		&v.LatencyMs,
		&v.FinishReason, &v.Error, &v.ErrorKind, &v.Role,
		&v.Messages, &v.Result, &v.CreatedAt,
		&cid, &aid, &v.Source,
	)
	if err != nil {
		return Invocation{}, fmt.Errorf("get llm_invocation detail %d: %w", id, err)
	}
	v.TaskID = tid
	v.ConversationID = cid
	v.AssignmentID = aid
	return v, nil
}

// Aggregate 是一组调用的用量合计。
// 权威口径：框架层埋点（framework/llm.InstrumentProvider）对每次 Provider 调用（含纯
// tool_call、含失败）都落一行，故此合计覆盖全部调用，不受"无文字推理不发 SSE 事件"影响。
type Aggregate struct {
	Calls        int   // 调用次数
	InTokens     int64 // 输入 token 合计
	OutTokens    int64 // 输出 token 合计
	CachedTokens int64 // 命中缓存的 token 合计
	LatencyMs    int64 // LLM 调用耗时合计（ms）
}

// AggregateAll 合计整个筛选结果集的用量，与翻页无关（Limit/Offset 不参与）。无匹配记录时
// 返回零值。调用前应先 Flush() 确保异步 buffer 已落库。任务的用量合计（GET /tasks/:id/usage）
// 以 TaskID 表达，走的是同一个入口。
func (s *Store) AggregateAll(ctx context.Context, f ListFilter) (Aggregate, error) {
	conds, args := f.where()
	q := fmt.Sprintf(`
		SELECT COUNT(*),
		       COALESCE(SUM(li.in_tokens),0), COALESCE(SUM(li.out_tokens),0),
		       COALESCE(SUM(li.cached_tokens),0),
		       COALESCE(SUM(li.latency_ms),0)
		FROM llm_invocation li`+invocationJoins+`
		WHERE %s`, strings.Join(conds, " AND "))
	var a Aggregate
	err := s.pool.QueryRow(ctx, q, args...).
		Scan(&a.Calls, &a.InTokens, &a.OutTokens, &a.CachedTokens, &a.LatencyMs)
	if err != nil {
		return Aggregate{}, fmt.Errorf("aggregate llm_invocation: %w", err)
	}
	return a, nil
}

// RoleAggregate 是某一个调用方角色名下的用量合计（口径同 Aggregate）。
type RoleAggregate struct {
	Role string
	Aggregate
}

// AggregateByRole 按调用方角色分组合计筛选结果集的用量（任务详情的「智能体调用情况」），调用多的排前。
// 无匹配记录时返回空表。各分组的和等于 AggregateAll：同一份筛选、同一批记录。
func (s *Store) AggregateByRole(ctx context.Context, f ListFilter) ([]RoleAggregate, error) {
	conds, args := f.where()
	q := fmt.Sprintf(`
		SELECT COALESCE(li.role, ''), COUNT(*),
		       COALESCE(SUM(li.in_tokens),0), COALESCE(SUM(li.out_tokens),0),
		       COALESCE(SUM(li.cached_tokens),0),
		       COALESCE(SUM(li.latency_ms),0)
		FROM llm_invocation li`+invocationJoins+`
		WHERE %s
		GROUP BY li.role
		ORDER BY COUNT(*) DESC, li.role`, strings.Join(conds, " AND "))
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("aggregate llm_invocation by role: %w", err)
	}
	defer rows.Close()
	var out []RoleAggregate
	for rows.Next() {
		var r RoleAggregate
		if err := rows.Scan(&r.Role, &r.Calls, &r.InTokens, &r.OutTokens, &r.CachedTokens, &r.LatencyMs); err != nil {
			return nil, fmt.Errorf("scan llm_invocation aggregate by role: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// CountAll 返回匹配筛选的总行数（不含 limit/offset），供前端算总页数。
func (s *Store) CountAll(ctx context.Context, f ListFilter) (int, error) {
	conds, args := f.where()
	q := fmt.Sprintf(`
		SELECT COUNT(*)
		FROM llm_invocation li`+invocationJoins+`
		WHERE %s`, strings.Join(conds, " AND "))
	var total int
	if err := s.pool.QueryRow(ctx, q, args...).Scan(&total); err != nil {
		return 0, fmt.Errorf("count llm_invocation: %w", err)
	}
	return total, nil
}

// Facets 是角色 / 模型筛选的选项。
type Facets struct {
	Roles  []string
	Models []string
}

// Facets 取角色与模型的可选值：来自整个筛选结果集（不是当前页），每个维度不受自身筛选
// 影响——选中一个模型后其余模型仍可选；其它筛选（范围、搜索、仅错误、时间）照常收窄。
func (s *Store) Facets(ctx context.Context, f ListFilter) (Facets, error) {
	roleFilter, modelFilter := f, f
	roleFilter.Role, modelFilter.Model = "", ""
	roles, err := s.distinct(ctx, "li.role", roleFilter)
	if err != nil {
		return Facets{}, err
	}
	models, err := s.distinct(ctx, "li.model", modelFilter)
	if err != nil {
		return Facets{}, err
	}
	return Facets{Roles: roles, Models: models}, nil
}

// distinct 取筛选结果集里某列的非空去重值（升序）。col 只取自本包常量，不来自输入。
func (s *Store) distinct(ctx context.Context, col string, f ListFilter) ([]string, error) {
	conds, args := f.where()
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT DISTINCT %[1]s FROM llm_invocation li`+invocationJoins+`
		WHERE %[2]s AND %[1]s <> ''
		ORDER BY 1`, col, strings.Join(conds, " AND ")), args...)
	if err != nil {
		return nil, fmt.Errorf("distinct %s: %w", col, err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("scan %s: %w", col, err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// RetentionBatch 是留存清理的单批行数（DeleteOlderThan 每次至多删这么多）。
const RetentionBatch = 5000

// DeleteOlderThan 删除 created_at 早于 cutoff 的调用记录，单批至多 RetentionBatch 行，返回
// 删除行数。批删而非一次删完：记录含完整 prompt/response（单行 ~26KB），首次开启留存时
// 可能几十万行，一条 DELETE 会长时间持锁；调用方循环调到返回 0。删除前调用方应先
// Flush()，保证 buffer 内的新记录不被误删窗口漏算。
func (s *Store) DeleteOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM llm_invocation
		WHERE id IN (SELECT id FROM llm_invocation WHERE created_at < $1 LIMIT $2)`,
		cutoff, RetentionBatch)
	if err != nil {
		return 0, fmt.Errorf("delete llm_invocation older than %s: %w", cutoff.Format(time.RFC3339), err)
	}
	return tag.RowsAffected(), nil
}
