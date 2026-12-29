package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/V3teran/liusha/internal/sandbox"
)

// endlessReader 读多少给多少（全是 x）：造一个任意大的请求体，不占内存。
type endlessReader struct{}

func (endlessReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	return len(p), nil
}

// TestHandleExec_Timeout_KillsProcessGroup 是 e2e 实测踩过的 bug 的回归测试：
//
// 场景：sh -c "sleep 100 | tail" —— sleep 和 tail 都是 sh 的子进程，pipe 相连。
//
// 修复前：ctx 超时 → exec.CommandContext 只 SIGKILL sh 进程；sleep + tail 孤儿化
// 继续持有 stdout pipe writer end，cmd.Wait() 等待 stdio copying goroutine 退出，
// 直到 sleep 100 自然结束（100s）才返回 → 600s timeout 实际 wall time 100s+。
//
// 修复后：sh 是新进程组 leader（Setpgid），cmd.Cancel 杀整个进程组（负 PID 语义），
// sleep + tail 一起死，pipe 立即关闭，cmd.Wait() 立即返回。
//
// 验证：1s timeout 后 HTTP wall time < 3s（容忍 HTTP 往返 + defer 清理）+ TimedOut=true。
func TestHandleExec_Timeout_KillsProcessGroup(t *testing.T) {
	h := newHarness(t)

	body, err := json.Marshal(sandbox.ExecRequest{
		TaskID:         "test-task",
		AssignmentID:   "test-assignment",
		AgentRunID:     "test-kill-pg",
		RunSeq:         1,
		Command:        "sleep 100 | tail",
		TimeoutSeconds: 1,
		Tag:            "kill-pg",
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	start := time.Now()
	resp, err := h.do(http.MethodPost, "/exec", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST /exec: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	elapsed := time.Since(start)

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, want 200", resp.StatusCode)
	}

	var res sandbox.ExecResult
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		t.Fatalf("decode: %v", err)
	}

	// 核心断言：wall time 必须远小于 sleep 100s（如果孤儿子进程 bug 重现会 ≈ 100s）
	if elapsed > 3*time.Second {
		t.Errorf("wall time %v > 3s: 进程组 SIGKILL 没杀全，孤儿子进程持有 pipe 导致 cmd.Wait 阻塞 (TimedOut=%v, ExitCode=%d)",
			elapsed, res.TimedOut, res.ExitCode)
	}
	if !res.TimedOut {
		t.Errorf("TimedOut=false（预期 true：1s timeout 应触发 cmd.Cancel）")
	}
}

// TestHandleExec_BackgroundOrphan_DoesNotHangPastWaitDelay 复现真实扫描 abort 根因：
//
// 场景：LLM 跑 RFI 测试 HTTP 服务器（如 `python3 -m http.server &`）——命令把长命子进程放后台，
// sh 立即退出（exit 0），但孤儿子进程继续持有 stdout pipe writer end。cmd.Wait() 会一直等
// stdio copy goroutine 退出（即子进程自然结束）才返回。真实场景 http.server 永不退 →
// handleExec 挂到 client 31min timeout（"Client.Timeout exceeded while awaiting headers"）→
// command_run 报错 → 整个 active run abort（logs/runner.local.log 实测 tag=test-rfi-http-server）。
//
// 仅靠进程组 SIGKILL（TestHandleExec_Timeout_KillsProcessGroup）救不了本例：子进程 `&` 后台化
// 且这里 timeout 远未到、根本不触发 cmd.Cancel。修复靠 cmd.WaitDelay：进程退出/ctx 取消起算，
// 最多再等 WaitDelay 就强制关 pipe 并让 Wait 返回，不再傻等孤儿子进程。
//
// 验证：子进程 sleep 30s，但 timeout 给 60s（不触发 cmdCtx），handleExec 必须在 WaitDelay 量级返回。
func TestHandleExec_BackgroundOrphan_DoesNotHangPastWaitDelay(t *testing.T) {
	oldDelay := execWaitDelay
	execWaitDelay = 500 * time.Millisecond
	t.Cleanup(func() { execWaitDelay = oldDelay })
	h := newHarness(t)

	// `sleep 30 &`：sh 后台启子进程后立即退出，但 sleep 持有 stdout pipe 30s。
	// timeout 60s 远大于 sleep → cmdCtx 不触发，纯靠 WaitDelay 兜底。
	body, err := json.Marshal(sandbox.ExecRequest{
		TaskID:         "test-task",
		AssignmentID:   "test-assignment",
		AgentRunID:     "test-bg-orphan",
		RunSeq:         1,
		Command:        "sleep 30 &",
		TimeoutSeconds: 60,
		Tag:            "bg-orphan",
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	start := time.Now()
	resp, err := h.do(http.MethodPost, "/exec", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST /exec: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	elapsed := time.Since(start)

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, want 200", resp.StatusCode)
	}
	var res sandbox.ExecResult
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		t.Fatalf("decode: %v", err)
	}

	// 核心断言：必须在 WaitDelay 量级返回（容忍 HTTP 往返），绝不能等到 sleep 30s 自然结束。
	// 没修复时会等到 ≈30s（真实场景挂到 client 31min timeout → 整个 run abort）。
	if elapsed > 5*time.Second {
		t.Errorf("wall time %v：后台孤儿子进程持有 pipe 致 cmd.Wait 阻塞，WaitDelay 未生效（真实场景会挂到 client 31min timeout→abort）", elapsed)
	}
}

// TestHandleExec_Normal_Succeeds 是基线 sanity check：
// 简单命令正常返回 stdout/stderr，不被 timeout 错误干掉。
func TestHandleExec_Normal_Succeeds(t *testing.T) {
	h := newHarness(t)

	body, err := json.Marshal(sandbox.ExecRequest{
		TaskID:         "test-task",
		AssignmentID:   "test-assignment",
		AgentRunID:     "test-baseline",
		RunSeq:         1,
		Command:        "echo hello && echo err >&2",
		TimeoutSeconds: 5,
		Tag:            "baseline",
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	resp, err := h.do(http.MethodPost, "/exec", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST /exec: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	var res sandbox.ExecResult
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if res.ExitCode != 0 {
		t.Errorf("ExitCode=%d, want 0", res.ExitCode)
	}
	if res.TimedOut {
		t.Errorf("TimedOut=true，预期 false（命令瞬间返回）")
	}
	if res.Stdout != "hello\n" {
		t.Errorf("Stdout=%q, want 'hello\\n'", res.Stdout)
	}
	if res.Stderr != "err\n" {
		t.Errorf("Stderr=%q, want 'err\\n'", res.Stderr)
	}
}

// TestHandleExec_AgentRunIDValidation 验证 AgentRunID 必填 + path-safe 字符集（防 path traversal）。
func TestHandleExec_AgentRunIDValidation(t *testing.T) {
	h := newHarness(t)

	cases := []struct {
		name    string
		agentID string
	}{
		{"empty", ""},
		{"dot-dot", ".."},
		{"path traversal", "../etc"},
		{"slash", "a/b"},
		{"space", "task one"},
		{"unicode", "task中文"},
		{"too long", string(make([]byte, 65))},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			body, _ := json.Marshal(sandbox.ExecRequest{
				TaskID:         "test-task",
				AssignmentID:   "test-assignment",
				AgentRunID:     c.agentID,
				RunSeq:         1,
				Command:        "echo x",
				TimeoutSeconds: 5,
				Tag:            "validate",
			})
			resp, err := h.do(http.MethodPost, "/exec", bytes.NewReader(body))
			if err != nil {
				t.Fatalf("POST: %v", err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("AgentRunID=%q expect 400 got %d", c.agentID, resp.StatusCode)
			}
		})
	}
}

// cwd 即 $OUTPUT_DIR（本次执行的暂存目录）：相对路径写盘与新产物一样被收编进 out 并归属本次
// 执行；cwd 里的点条目是工具的 scratch，不进 out；任务目录下不再有 work；环境里没有
// LIUSHA_WORKSPACE。
func TestHandleExec_CwdIsTheOutputDir(t *testing.T) {
	h := newHarness(t)
	res := h.execTask(t, "task-cwd", `pwd && printf 'rel\n' > rel.txt && mkdir .cache && printf 'junk\n' > .cache/junk`)
	if !strings.Contains(res.Stdout, "/.exec/out-") {
		t.Fatalf("cwd 应是本次执行的暂存目录: %s", res.Stdout)
	}
	if len(res.Files) != 1 || res.Files[0].Name != "rel.txt" {
		t.Fatalf("相对路径写盘应作为本次执行的产物收编: %+v", res.Files)
	}
	keep, err := os.ReadFile(filepath.Join(h.root, "asg", "task-cwd", "out", "rel.txt")) // #nosec G304 // 测试工作区内
	if err != nil || string(keep) != "rel\n" {
		t.Fatalf("相对路径写盘应落进 out: %v", err)
	}
	if _, err := os.Stat(filepath.Join(h.root, "asg", "task-cwd", "out", ".cache")); !os.IsNotExist(err) {
		t.Fatal("cwd 里的点条目是 scratch，不进 out")
	}
	if _, err := os.Stat(filepath.Join(h.root, "asg", "task-cwd", "work")); !os.IsNotExist(err) {
		t.Fatal("任务目录下不再有 work")
	}
	if got := h.execTask(t, "task-cwd", `env | grep -c '^LIUSHA_WORKSPACE=' || true`); strings.TrimSpace(got.Stdout) != "0" {
		t.Fatalf("环境里不应再有 LIUSHA_WORKSPACE，得 %q", got.Stdout)
	}
}

// TestHandleExec_PerTaskIsolation 验证 task 级隔离与 task 内共享。
//
// 任务间：task-a 写 a.txt，task-b 不可见（目录即隔离边界）。
// 任务内：不同 agent 共享同一 out——同任务多 agent 共容器共目标，agent 级目录是假隔离（设计
// 裁定）：新产物经各自执行的暂存目录收编进 out，旧产物随下次执行的暂存目录预置硬链接可读。
func TestHandleExec_PerTaskIsolation(t *testing.T) {
	h := newHarness(t)

	post := func(t *testing.T, assignmentID, taskID, agentID, cmd string) sandbox.ExecResult {
		t.Helper()
		body, _ := json.Marshal(sandbox.ExecRequest{
			AssignmentID:   assignmentID,
			TaskID:         taskID,
			AgentRunID:     agentID,
			RunSeq:         1,
			Command:        cmd,
			TimeoutSeconds: 5,
			Tag:            "isolation",
		})
		resp, err := h.do(http.MethodPost, "/exec", bytes.NewReader(body))
		if err != nil {
			t.Fatalf("POST: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d, want 200", resp.StatusCode)
		}
		var res sandbox.ExecResult
		if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return res
	}

	// 任务间隔离：task-a 写 a.txt，task-b 看不到
	resA1 := post(t, "batch-1", "task-a", "agent-1", `printf 'A\n' > "$OUTPUT_DIR/a.txt"`)
	if len(resA1.Files) != 1 || resA1.Files[0].Name != "a.txt" {
		t.Fatalf("task-a 应只看到 a.txt，got %+v", resA1.Files)
	}
	resB := post(t, "batch-1", "task-b", "agent-1", `printf 'B\n' > "$OUTPUT_DIR/b.txt" && ls "$OUTPUT_DIR"`)
	if len(resB.Files) != 1 || resB.Files[0].Name != "b.txt" {
		t.Fatalf("task-b 应只看到 b.txt（不应捞到 task-a 的 a.txt），got %+v", resB.Files)
	}
	if bytes.Contains([]byte(resB.Stdout), []byte("a.txt")) {
		t.Errorf("task-b OUTPUT_DIR 捞到了 task-a 的 a.txt，隔离失败，stdout=%q", resB.Stdout)
	}

	// 任务内共享：同 task 两个 agent 看到同一 out；agent-1 用相对路径写盘（cwd 即 $OUTPUT_DIR）
	resA2 := post(t, "batch-1", "task-a", "agent-1", `printf 'A\n' > "$OUTPUT_DIR/a2.txt" && printf 'shared\n' > shared.txt`)
	resA3 := post(t, "batch-1", "task-a", "agent-2", `ls "$OUTPUT_DIR" && cat shared.txt`)
	if !bytes.Contains([]byte(resA3.Stdout), []byte("a2.txt")) {
		t.Errorf("同任务 agent-2 看不到 agent-1 的产物（应共享），stdout=%q", resA3.Stdout)
	}
	if !bytes.Contains([]byte(resA3.Stdout), []byte("shared")) {
		t.Errorf("同任务 agent-2 看不到 agent-1 相对路径写下的文件（应共享），stdout=%q", resA3.Stdout)
	}
	_ = resA2

	// 路径拼接机制回归：taskRoot = <工作区根>/<assignment>/<task> 的 join 正确性。
	// （真实数据中 taskID 全局唯一、归属永不改变，同 taskID 跨批次不可能出现——
	// 此用例仅防御 join 拼接/转义回归，非现实隔离场景。）
	resBA := post(t, "batch-2", "task-a", "agent-1", `ls "$OUTPUT_DIR"`)
	if bytes.Contains([]byte(resBA.Stdout), []byte("a.txt")) {
		t.Errorf("batch-2 的 task-a 捞到了 batch-1 的产物，批次隔离失败，stdout=%q", resBA.Stdout)
	}

	// assignment_id 缺失 → 400（两级分层为必填契约）。
	body, _ := json.Marshal(sandbox.ExecRequest{TaskID: "t", AgentRunID: "a", RunSeq: 1, Command: "true", TimeoutSeconds: 5})
	resp, err := h.do(http.MethodPost, "/exec", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("缺 assignment_id 应 400，got %d", resp.StatusCode)
	}
}

// 请求体超过上限在解析时就拒收，不先把超限的内容读进内存：沙盒端口与令牌靠部署不对外暴露，
// 这是第二道防线（此前 /exec 是唯一不设请求体上限的入口）。
func TestHandleExec_BodyOverLimitIsRejected(t *testing.T) {
	h := newHarness(t)
	body := io.NopCloser(io.LimitReader(endlessReader{}, sandbox.MaxExecBody+1))
	resp, err := h.do(http.MethodPost, "/exec", body)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("超过上限的请求体应 400，得 %d", resp.StatusCode)
	}
}
