//go:build integration

package runner

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/agentrun"
	"github.com/V3teran/liusha/internal/coordinator"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/worker"
)

// staleSandbox 是与主程序协议版本不一致的沙盒（镜像没随主程序重建）：盘点照常应答，只是报告
// 的协议版本不同；旧版沙盒根本不报告，读到 0。
type staleSandbox struct {
	version int
	execs   int
}

func (s *staleSandbox) Inventory(context.Context) (sandbox.Inventory, error) {
	return sandbox.Inventory{ProtocolVersion: s.version}, nil
}

func (s *staleSandbox) Exec(context.Context, sandbox.ExecRequest) (sandbox.ExecResult, error) {
	s.execs++
	return sandbox.ExecResult{}, errors.New("not used")
}

func (s *staleSandbox) Release(context.Context, string, sandbox.ReleaseRequest) (sandbox.ReleaseResult, error) {
	return sandbox.ReleaseResult{}, nil
}

func (s *staleSandbox) Tunnel(context.Context, sandbox.Run, string) (net.Conn, error) {
	return nil, errors.New("not used")
}

// 协议版本错位时任务不开跑，以错误结束并写明怎么处理：协议不一致时命令与释放的语义对不上
// （旧沙盒不认 run 栅栏，被接手的 run 迟到的释放会结束后继的进程），悄悄降级就是放任这个问题。
func TestHandle_SandboxProtocolMismatchFailsTask(t *testing.T) {
	for _, version := range []int{0, sandbox.ProtocolVersion - 1} {
		ctx := context.Background()
		pool := dbtest.NewPgPool(t)
		tasks := task.NewStore(pool)
		runs := agentrun.NewStore(pool)
		tk, err := tasks.Create(ctx, task.NewParams{AssignmentID: dbtest.SeedAssignment(t, pool), Sandbox: "main", Goal: "扫描 http://a.test"})
		if err != nil {
			t.Fatal(err)
		}
		runID, err := runs.Create(ctx, agentrun.NewParams{TaskID: tk.ID})
		if err != nil {
			t.Fatal(err)
		}
		sb := &staleSandbox{version: version}
		h := &Handler{AgentRuns: runs, Tasks: tasks, Heartbeats: NewHeartbeats(), Sandboxes: fixedSandbox(sb), Logger: zerolog.Nop()}
		looped := false
		h.runLoop = func(context.Context, zerolog.Logger, task.Task, string, int64, string, string, sandbox.Client, sandbox.Inventory) (coordinator.Ruling, error) {
			looped = true
			return coordinator.Ruling{}, nil
		}

		err = h.Handle(ctx, worker.Payload{AgentRunID: runID, TaskID: tk.ID, TaskRole: worker.RoleAgent})
		if err == nil || !strings.Contains(err.Error(), "重建沙盒镜像") {
			t.Fatalf("协议版本 %d：应以「需重建沙盒镜像」结束，实际 %v", version, err)
		}
		// 零值是「盘点响应里没有这个字段」的旧沙盒——文案写「未报告」，不写成「沙盒 0」。
		if version == 0 && !strings.Contains(err.Error(), "沙盒 main 没有报告版本，是旧版") {
			t.Fatalf("协议版本 0 应写「沙盒 main 没有报告版本」，实际 %v", err)
		}
		if version != 0 && (strings.Contains(err.Error(), "没有报告") || !strings.Contains(err.Error(), fmt.Sprintf("沙盒 main 是第 %d 版", version))) {
			t.Fatalf("协议版本 %d 是真实版本号，应写明是第几版：%v", version, err)
		}
		if looped {
			t.Fatalf("协议版本 %d：认知循环不应开跑", version)
		}
		got, err := tasks.GetByID(ctx, tk.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != task.StatusAborted {
			t.Fatalf("协议版本 %d：任务应以错误结束，实际 %s", version, got.Status)
		}
		run, err := runs.GetByID(ctx, runID)
		if err != nil {
			t.Fatal(err)
		}
		if run.Status != agentrun.StatusError {
			t.Fatalf("协议版本 %d：run 应落 error，实际 %s", version, run.Status)
		}
	}
}
