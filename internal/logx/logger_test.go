package logx

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/rs/zerolog"
)

// configureFile 让本测试的日志只写 dir 下的 json 文件，结束时恢复为未配置状态。
func configureFile(t *testing.T, dir string) {
	t.Helper()
	saved := loadConfig()
	savedGlobal := zerolog.GlobalLevel() // 快照必须在 Configure 之前：它自己就会把全局改成配置里的级别
	Configure(Options{Level: "info", Format: "json", ToFile: true, Dir: dir, MaxSizeBytes: 1 << 20})
	t.Cleanup(func() {
		closeFiles()
		configMu.Lock()
		current = saved
		configMu.Unlock()
		output.reset()
		// 级别是包级全局（zerolog 的全局门），不还原会卡掉后面用例的 debug/warn 事件
		zerolog.SetGlobalLevel(savedGlobal)
	})
}

func TestNew_JSONIncludesService(t *testing.T) {
	var buf bytes.Buffer
	l := newWith(&buf, "json").With().Str("service", "test_pkg").Logger()
	l.Info().Str("k", "v").Msg("hello")

	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("expect JSON, got %q: %v", buf.String(), err)
	}
	if got["service"] != "test_pkg" || got["message"] != "hello" || got["k"] != "v" {
		t.Fatalf("missing fields: %v", got)
	}
}

func TestNew_DevelopmentIsConsole(t *testing.T) {
	var buf bytes.Buffer
	l := newWith(&buf, "development")
	l.Info().Msg("plain")
	if !strings.Contains(buf.String(), "plain") {
		t.Fatalf("console writer should contain message verbatim, got %q", buf.String())
	}
	if json.Valid(buf.Bytes()) {
		t.Fatalf("development writer should not be JSON, got %q", buf.String())
	}
}

func TestNew_FileWriteAndFields(t *testing.T) {
	dir := t.TempDir()
	configureFile(t, dir)
	SetProcess("proc-A")
	t.Cleanup(func() { SetProcess("") })

	l := New("svcA")
	l.Info().Str("k", "v").Msg("first")

	// 文件名取自 SetProcess 设定的进程名（不是 service 名）。
	path := filepath.Join(dir, "proc-A.log")
	raw, err := os.ReadFile(path) // #nosec G304 // 路径来自进程配置/种子目录，非用户输入
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	line := strings.TrimSpace(string(raw))
	if line == "" {
		t.Fatalf("log file empty")
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(line), &got); err != nil {
		t.Fatalf("expect JSON, got %q: %v", line, err)
	}
	if got["service"] != "svcA" {
		t.Fatalf("service = %v, want svcA", got["service"])
	}
	host, _ := os.Hostname()
	if want := fmt.Sprintf("%d@%s", os.Getpid(), host); got["instance"] != want {
		t.Fatalf("instance = %v，期望 进程号@主机名 %q", got["instance"], want)
	}
	if got["message"] != "first" {
		t.Fatalf("message = %v", got["message"])
	}
	if got["k"] != "v" {
		t.Fatalf("custom field missing: %v", got)
	}
	caller, _ := got["caller"].(string)
	if !strings.Contains(caller, "logger_test.go:") {
		t.Fatalf("caller should point to test file, got %q", caller)
	}
}

func TestNew_ErrorFieldAttached(t *testing.T) {
	dir := t.TempDir()
	configureFile(t, dir)
	SetProcess("proc-err")
	t.Cleanup(func() { SetProcess("") })

	l := New("svcErr")
	l.Error().Err(errors.New("boom")).Msg("oops")

	raw, err := os.ReadFile(filepath.Join(dir, "proc-err.log")) // #nosec G304 // 路径来自进程配置/种子目录，非用户输入
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(raw), &got); err != nil {
		t.Fatalf("expect JSON, got %q: %v", raw, err)
	}
	if got["error"] != "boom" {
		t.Fatalf("error field = %v", got["error"])
	}
	if got["level"] != "error" {
		t.Fatalf("level = %v", got["level"])
	}
}

func TestShortCaller(t *testing.T) {
	cases := []struct {
		in   string
		line int
		want string
	}{
		{"/a/b/c/pkg/file.go", 42, "pkg/file.go:42"},
		{"pkg/file.go", 1, "pkg/file.go:1"},
		{"file.go", 7, "file.go:7"},
		{"/file.go", 9, "file.go:9"},
	}
	for _, c := range cases {
		if got := shortCaller(0, c.in, c.line); got != c.want {
			t.Errorf("shortCaller(%q, %d) = %q, want %q", c.in, c.line, got, c.want)
		}
	}
}

