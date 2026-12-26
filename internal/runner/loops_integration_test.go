//go:build integration

package runner

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/corpus"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/distill"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/llminvocation"
	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/toolinvocation"
	"github.com/V3teran/liusha/internal/traffic"
)

// seedInvocationOwner 建任务与一条 run 作为调用记录的外键归属，返回 (taskID, runID)。
func seedInvocationOwner(t *testing.T, pool *pgxpool.Pool) (string, string) {
	t.Helper()
	ctx := t.Context()
	taskID := uuid.NewString()
	dbtest.SeedTask(t, pool, taskID)
	var runID string
	if err := pool.QueryRow(ctx, "INSERT INTO agent_run (task_id) VALUES ($1::uuid) RETURNING id", taskID).Scan(&runID); err != nil {
		t.Fatalf("seed agent_run: %v", err)
	}
	return taskID, runID
}

// StartRetentionSweep 的启动即扫：到期行不等首个周期（24 小时）就在启动时清掉，
// 永久留存（0 天）的表不动；ctx 取消即退出。
func TestStartRetentionSweep_InitialSweep(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pool := dbtest.NewPgPool(t)
	llm := llminvocation.NewStore(pool)
	tools := toolinvocation.NewStore(pool)
	proxy := traffic.NewProxyStore(pool)
	agent := traffic.NewAgentStore(pool)

	taskID, runID := seedInvocationOwner(t, pool)
	// 到期行（2 天前）与窗口内的行各一条。
	seedTool := func(at time.Time) {
		t.Helper()
		id, err := tools.Append(ctx, toolinvocation.Invocation{AgentRunID: runID,
			TaskID: taskID, ToolName: "command_run", DurationMs: 10})
		if err != nil {
			t.Fatalf("写入: %v", err)
		}
		if _, err := pool.Exec(ctx, "UPDATE tool_invocation SET created_at=$1 WHERE id=$2", at, id); err != nil {
			t.Fatalf("回写时间: %v", err)
		}
	}
	seedTool(time.Now().Add(-48 * time.Hour))
	seedTool(time.Now())

	StartRetentionSweep(ctx, llm, tools, proxy, agent, 30, 1, 0, zerolog.New(io.Discard))
	t.Cleanup(func() { _ = llm.Close() })

	// 启动即扫：到期的被清掉、窗口内的保留。
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM tool_invocation`).Scan(&n); err == nil && n == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM tool_invocation`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("启动即扫应清掉到期行、保留窗口内的 1 行，得 %d", n)
	}
}

// PoolResolver 把沙盒池适配成按名字取沙盒的窄接口：池里的名字给客户端，
// 不在池里的名字报 ErrNotInPool（任务不迁移的判定靠它）。
func TestPoolResolver(t *testing.T) {
	p := sandbox.NewPool(map[string]string{"main": "http://127.0.0.1:1"}, "")
	resolve := PoolResolver(p)
	c, err := resolve("main")
	if err != nil || c == nil {
		t.Fatalf("池里的名字应给客户端: %v", err)
	}
	_, err = resolve("gone")
	if !errors.Is(err, sandbox.ErrNotInPool) {
		t.Fatalf("不在池里应报 ErrNotInPool，得 %v", err)
	}
}

// HandleDistill 消费任务的经验沉淀：沉淀失败时错误透传给队列（按重试策略重试）。
func TestHandleDistill_PropagatesDistillFailure(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	graph := explorationgraph.NewStore(pool)
	lessons := distill.New(nil, graph, task.NewStore(pool), nil, zerolog.New(io.Discard))
	h := &Handler{Lessons: lessons, Logger: zerolog.New(io.Discard)}

	if err := h.HandleDistill(t.Context(), "00000000-0000-0000-0000-000000000000"); err == nil {
		t.Fatal("任务读不到应报错（队列重试）")
	}
}

// adoptionRecorder 把「动作用到了哪条知识」接到知识库：没装配知识库时为 nil（规划者不记），
// 装配了就给 kb.Adopt。
func TestAdoptionRecorder(t *testing.T) {
	if adoptionRecorder(nil) != nil {
		t.Fatal("没装配知识库应为 nil")
	}
	pool := dbtest.NewPgPool(t)
	kb := corpus.NewService(corpus.NewStore(pool), corpus.StaticModels(corpus.Models{}), nil, zerolog.Nop())
	if adoptionRecorder(kb) == nil {
		t.Fatal("装配了知识库应给 kb.Adopt")
	}
}
