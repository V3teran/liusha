package toolinvocation

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/V3teran/liusha/internal/constants"
)

// maxOutputBytes 是一次调用的输出至多留存的字节数。它保证记录写得进去：Postgres 一个字段至多
// 1 GB，超过就整条写不进，连「这次调用为什么失败」也一起丢了。正常的输出远小于它（命令的两个流
// 在沙盒的响应里各至多 64 MiB，一个网页至多几 MB），碰到它的是出了毛病的工具，截掉末尾、留下开头。
// var 便于单测注入小值。
var maxOutputBytes = 256 << 20

// insertTimeout 是单条写入的时间上限：审计是尽力而为，数据库迟迟不响应时不能把调用方
// （工具执行的收尾）拖住。
const insertTimeout = constants.DBQueryTimeout

// Store 封装 tool_invocation 表的所有持久化操作。
type Store struct {
	pool *pgxpool.Pool
}

// NewStore 用 pgxpool 构造 Store。
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// Append 单条插入。args 为 nil 时落空 jsonb。Output 照常传完整输出：超过留存上限的部分不存，
// 没存的字节数记在 output_truncated_bytes 里。输出按内容只存一份（tool_output）：同样的内容
// 已经存过，这次调用就指向那一份。
//
// 写入不随 ctx 的取消而作废：调用方传进来的常是工具自己的 ctx，工具超时或被取消时它
// 已经结束，拿它写库必然失败——丢掉的偏偏是「这次工具调用为什么失败」。ctx 在这里只
// 用来传递取值，写入本身另有时间上限。
func (s *Store) Append(ctx context.Context, v Invocation) (int64, error) {
	if v.TaskID == "" {
		return 0, fmt.Errorf("tool_invocation: TaskID 必填")
	}
	if v.ToolName == "" {
		return 0, fmt.Errorf("tool_invocation: ToolName 必填")
	}
	args := v.Args
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}

	output, truncated := keepOutput(v.Output)
	digest := sha256.Sum256([]byte(output))

	var errMsg any
	if v.ErrorMessage != "" {
		errMsg = sanitizeUTF8(v.ErrorMessage)
	}
	var actionID any
	if v.ActionID != "" {
		actionID = v.ActionID
	}
	// 不属于任何一轮运行的调用（群里被点名后的回应轮）没有 run：落 NULL，不编一个。
	var runID any
	if v.AgentRunID != "" {
		runID = v.AgentRunID
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), insertTimeout)
	defer cancel()

	// 引用已经存过的内容时把那一行锁到写完（DO UPDATE 的作用只是上锁）：清理没人引用的内容跳过被锁
	// 住的行（DeleteOrphanOutputs）。清理先锁住、删掉了的，这里的插入等它提交后重新插入一份。
	var id int64
	err := s.pool.QueryRow(ctx, `
		WITH o AS (
			INSERT INTO tool_output (digest, content, chars) VALUES ($7, $8, $9)
			ON CONFLICT (digest) DO UPDATE SET digest = EXCLUDED.digest
			RETURNING digest)
		INSERT INTO tool_invocation
			(agent_run_id, task_id, role, tool_name, args,
			 output_size, output_digest, output_truncated_bytes, duration_ms, error_message, action_id)
		SELECT $1::uuid, $2::uuid, $3, $4, $5, $6, o.digest, $10, $11, $12, $13::uuid FROM o
		RETURNING id`,
		runID, v.TaskID, v.Role, v.ToolName, args, v.OutputSize,
		digest[:], output, utf8.RuneCountInString(output), truncated, v.DurationMs, errMsg, actionID,
	).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("append tool_invocation: %w", err)
	}
	return id, nil
}

// keepOutput 把输出收进留存上限：没超过原样（只清洗非法字节）；超过时留开头，返回没有存进来的
// 字节数。清洗会把坏字节换成更长的替换字符，所以先清洗再按字节上限截：留下的一定不超上限，截在
// 字符边界上，没存的按实际留下的长度算。
func keepOutput(s string) (string, int64) {
	clean := sanitizeUTF8(s)
	if len(s) <= maxOutputBytes && len(clean) <= maxOutputBytes {
		return clean, 0
	}
	kept := truncateUTF8(clean, maxOutputBytes)
	return kept, int64(max(len(s)-len(kept), 0))
}

// Scope 是读得到哪些调用记录：一个任务里、这几个工具的。Tools 为 nil 时不限工具。
type Scope struct {
	TaskID string
	Tools  []string
}