func TestParseLevelDefaults(t *testing.T) {
	if parseLevel("").String() != "info" {
		t.Fatalf("default level should be info")
	}
	if parseLevel("WARN").String() != "warn" {
		t.Fatalf("warn parse failed")
	}
}

// TestE2E_ProcessAggregation 模拟一个进程内多个 logger（入口 + 多个包级 logger）
// 各自调用 logx.New("name") 后，日志聚合到 <日志目录>/{进程名}.log 单文件，
// 通过 service JSON 字段区分上下文。包级 logger 在入口 SetProcess 之前就已建好
// （包初始化期），仍须落到入口设定的文件——文件在首次写入时才确定。
func TestE2E_ProcessAggregation(t *testing.T) {
	dir := t.TempDir()
	configureFile(t, dir)
	t.Cleanup(func() { SetProcess("") })

	// 模拟 runner 进程：入口 logger + 6 个包级 logger，包级 logger 先于 SetProcess 构造
	services := []string{
		"runner",
		"traffic", "finding", "coordinator",
		"llm.instrument", "llminvocation.store", "tools.command_run",
	}
	loggers := make([]zerolog.Logger, len(services))
	for i, s := range services {
		loggers[i] = New(s)
	}
	SetProcess("runner-proc")
	for i, s := range services {
		loggers[i].Info().Str("k", s+"-marker").Msg("启动")
	}

	// 应只产生 1 个日志文件（另有占编号用的 .locks 目录）
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	var names []string
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") {
			names = append(names, e.Name())
		}
	}
	if len(names) != 1 || names[0] != "runner-proc.log" {
		t.Fatalf("want exactly 1 file [runner-proc.log], got %v", names)
	}

	// 文件中应有 N 行，按 service 字段索引
	raw, err := os.ReadFile(filepath.Join(dir, "runner-proc.log")) // #nosec G304 // 路径来自进程配置/种子目录，非用户输入
	if err != nil {
		t.Fatalf("read aggregated log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != len(services) {
		t.Fatalf("want %d lines, got %d:\n%s", len(services), len(lines), raw)
	}

	bySvc := map[string]map[string]any{}
	for _, line := range lines {
		var got map[string]any
		if err := json.Unmarshal([]byte(line), &got); err != nil {
			t.Fatalf("not JSON: %q: %v", line, err)
		}
		svc, _ := got["service"].(string)
		bySvc[svc] = got
	}
	for _, want := range services {
		got, ok := bySvc[want]
		if !ok {
			t.Errorf("missing entry for service=%s", want)
			continue
		}
		if got["instance"] != instance {
			t.Errorf("service=%s instance = %v", want, got["instance"])
		}
		if got["k"] != want+"-marker" {
			t.Errorf("service=%s marker leak: got %v", want, got["k"])
		}
		if got["message"] != "启动" {
			t.Errorf("service=%s message = %v", want, got["message"])
		}
	}
}

// 同一个日志目录里已有同名组件在跑（1 号的锁被别的进程持有）时，这一份自动占 2 号、写自己的文件：
// 共写一个文件在轮转时会丢日志。别的份退出（锁释放）后，重新占位拿回 1 号——重启不多出文件。
// 同一进程再打开一次锁文件同样加不上锁，用它扮演「别的进程」。
func TestLogName_ClaimsNextFreeSlot(t *testing.T) {
	dir := t.TempDir()
	configureFile(t, dir)
	t.Cleanup(func() { SetProcess("") })

	if err := os.MkdirAll(filepath.Join(dir, ".locks"), 0o750); err != nil {
		t.Fatal(err)
	}
	other, err := lockFile(filepath.Join(dir, ".locks", "runner.lock"))
	if err != nil {
		t.Fatalf("别的份占 1 号: %v", err)
	}

	log := New("runner")
	SetProcess("runner")
	if got := LogName(); got != "runner-2" {
		t.Fatalf("1 号被占着时应占 2 号，LogName() = %q", got)
	}
	log.Info().Msg("起来了")
	if _, err := os.Stat(filepath.Join(dir, "runner-2.log")); err != nil {
		t.Fatalf("应写自己的文件: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "runner.log")); !os.IsNotExist(err) {
		t.Fatalf("不该写别的份的文件: %v", err)
	}
	if got := LogName(); got != "runner-2" {
		t.Fatalf("占着的编号不变: %q", got)
	}

	// 别的份退出；本进程重新占位（closeFiles 交还编号）
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}
	closeFiles()
	if got := LogName(); got != "runner" {
		t.Fatalf("1 号空出来后重新占位应拿回 1 号: %q", got)
	}
}

