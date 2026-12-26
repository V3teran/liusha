package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/V3teran/liusha/internal/sandbox"
)

const testToken = "test-token"

// testShell 在包初始化时解析：个别用例会改写 PATH。
var testShell, _ = exec.LookPath("sh")

// harness 是一个跑在 httptest 上的沙盒服务，工作区在临时目录。
type harness struct {
	srv  *Server
	ts   *httptest.Server
	root string
}

func newHarness(t *testing.T, opts ...func(*Config)) *harness {
	t.Helper()
	if testShell == "" {
		t.Fatal("测试需要 POSIX shell（PATH 中的 sh）")
	}
	cfg := Config{Token: testToken, WorkspaceDir: t.TempDir(), Shell: testShell}
	for _, o := range opts {
		o(&cfg)
	}
	srv := New(cfg)
	ts := httptest.NewServer(srv.Handler())
	// 先关服务再放临时目录：文件接口的工作区根句柄开着时，Windows 上删不掉那个目录。
	t.Cleanup(func() { _ = srv.Close() })
	t.Cleanup(ts.Close)
	return &harness{srv: srv, ts: ts, root: cfg.WorkspaceDir}
}

// do 发带令牌的请求。
func (h *harness) do(method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequest(method, h.ts.URL+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+testToken)
	return http.DefaultClient.Do(req)
}

func (h *harness) decode(t *testing.T, method, path string, body io.Reader, out any) {
	t.Helper()
	resp, err := h.do(method, path, body)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("%s %s: status %d: %s", method, path, resp.StatusCode, b)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		t.Fatal(err)
	}
}

// execTask 在指定任务下执行命令。
func (h *harness) execTask(t *testing.T, taskID, command string) sandbox.ExecResult {
	t.Helper()
	body, _ := json.Marshal(sandbox.ExecRequest{AssignmentID: "asg", TaskID: taskID, AgentRunID: "a", RunSeq: 1, Command: command, TimeoutSeconds: 10})
	var res sandbox.ExecResult
	h.decode(t, http.MethodPost, "/exec", bytes.NewReader(body), &res)
	return res
}

// release 以测试 run（execTask 用的同一个）的名义释放任务。
func (h *harness) release(t *testing.T, taskID string) sandbox.ReleaseResult {
	t.Helper()
	body, _ := json.Marshal(sandbox.ReleaseRequest{AssignmentID: "asg", AgentRunID: "a", RunSeq: 1})
	var res sandbox.ReleaseResult
	h.decode(t, http.MethodPost, "/tasks/"+taskID+"/release", bytes.NewReader(body), &res)
	return res
}

func (h *harness) exec(t *testing.T, command string) sandbox.ExecResult {
	t.Helper()
	return h.execTask(t, "task", command)
}

// 除 /healthz 外都要令牌：缺失或错误一律 401。
func TestAuth_RequiresToken(t *testing.T) {
	h := newHarness(t)
	resp, err := http.Get(h.ts.URL + "/healthz")
	if err != nil {
		t.Fatalf("healthz: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz 无需令牌: status %d", resp.StatusCode)
	}
	for _, auth := range []string{"", "Bearer wrong", "Bearer " + testToken + "x", testToken} {
		for _, ep := range []struct{ method, path string }{
			{http.MethodPost, "/exec"}, {http.MethodGet, "/tools"}, {http.MethodPost, "/tasks/t1/release"},
		} {
			req, _ := http.NewRequest(ep.method, h.ts.URL+ep.path, strings.NewReader("{}"))
			if auth != "" {
				req.Header.Set("Authorization", auth)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("%s %s Authorization=%q: status %d, 期望 401", ep.method, ep.path, auth, resp.StatusCode)
			}
		}
	}
}

// 未配置令牌的服务拒绝一切调用（fail-closed）。
func TestAuth_EmptyTokenRejectsAll(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Token = "" })
	req, _ := http.NewRequest(http.MethodGet, h.ts.URL+"/tools", nil)
	req.Header.Set("Authorization", "Bearer ")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status %d, 期望 401", resp.StatusCode)
	}
}

