package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/V3teran/liusha/internal/sandbox"
)

// 测试里的 run 以 run_seq 区分先后：数据库序号，同一任务的后继 run 一定更大。
const (
	runOld = "run-old"
	runNew = "run-new"
)

var testSeq = map[string]int64{runOld: 10, runNew: 11}

// execReq 是带 run 栅栏字段的 /exec 请求体（直接写字段名，不依赖协议类型的演进）。
func execReq(taskID, runID string, seq int64, command string) map[string]any {
	return map[string]any{
		"assignment_id": "asg", "task_id": taskID, "agent_run_id": runID, "run_seq": seq,
		"command": command, "timeout_seconds": 10,
	}
}

// post 发带令牌的 JSON 请求，返回状态码与响应体。
func (h *harness) post(t *testing.T, path string, body any) (int, []byte) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	resp, err := h.do(http.MethodPost, path, rd)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// spawnRun 以 run 的名义留下一个后台进程，返回它的 pid。
func (h *harness) spawnRun(t *testing.T, taskID, runID string) int {
	t.Helper()
	code, body := h.post(t, "/exec", execReq(taskID, runID, testSeq[runID], backgroundSleepPID))
	if code != http.StatusOK {
		t.Fatalf("%s 执行命令: status %d: %s", runID, code, body)
	}
	var res sandbox.ExecResult
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(res.Stdout))
	if err != nil {
		t.Fatalf("解析后台进程 pid: %q", res.Stdout)
	}
	t.Cleanup(func() { killProcess(pid) })
	return pid
}

// releaseResponse 与 sandbox.ReleaseResult 同形，单独声明让断言不依赖协议类型的演进。
type releaseResponse struct {
	Processes    int    `json:"processes"`
	Browsers     int    `json:"browsers"`
	HandedOverTo string `json:"handed_over_to"`
}

// releaseAs 以 run 的名义释放任务。
func (h *harness) releaseAs(t *testing.T, taskID, runID string) releaseResponse {
	t.Helper()
	code, body := h.post(t, "/tasks/"+taskID+"/release", map[string]any{
		"assignment_id": "asg", "agent_run_id": runID, "run_seq": testSeq[runID],
	})
	if code != http.StatusOK {
		t.Fatalf("%s 释放: status %d: %s", runID, code, body)
	}
	var res releaseResponse
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatal(err)
	}
	return res
}

// 被回收的旧 run 迟到的释放：后继 run 已在沙盒里执行过命令（栅栏已推到它），旧 run 的释放不
// 结束任何东西，并在响应里写明接手的 run——否则它会打断后继 run 正在跑的工具。后继 run 的释放
// 照常结束任务的全部进程（包括旧 run 遗留的）。
func TestRelease_HandedOverRunEndsNothing(t *testing.T) {
	h := newHarness(t)
	pidOld := h.spawnRun(t, "task", runOld)
	pidNew := h.spawnRun(t, "task", runNew)

	res := h.releaseAs(t, "task", runOld)
	if res.HandedOverTo != runNew || res.Processes != 0 || res.Browsers != 0 {
		t.Fatalf("旧 run 的释放应不结束任何东西并说明已被接手, got %+v", res)
	}
	if !processAlive(pidNew) || !processAlive(pidOld) {
		t.Fatal("被接手之后旧 run 的释放不应结束任务的任何进程")
	}

	res = h.releaseAs(t, "task", runNew)
	if res.HandedOverTo != "" || res.Processes < 1 {
		t.Fatalf("当前 run 的释放应结束任务的进程, got %+v", res)
	}
	if !waitGone(t, pidNew) || !waitGone(t, pidOld) {
		t.Fatal("当前 run 释放后任务的进程应全部结束")
	}
}

// 反向的迟到：被回收的旧 run 在回收之前没执行过命令，它的第一条命令晚于后继 run 到达沙盒。
// 先后按 run_seq 而不是到达顺序：旧 run 的命令被 409 拒绝、不启动进程，它迟到的释放不结束
// 后继的进程；后继 run 的释放照常生效。
func TestExec_OlderRunArrivingLateIsRejected(t *testing.T) {
	h := newHarness(t)
	pidNew := h.spawnRun(t, "task", runNew)

	marker := filepath.Join(t.TempDir(), "started")
	code, body := h.post(t, "/exec", execReq("task", runOld, testSeq[runOld], "touch "+sandbox.AgentPath(marker)))
	if code != http.StatusConflict || !strings.Contains(string(body), "已被更新的 run 接手") {
		t.Fatalf("旧 run 的命令应以 409 拒绝并说明原因, got %d: %s", code, body)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("被拒绝的命令不应启动")
	}

	if res := h.releaseAs(t, "task", runOld); res.HandedOverTo != runNew || res.Processes != 0 {
		t.Fatalf("旧 run 的释放不应执行, got %+v", res)
	}
	if !processAlive(pidNew) {
		t.Fatal("后继 run 的进程不应被旧 run 的释放结束")
	}
	if res := h.releaseAs(t, "task", runNew); res.Processes < 1 {
		t.Fatalf("后继 run 的释放应照常生效, got %+v", res)
	}
	if !waitGone(t, pidNew) {
		t.Fatal("后继 run 释放后它的进程应结束")
	}
}