// 不写日志文件时没有目录可占编号：日志名就是组件名，也不建锁目录。
func TestLogName_WithoutFileIsComponent(t *testing.T) {
	t.Cleanup(func() { SetProcess("") })
	SetProcess("runner")
	if got := LogName(); got != "runner" {
		t.Fatalf("LogName() = %q, want runner", got)
	}
}

func TestSlotName(t *testing.T) {
	for n, want := range map[int]string{1: "api", 2: "api-2", 12: "api-12"} {
		if got := slotName("api", n); got != want || !IsLogName(got) {
			t.Errorf("slotName(api, %d) = %q（IsLogName=%v），want %q", n, got, IsLogName(got), want)
		}
	}
}

// newWith 仅供本包单测注入 writer 与显式形态使用，不经 Configure；也不碰全局级别——
// 那是进程级的门，测试里顺手设置会泄漏给后面跑的用例。
func newWith(w io.Writer, env string) zerolog.Logger {
	if env == "development" {
		return zerolog.New(newConsoleWriter(w, true)).With().Timestamp().Logger()
	}
	return zerolog.New(w).With().Timestamp().Logger()
}

// 未经 Configure（单测、加载配置之前）只写标准输出，不落盘：否则会在任意目录留下日志文件。
func TestLoadConfig_UnconfiguredWritesStdoutOnly(t *testing.T) {
	c := loadConfig()
	if c.toFile || !c.toStdout || c.level != zerolog.InfoLevel {
		t.Fatalf("未配置时应只写标准输出、info 级: %+v", c)
	}
}

// 包级 logger 在入口加载配置之前就已建好：输出端须按 Configure 之后的参数构建，而不是
// logger 创建时的参数。
func TestNew_OutputFollowsConfigure(t *testing.T) {
	early := New("pkg-level")

	dir := t.TempDir()
	configureFile(t, dir)
	SetProcess("late-env")
	t.Cleanup(func() { SetProcess("") })

	early.Info().Msg("after env")
	raw, err := os.ReadFile(filepath.Join(dir, "late-env.log")) // #nosec G304 // 测试临时目录
	if err != nil || !strings.Contains(string(raw), "after env") {
		t.Fatalf("先建的 logger 应写入后设定的日志目录: %v %q", err, raw)
	}
}

// 输出端构建（首条日志、SetProcess 之后）与其它 goroutine 的写日志、建 logger 并发安全。
func TestOutput_ConcurrentBuildIsRaceFree(t *testing.T) {
	configureFile(t, t.TempDir())
	SetProcess("race")
	t.Cleanup(func() { SetProcess("") })
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l := New("race")
			l.Info().Int("i", i).Msg("x")
			l.Error().Err(errors.New("e")).Msg("y")
		}()
	}
	wg.Wait()
}

// 日志级别按配置过滤；文件按配置的大小（MiB）轮转。
func TestConfigure_LevelAndRotation(t *testing.T) {
	dir := t.TempDir()
	configureFile(t, dir)
	savedLevel := zerolog.GlobalLevel()
	Configure(Options{Level: "warn", Format: "json", ToFile: true, Dir: dir, MaxSizeBytes: 3 << 20, MaxBackups: 2, MaxAgeDays: 5, Compress: true})
	t.Cleanup(func() { zerolog.SetGlobalLevel(savedLevel) })
	SetProcess("lvl")
	t.Cleanup(func() { SetProcess("") })
	if c := loadConfig(); c.maxSizeMB != 3 || c.maxBackups != 2 || c.maxAgeDays != 5 || !c.compress {
		t.Fatalf("轮转参数未按配置生效: %+v", c)
	}
	l := New("lvl")
	l.Info().Msg("filtered")
	l.Warn().Msg("kept")
	raw, err := os.ReadFile(filepath.Join(dir, "lvl.log")) // #nosec G304 // 测试临时目录
	if err != nil || strings.Contains(string(raw), "filtered") || !strings.Contains(string(raw), "kept") {
		t.Fatalf("warn 级应滤掉 info、保留 warn: %v %q", err, raw)
	}
}

// 控制台只在终端里着色：输出被 systemd / launchd / Windows 服务接管或重定向到文件时，颜色
// 控制码会成为日志里的乱码；NO_COLOR（https://no-color.org）显式关闭着色。
func TestColorful_OnlyOnTerminalAndWithoutNoColor(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
	if colorful(w) {
		t.Fatal("输出到管道时不应着色")
	}
	t.Setenv("NO_COLOR", "1")
	if colorful(os.Stdout) {
		t.Fatal("设置了 NO_COLOR 时不应着色")
	}
}
