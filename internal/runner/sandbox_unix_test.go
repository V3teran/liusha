//go:build !windows

// 进程探测用 POSIX 信号；Windows 上按任务结束进程的语义由沙盒服务端的测试覆盖。

package runner

import (
	"bytes"
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/sandbox/server"
)

// newSandbox 起一个真实的沙盒服务，返回它的客户端。
func newSandbox(t *testing.T) sandbox.Client {
	t.Helper()
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	srv := server.New(server.Config{Token: "tok", WorkspaceDir: t.TempDir(), Shell: shell})
	ts := httptest.NewServer(srv.Handler())
	// 先关服务再放临时目录：文件接口的工作区根句柄开着时，Windows 上删不掉那个目录
	t.Cleanup(func() { _ = srv.Close() })
	t.Cleanup(ts.Close)
	client := sandbox.NewClient(ts.URL, "tok")
	return client
}

// spawnBackground 以 run 的名义在沙盒里起一个后台进程，返回它的 pid；沙盒拒绝时返回错误。
func spawnBackground(t *testing.T, client sandbox.Client, run sandbox.ReleaseRequest) (int, error) {
	t.Helper()
	res, err := client.Exec(context.Background(), sandbox.ExecRequest{
		AssignmentID: run.AssignmentID, TaskID: "task-1", AgentRunID: run.AgentRunID, RunSeq: run.RunSeq,
		Command: `sleep 300 >/dev/null 2>&1 & echo $!`, TimeoutSeconds: 10,
	})
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(res.Stdout))
	if err != nil {
		t.Fatalf("解析 pid: %q", res.Stdout)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	return pid, nil
}

// awaitGone 等进程结束，超时即测试失败。
func awaitGone(t *testing.T, pid int, why string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if gone(pid) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal(why)
}

// runner 经 HTTP 对接真实沙盒服务：工具留下的后台进程在 run 结束时随任务释放被结束。
func TestReleaseSandbox_EndsTaskProcesses(t *testing.T) {
	client := newSandbox(t)
	run := sandbox.ReleaseRequest{AssignmentID: "asg", AgentRunID: "run-1", RunSeq: 1}
	pid, err := spawnBackground(t, client, run)
	if err != nil {
		t.Fatal(err)
	}
	releaseSandbox(client, zerolog.Nop(), "task-1", run)
	awaitGone(t, pid, "run 结束释放任务后，后台进程应被结束")
}

// 被回收的旧 run 迟到的释放：runner 查数据库与发出释放之间，后继 run 已开始在沙盒里执行命令。
// 沙盒的 run 栅栏判定旧 run 已被接手，后继 run 的后台进程照常在跑；后继 run 自己收尾时再释放。
func TestReleaseSandbox_HandedOverRunLeavesSuccessorRunning(t *testing.T) {
	client := newSandbox(t)
	oldRun := sandbox.ReleaseRequest{AssignmentID: "asg", AgentRunID: "run-old", RunSeq: 1}
	newRun := sandbox.ReleaseRequest{AssignmentID: "asg", AgentRunID: "run-new", RunSeq: 2}
	if _, err := spawnBackground(t, client, oldRun); err != nil {
		t.Fatal(err)
	}
	successor, err := spawnBackground(t, client, newRun)
	if err != nil {
		t.Fatal(err)
	}

	releaseSandbox(client, zerolog.Nop(), "task-1", oldRun)
	if gone(successor) {
		t.Fatal("旧 run 迟到的释放不应结束后继 run 的进程")
	}
	releaseSandbox(client, zerolog.Nop(), "task-1", newRun)
	awaitGone(t, successor, "后继 run 收尾释放后，任务的进程应被结束")
}

// 反向的迟到：被回收的旧 run 在回收之前没执行过命令，它的第一条命令晚于后继 run 到达沙盒。
// 先后只认 run 的序号、不认到达顺序：旧 run 的命令被拒（不起进程），它迟到的释放不结束后继的
// 进程，后继的释放照常生效。
func TestReleaseSandbox_OlderRunArrivingLateIsFencedOff(t *testing.T) {
	client := newSandbox(t)
	oldRun := sandbox.ReleaseRequest{AssignmentID: "asg", AgentRunID: "run-old", RunSeq: 1}
	newRun := sandbox.ReleaseRequest{AssignmentID: "asg", AgentRunID: "run-new", RunSeq: 2}
	successor, err := spawnBackground(t, client, newRun)
	if err != nil {
		t.Fatal(err)
	}

	_, err = spawnBackground(t, client, oldRun) // 旧 run 的首条命令晚到
	var se *sandbox.StatusError
	if !errors.As(err, &se) || se.Code != 409 {
		t.Fatalf("已被接手的 run 的命令应被沙盒以 409 拒绝，得到 %v", err)
	}

	releaseSandbox(client, zerolog.Nop(), "task-1", oldRun)
	if gone(successor) {
		t.Fatal("更早的 run 迟到的释放不应结束后继 run 的进程")
	}
	releaseSandbox(client, zerolog.Nop(), "task-1", newRun)
	awaitGone(t, successor, "后继 run 收尾释放后，任务的进程应被结束")
}

// gone 报告进程已结束：不存在，或已结束但未被回收（无 init 回收孤儿的环境里残留为僵尸）。
func gone(pid int) bool {
	if stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat")); err == nil {
		rest := bytes.TrimSpace(stat[bytes.LastIndexByte(stat, ')')+1:])
		return len(rest) > 0 && rest[0] == 'Z'
	}
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}