func waitGone(t *testing.T, pid int) bool {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

// 释放只结束本任务的进程：两个任务各留一个后台进程，释放 A 后 A 的进程消失、B 的仍在。
func TestRelease_KillsOnlyOwnTaskProcesses(t *testing.T) {
	h := newHarness(t)
	spawn := func(taskID string) int {
		res := h.execTask(t, taskID, backgroundSleepPID)
		pid, err := strconv.Atoi(strings.TrimSpace(res.Stdout))
		if err != nil {
			t.Fatalf("解析后台进程 pid: %q", res.Stdout)
		}
		return pid
	}
	pidA, pidB := spawn("task-a"), spawn("task-b")
	t.Cleanup(func() { killProcess(pidA); killProcess(pidB) })
	if !processAlive(pidA) || !processAlive(pidB) {
		t.Fatal("命令结束后后台进程应保留到任务释放")
	}

	res := h.release(t, "task-a")
	if res.Processes < 1 { // Windows 上 sh 运行时派生的进程可能不止一个
		t.Fatalf("应结束 task-a 的进程, got %+v", res)
	}
	if !waitGone(t, pidA) {
		t.Fatal("task-a 的后台进程应被结束")
	}
	if !processAlive(pidB) {
		t.Fatal("task-b 的进程不应受影响")
	}

	// 再次释放是空操作。
	res = h.release(t, "task-a")
	if res.Processes != 0 {
		t.Fatalf("重复释放应为空操作, got %+v", res)
	}
	res = h.release(t, "task-b")
	if !waitGone(t, pidB) {
		t.Fatal("task-b 释放后其进程应被结束")
	}
}

// 没有遗留后台进程的命令结束即注销，释放时不会去动已复用的进程组号。
func TestRelease_ForgetsFinishedGroups(t *testing.T) {
	h := newHarness(t)
	h.execTask(t, "task-a", "true")
	res := h.release(t, "task-a")
	if res.Processes != 0 {
		t.Fatalf("已结束的命令不应留下可结束的进程, got %+v", res)
	}
}

func TestRelease_RejectsUnsafeTaskID(t *testing.T) {
	h := newHarness(t)
	resp, err := h.do(http.MethodPost, "/tasks/..%2Fetc/release", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest && resp.StatusCode != http.StatusNotFound {
		t.Fatalf("非法任务 ID 应被拒绝, status %d", resp.StatusCode)
	}
}

// /tools 按工具清单探测 PATH 中是否可执行；浏览器能力单列，缺失时说明原因。
func TestTools_ProbesPath(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "fake-tool"), []byte("#!/bin/sh\n"), 0o700); err != nil { // #nosec G306 // 测试用可执行脚本
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "not-executable"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// PATH 里有同名文件也不算：browser-use 命令由沙盒提供，可用与否取决于浏览器能力。
	if err := os.WriteFile(filepath.Join(bin, "browser-use"), []byte("#!/bin/sh\n"), 0o700); err != nil { // #nosec G306 // 测试用可执行脚本
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	h := newHarness(t, func(c *Config) {
		c.Tools = []string{"fake-tool", "not-executable", "missing-tool", "browser-use"}
		c.BrowserPython = "no-such-python"
	})
	var inv sandbox.Inventory
	h.decode(t, http.MethodGet, "/tools", nil, &inv)
	want := map[string]bool{"fake-tool": true, "not-executable": false, "missing-tool": false, "browser-use": false}
	for name, installed := range want {
		if got, ok := inv.Tools[name]; !ok || got != installed {
			t.Errorf("%s: installed=%v(存在=%v), 期望 %v", name, got, ok, installed)
		}
	}
	if inv.Browser.Installed || !strings.Contains(inv.Browser.Detail, "no-such-python") {
		t.Errorf("浏览器能力应不可用并说明原因, got %+v", inv.Browser)
	}
}

// 命令环境：去掉 liusha 的全部变量（LIUSHA_ 前缀：配置、密钥、部署变量），保留用户给工具的凭据，
// 注入任务变量、浏览器端点目录与浏览器脚本目录。沙盒令牌不得以任何形式出现。
func TestExec_CommandEnvironment(t *testing.T) {
	t.Setenv("LIUSHA_POSTGRES_URL", "postgres://u:pw@db/liusha")
	t.Setenv("LIUSHA_LLM_ENCRYPTION_KEY", "deadbeef")
	t.Setenv("LIUSHA_SANDBOX_TOKEN", testToken)
	t.Setenv("LIUSHA_POSTGRES_PASSWORD", "changeme-pg-password")
	t.Setenv("LIUSHA_REDIS_PASSWORD", "changeme-redis-password")
	t.Setenv("SHODAN_API_KEY", "changeme-tool-key")
	browserBin, browserDir := t.TempDir(), t.TempDir()
	h := newHarness(t, func(c *Config) {
		c.IngestURL = "http://runner:8590/internal/v1/traffic/ingest"
		c.BrowserBin = browserBin
		c.BrowserDir = browserDir
		c.ViewportWidth, c.ViewportHeight = 1280, 800
	})
	out := h.exec(t, "env").Stdout
	for _, leaked := range []string{"postgres://u:pw@db", "deadbeef", "changeme-pg-password", "changeme-redis-password", testToken, "runner:8590"} {
		if strings.Contains(out, leaked) {
			t.Errorf("命令环境泄露了 %q", leaked)
		}
	}
	for _, want := range []string{
		"SHODAN_API_KEY=changeme-tool-key",
		"LIUSHA_ASSIGNMENT_ID=asg",
		"LIUSHA_TASK_ID=task",
		"LIUSHA_AGENT_RUN_ID=a",
		"LIUSHA_BROWSER_DIR=" + filepath.ToSlash(browserDir),
		"LIUSHA_STATE=" + filepath.ToSlash(filepath.Join(h.root, "asg", "task", "state")),
		"PLAYWRIGHT_BROWSERS_PATH=",
		"LIUSHA_VIEWPORT_WIDTH=1280",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("命令环境缺少 %q", want)
		}
	}

	// HOME 与 PATH 按 shell 里的语义核对（Windows 上的 sh 会把它们改写成自己的路径形式）：
	// HOME 就是任务状态目录，浏览器脚本目录排在 PATH 最前。
	if err := os.WriteFile(filepath.Join(browserBin, "liusha-probe"), []byte("#!/bin/sh\n"), 0o700); err != nil { // #nosec G306 // 测试用可执行脚本
		t.Fatal(err)
	}
	check := h.exec(t, `[ "$(cd "$HOME" && pwd -P)" = "$(cd "$LIUSHA_STATE" && pwd -P)" ] && echo home-ok; `+
		`[ "$(cd "$(dirname "$(command -v liusha-probe)")" && pwd -P)" = "$(cd "${PATH%%:*}" && pwd -P)" ] && echo path-ok`)
	if check.Stdout != "home-ok\npath-ok\n" {
		t.Errorf("HOME 应指向任务状态目录、浏览器脚本目录应在 PATH 最前: %q %q", check.Stdout, check.Stderr)
	}
}

// 命令文本按字节原样到达 shell：引号、反斜杠、通配符、非 ASCII 都不被命令行切分改写。
func TestExec_CommandTextReachesShellVerbatim(t *testing.T) {
	h := newHarness(t)
	res := h.exec(t, `printf '%s|' "a\\b" '*' "q\"x" 'é' "$((1+2))"`)
	if want := `a\b|*|q"x|é|3|`; res.Stdout != want {
		t.Fatalf("stdout = %q，期望 %q（stderr %q）", res.Stdout, want, res.Stderr)
	}
}