// Read 取一次调用的输出，offset 起至多 limit 个字符（0 = 不限）。返回这段文本、全文的字符数、
// 这次调用的工具名与参数摘要，以及有没有被留存上限截掉。调用不存在或不在 scope 内时返回 ErrNotFound。
//
// 切段在数据库里做：完整输出可以很大，每读一段都把它整份取回来再切，传的是全文、等的是全文。
func (s *Store) Read(ctx context.Context, scope Scope, id int64, offset, limit int) (OutputSlice, error) {
	// 位置与长度在 SQL 里是 int4：给了比它还大的（调用方照着全文长度判定越界），按最大的合法值算，
	// 读回来是空的，不因为参数放不下而报错。
	const maxPos = math.MaxInt32 - 1
	if offset < 0 {
		offset = 0
	} else if offset > maxPos {
		offset = maxPos
	}
	if limit <= 0 || limit > maxPos {
		limit = maxPos // 「不限」在 SQL 里没有：给一个取不到的数，按实际长度截止
	}
	var (
		name    string
		args    []byte
		text    string
		total   int
		truncat int64
	)
	// SUBSTRING 有按正则取子串的重载：位置与长度标明是整数，才走按位置取的那一个。
	err := s.pool.QueryRow(ctx, `
		SELECT i.tool_name, i.args, o.chars, SUBSTRING(o.content FROM $3::int4 FOR $4::int4), i.output_truncated_bytes
		  FROM tool_invocation i JOIN tool_output o ON o.digest = i.output_digest
		 WHERE i.id=$1 AND i.task_id=$2::uuid AND ($5::text[] IS NULL OR i.tool_name = ANY($5))`,
		id, scope.TaskID, offset+1, limit, scope.Tools).
		Scan(&name, &args, &total, &text, &truncat)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return OutputSlice{}, ErrNotFound
		}
		return OutputSlice{}, fmt.Errorf("read tool_invocation %d: %w", id, err)
	}
	return OutputSlice{
		Tool: name, ArgsBrief: ArgsBrief(args), Text: text, Offset: offset,
		End: offset + utf8.RuneCountInString(text), Total: total, Truncated: truncat > 0,
	}, nil
}

// OutputSlice 是一次调用输出的一段。
type OutputSlice struct {
	Tool      string // 这次调用的工具名
	ArgsBrief string // 这次调用的参数摘要：读到的内容出自哪里（如一个网址）
	Text      string // 这一段的文本
	Offset    int    // 这一段从全文的第几个字符起
	End       int    // 这一段到全文的第几个字符止（不含）
	Total     int    // 留存下来的全文共多少字符
	Truncated bool   // 输出超过留存上限，全文不完整
}

// ErrNotFound 表示调用不存在，或不在读的范围内（别的任务的、读的一方没有的工具的）。
var ErrNotFound = fmt.Errorf("工具调用不存在")

// Summary 是一次调用在清单里的一行：编号、谁调的、哪个工具、参数、留下了多少内容。
type Summary struct {
	ID          int64
	Role        string
	Tool        string
	ArgsBrief   string // 参数的值拼成的一行
	OutputChars int    // 留存下来的输出共多少字符
}

// ListFilter 是清单的筛选条件，空的不筛。
type ListFilter struct {
	Tool     string // 只列这个工具的调用
	ActionID string // 只列这个动作做的调用
}

// List 列出 scope 内的工具调用，最近的在前，至多 limit 条。只取清单要的字段，不读输出本身（字数随
// 内容存着）。
func (s *Store) List(ctx context.Context, scope Scope, f ListFilter, limit int) ([]Summary, error) {
	if limit <= 0 {
		limit = 100
	}
	var actionID any
	if f.ActionID != "" {
		actionID = f.ActionID
	}
	rows, err := s.pool.Query(ctx, `
		SELECT i.id, COALESCE(i.role, ''), i.tool_name, i.args, o.chars
		  FROM tool_invocation i JOIN tool_output o ON o.digest = i.output_digest
		 WHERE i.task_id=$1::uuid AND ($2::text[] IS NULL OR i.tool_name = ANY($2))
		   AND ($3 = '' OR i.tool_name = $3) AND ($4::uuid IS NULL OR i.action_id = $4::uuid)
		 ORDER BY i.id DESC LIMIT $5`, scope.TaskID, scope.Tools, f.Tool, actionID, limit)
	if err != nil {
		return nil, fmt.Errorf("list tool_invocation of task %s: %w", scope.TaskID, err)
	}
	defer rows.Close()
	var out []Summary
	for rows.Next() {
		var (
			sum  Summary
			args []byte
		)
		if err := rows.Scan(&sum.ID, &sum.Role, &sum.Tool, &args, &sum.OutputChars); err != nil {
			return nil, fmt.Errorf("scan tool_invocation list: %w", err)
		}
		sum.ArgsBrief = ArgsBrief(args)
		out = append(out, sum)
	}
	return out, rows.Err()
}

// CountByAction 数一个动作名下记了几次工具调用。动作开始执行时据它知道自己此前执行过（被打断后
// 交还重做），那几次调用留下的输出读得到、不必重做。
func (s *Store) CountByAction(ctx context.Context, taskID, actionID string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `
		SELECT count(*) FROM tool_invocation WHERE task_id=$1::uuid AND action_id=$2::uuid`, taskID, actionID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count tool_invocation of action %s: %w", actionID, err)
	}
	return n, nil
}