// 栅栏落在任务目录里：沙盒重启（新实例、同一工作区）之后，旧 run 迟到的释放仍不生效，旧 run
// 的命令仍被拒绝。
func TestRelease_FenceSurvivesRestart(t *testing.T) {
	before := newHarness(t)
	pid := before.spawnRun(t, "task", runNew)

	after := newHarness(t, func(c *Config) { c.WorkspaceDir = before.root })
	if res := after.releaseAs(t, "task", runOld); res.HandedOverTo != runNew || res.Processes != 0 {
		t.Fatalf("重启之后旧 run 的释放仍不应执行, got %+v", res)
	}
	if !processAlive(pid) {
		t.Fatal("重启之后旧 run 的释放不应结束后继的进程")
	}
	if code, body := after.post(t, "/exec", execReq("task", runOld, testSeq[runOld], "true")); code != http.StatusConflict {
		t.Fatalf("重启之后旧 run 的命令仍应被拒绝, got %d: %s", code, body)
	}
	// 跨实例收编旧进程只在 unix 上成立：任务的进程归属按注入的环境变量在系统里扫描
	//（procs_scan.go），沙盒重启照样识别。Windows 上任务是作业对象（进程内存态），
	// 随沙盒实例退出而结束（KILL_ON_JOB_CLOSE），不存在跨实例的遗留进程——旧实例
	// 还在时它的进程也不归新实例的释放管。
	if runtime.GOOS != "windows" {
		if res := after.releaseAs(t, "task", runNew); res.Processes < 1 {
			t.Fatalf("重启之后当前 run 的释放应结束上一实例留下的进程, got %+v", res)
		}
		if !waitGone(t, pid) {
			t.Fatal("当前 run 释放后进程应结束")
		}
	}
}

// 更新的 run 还没执行过命令就收尾（如开跑即被暂停）：它比栅栏新，释放照常执行并把栅栏推到它；
// 之后更早的 run 的命令被拒绝。
func TestRelease_NewerRunWithoutCommandsReleasesAndFences(t *testing.T) {
	h := newHarness(t)
	pidOld := h.spawnRun(t, "task", runOld)

	if res := h.releaseAs(t, "task", runNew); res.HandedOverTo != "" || res.Processes < 1 {
		t.Fatalf("比栅栏新的 run 的释放应执行, got %+v", res)
	}
	if !waitGone(t, pidOld) {
		t.Fatal("更新的 run 释放后旧 run 遗留的进程应结束")
	}
	if code, body := h.post(t, "/exec", execReq("task", runOld, testSeq[runOld], "true")); code != http.StatusConflict {
		t.Fatalf("栅栏推进之后更早的 run 的命令应被拒绝, got %d: %s", code, body)
	}
}

// 协议没有退路：/exec 与释放都必须带 run 的 ID 与序号（>0），释放还要带批次（栅栏在任务目录
// 里），缺任何一个都是 400。
func TestRunFence_RequiredFields(t *testing.T) {
	h := newHarness(t)
	execCases := map[string]map[string]any{
		"缺 run_seq":      {"assignment_id": "asg", "task_id": "task", "agent_run_id": "r", "command": "true", "timeout_seconds": 5},
		"run_seq 为 0":    execReq("task", "r", 0, "true"),
		"run_seq 为负":     execReq("task", "r", -1, "true"),
		"缺 agent_run_id": execReq("task", "", 1, "true"),
	}
	for name, body := range execCases {
		if code, resp := h.post(t, "/exec", body); code != http.StatusBadRequest {
			t.Errorf("/exec %s: status %d, 期望 400: %s", name, code, resp)
		}
	}
	releaseCases := map[string]any{
		"没有请求体":           nil,
		"不是 JSON":         json.RawMessage(`"x"`),
		"缺 run_seq":       map[string]any{"assignment_id": "asg", "agent_run_id": "r"},
		"缺 agent_run_id":  map[string]any{"assignment_id": "asg", "run_seq": 1},
		"缺 assignment_id": map[string]any{"agent_run_id": "r", "run_seq": 1},
		"run 标识不合法":       map[string]any{"assignment_id": "asg", "agent_run_id": "../x", "run_seq": 1},
	}
	for name, body := range releaseCases {
		if code, resp := h.post(t, "/tasks/task/release", body); code != http.StatusBadRequest {
			t.Errorf("释放 %s: status %d, 期望 400: %s", name, code, resp)
		}
	}
}

// 盘点接口报告协议版本：runner 在任务开始时比对它，不一致就以明确原因收尾（需重建沙盒镜像）。
func TestTools_ReportsProtocolVersion(t *testing.T) {
	h := newHarness(t)
	var inv struct {
		ProtocolVersion int `json:"protocol_version"`
	}
	h.decode(t, http.MethodGet, "/tools", nil, &inv)
	if inv.ProtocolVersion != sandbox.ProtocolVersion {
		t.Fatalf("盘点应报告协议版本 %d, got %d", sandbox.ProtocolVersion, inv.ProtocolVersion)
	}
}