// Aggregate 是某 task 下所有工具调用的合计（会话工具耗时总览）。
type Aggregate struct {
	Calls      int   // 工具调用次数
	DurationMs int64 // 工具执行耗时合计（ms）
}

// AggregateByTask 合计某 task 的全部 tool_invocation 用量。task 无记录时返回零值。
func (s *Store) AggregateByTask(ctx context.Context, taskID string) (Aggregate, error) {
	var a Aggregate
	err := s.pool.QueryRow(ctx, `
		SELECT COUNT(*), COALESCE(SUM(duration_ms),0)
		FROM tool_invocation WHERE task_id=$1::uuid`, taskID).
		Scan(&a.Calls, &a.DurationMs)
	if err != nil {
		return Aggregate{}, fmt.Errorf("aggregate tool_invocation by task %s: %w", taskID, err)
	}
	return a, nil
}

// RoleAggregate 是某一个调用方角色名下的工具用量合计。
type RoleAggregate struct {
	Role string
	Aggregate
}

// AggregateByTaskRole 按调用方角色分组合计某 task 的工具用量（任务详情的「智能体调用情况」），调用多的排前。
// task 无记录时返回空表；各分组的和等于 AggregateByTask 的结果。
func (s *Store) AggregateByTaskRole(ctx context.Context, taskID string) ([]RoleAggregate, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT COALESCE(role, ''), COUNT(*), COALESCE(SUM(duration_ms),0)
		FROM tool_invocation WHERE task_id=$1::uuid
		GROUP BY role
		ORDER BY COUNT(*) DESC, role`, taskID)
	if err != nil {
		return nil, fmt.Errorf("aggregate tool_invocation by task and role %s: %w", taskID, err)
	}
	defer rows.Close()
	var out []RoleAggregate
	for rows.Next() {
		var r RoleAggregate
		if err := rows.Scan(&r.Role, &r.Calls, &r.DurationMs); err != nil {
			return nil, fmt.Errorf("scan tool_invocation aggregate by role: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// sanitizeUTF8 把非法 UTF-8 字节序列替换为替换字符（PG text 列要求合法 UTF-8）。
func sanitizeUTF8(s string) string {
	return strings.ToValidUTF8(s, "\uFFFD")
}

// truncateUTF8 按字节上限截断，并退回到字符边界：截在多字节字符中间会留下非法字节。
func truncateUTF8(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	end := max(limit, 0)
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

// RetentionBatch 是留存清理的单批行数（DeleteOlderThan 每次至多删这么多）。
const RetentionBatch = 5000

// DeleteOlderThan 删除 created_at 早于 cutoff 的调用记录，单批至多 RetentionBatch 行，返回
// 删除行数。批删而非一次删完：首次开启留存时存量可能几十万行，一条 DELETE 会长时间持锁；
// 调用方（runner 的统一留存循环）循环调到返回 0。
func (s *Store) DeleteOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM tool_invocation
		WHERE id IN (SELECT id FROM tool_invocation WHERE created_at < $1 LIMIT $2)`,
		cutoff, RetentionBatch)
	if err != nil {
		return 0, fmt.Errorf("delete tool_invocation older than %s: %w", cutoff.Format(time.RFC3339), err)
	}
	return tag.RowsAffected(), nil
}

// DeleteOrphanOutputs 删除没有任何调用引用的输出，单批至多 RetentionBatch 行，返回删除行数；调用方
// 循环调到返回 0。调用记录到期被删、或随任务级联删除之后，它们的输出才会没人引用。
//
// 与 Append 并发：正被引用的那一行锁着（见 Append），跳过。判定「没人引用」用的是语句开始时的快照，
// 判定之后、上锁之前恰好有引用写完的，删除被外键挡下、这一批作废——换一个快照重做一遍，新写的引用
// 就看得见了。
func (s *Store) DeleteOrphanOutputs(ctx context.Context) (int64, error) {
	const attempts = 3
	var err error
	for range attempts {
		var tag pgconn.CommandTag
		tag, err = s.pool.Exec(ctx, `
			DELETE FROM tool_output
			WHERE digest IN (
				SELECT o.digest FROM tool_output o
				 WHERE NOT EXISTS (SELECT 1 FROM tool_invocation i WHERE i.output_digest = o.digest)
				 LIMIT $1 FOR UPDATE SKIP LOCKED)`,
			RetentionBatch)
		if err == nil {
			return tag.RowsAffected(), nil
		}
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != pgerrForeignKeyViolation {
			break
		}
	}
	return 0, fmt.Errorf("delete orphan tool_output: %w", err)
}

// pgerrForeignKeyViolation 是 Postgres 外键约束冲突的错误码。
const pgerrForeignKeyViolation = "23503"
