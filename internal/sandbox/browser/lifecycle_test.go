package browser

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 清理任务的浏览器端点：不属于运行中服务的端点（连同写了一半的 .json.<进程号>.tmp 残留）删掉，
// 全部清完连任务目录一起删；还有运行中服务时目录留着；空目录名与不存在的任务都不动。
func TestSweepTask_RemovesDeadEndpoints(t *testing.T) {
	dir := t.TempDir()
	writeEndpointPID(t, dir, "task1", "live", 4321)
	writeEndpoint(t, dir, "task1", "dead", freePort(t), "k")
	residue := filepath.Join(TaskDir(dir, "task1"), "ghost.json.99.tmp")
	require.NoError(t, os.WriteFile(residue, []byte(`{"port"`), 0o600))

	SweepTask(dir, "task1", func(identity string) bool { return identity == "live" })

	assert.FileExists(t, filepath.Join(TaskDir(dir, "task1"), "live.json"), "运行中服务的端点应保留")
	for _, gone := range []string{"dead.json", "ghost.json.99.tmp"} {
		_, err := os.Stat(filepath.Join(TaskDir(dir, "task1"), gone))
		assert.True(t, os.IsNotExist(err), "%s 应被清掉: %v", gone, err)
	}
	assert.DirExists(t, TaskDir(dir, "task1"), "仍有运行中服务时任务目录应保留")

	// 全部不 live：任务目录一起删
	SweepTask(dir, "task1", func(string) bool { return false })
	_, err := os.Stat(TaskDir(dir, "task1"))
	assert.True(t, os.IsNotExist(err), "没有运行中服务时任务目录应删除: %v", err)

	// 不存在的任务与空目录名都不动
	SweepTask(dir, "no-such-task", func(string) bool { panic("不应读到任何身份") })
	SweepTask("", "task1", func(string) bool { panic("空目录名应直接返回") })
}

// 删除单个端点：删过再删（服务退出时的清理与任务释放可能各删一次）也无害。
func TestRemoveEndpoint_IsIdempotent(t *testing.T) {
	dir := t.TempDir()
	writeEndpoint(t, dir, "task1", "default", freePort(t), "k")
	RemoveEndpoint(dir, "task1", "default")
	_, err := os.Stat(filepath.Join(TaskDir(dir, "task1"), "default.json"))
	require.True(t, os.IsNotExist(err), "端点应已删除")
	RemoveEndpoint(dir, "task1", "default") // 再删一次：不存在不算错
}

// 落盘失败如实报错：目录建不出、脚本或包装脚本写不进，各自给出可读的原因。
func TestInstall_ReportsWriteFailures(t *testing.T) {
	// 目录建不出：释放位置被一个普通文件占着。
	blocked := filepath.Join(t.TempDir(), "占位")
	require.NoError(t, os.WriteFile(blocked, []byte("x"), 0o600))
	_, err := Install(blocked, "python")
	require.Error(t, err, "目录建不出应报错")
	assert.Contains(t, err.Error(), "创建浏览器脚本目录")

	// 脚本写不进：client.py 的位置被同名目录占着。
	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "client.py"), 0o750))
	_, err = Install(dir, "python")
	require.Error(t, err, "脚本写不进应报错")
	assert.Contains(t, err.Error(), "释放 client.py")

	// 包装脚本写不进：bin/browser-use 的位置被同名目录占着。
	dir2 := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir2, "bin", "browser-use"), 0o750))
	_, err = Install(dir2, "python")
	require.Error(t, err, "包装脚本写不进应报错")
	assert.Contains(t, err.Error(), "生成 browser-use 包装脚本")
}

// 能力探测：解释器在而依赖不全时如实判为未安装，说明里带上解释器名。
// （Installed=true 需要真装了 browser-use 的环境，探测成功路径不在此锁。）
func TestProbe_MissingBrowserDependencies(t *testing.T) {
	python := testPython(t)
	st := Probe(t.Context(), python)
	if st.Installed {
		t.Skip("本机装齐了浏览器服务依赖，探测不出缺依赖的路径")
	}
	assert.False(t, st.Installed)
	assert.NotEmpty(t, st.Detail, "未安装应说明缺什么")
	assert.Contains(t, st.Detail, python, "说明应带上解释器名")
}

// 任务没有端点（目录不存在）：关闭无事发生，会话数为 0、不报错。
func TestReleaseTask_MissingTaskDirIsNoop(t *testing.T) {
	n, err := ReleaseTask(t.Context(), t.TempDir(), "no-such-task")
	require.NoError(t, err)
	assert.Zero(t, n)
	// 端点目录未配置（dir 为空）：浏览器能力没启用，同样无事发生。
	n, err = ReleaseTask(t.Context(), "", "task1")
	require.NoError(t, err)
	assert.Zero(t, n)
}

// 任务 ID 进不了匹配模式（不含路径安全字符的 ID 会让通配失败）：如实报错，不悄悄当没有会话。
func TestReleaseTask_ReportsBadGlobPattern(t *testing.T) {
	_, err := ReleaseTask(t.Context(), t.TempDir(), "task[1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "列出浏览器会话")
}

// 服务没就绪就退出留下的半截端点文件（不是合法 JSON 或端口非正）：清掉即可，不算失败。
func TestReleaseTask_RemovesHalfWrittenEndpoint(t *testing.T) {
	dir := t.TempDir()
	half := filepath.Join(TaskDir(dir, "task1"), "half.json")
	require.NoError(t, os.MkdirAll(TaskDir(dir, "task1"), 0o700))
	require.NoError(t, os.WriteFile(half, []byte(`{"port": 0, "ke`), 0o600))

	n, err := ReleaseTask(t.Context(), dir, "task1")
	require.NoError(t, err)
	assert.Zero(t, n, "半截端点不算关掉的会话")
	_, statErr := os.Stat(half)
	assert.True(t, os.IsNotExist(statErr), "半截端点应被清掉")
}

// 端点文件读不了（比如残留成目录）：按服务已退出处理，不报错。
func TestReleaseTask_UnreadableEndpointIsTreatedAsGone(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(TaskDir(dir, "task1"), "stuck.json"), 0o700))

	n, err := ReleaseTask(t.Context(), dir, "task1")
	require.NoError(t, err)
	assert.Zero(t, n)
}

// 服务连上但在回包前断掉（收到复位）：这次关闭如实报错，同任务的其余会话照常关闭。
func TestReleaseTask_ReportsUnresponsiveService(t *testing.T) {
	dir := t.TempDir()
	// 回包前就断开的服务：等客户端的请求到达（落进本端未读缓冲）再带复位关闭——SO_LINGER 0
	// 只在有待收/待发数据时发 RST，否则是干净 FIN，客户端会误以为服务正常退出。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
			if tcp, ok := conn.(*net.TCPConn); ok {
				_ = tcp.SetLinger(0)
			}
			_ = conn.Close()
		}
	}()
	writeEndpoint(t, dir, "task1", "broken", ln.Addr().(*net.TCPAddr).Port, "k")

	ok := fakeService(t, dir, "task1", "default", `{"stdout":"ok\n","stderr":"","code":0}`)
	n, err := ReleaseTask(t.Context(), dir, "task1")
	require.Error(t, err, "关不掉的会话应报错")
	assert.Contains(t, err.Error(), "broken.json", "错误应指明是哪个身份")
	// 对端强断连接的错误文案按平台不同：类 Unix 报 reset，Windows 报 forcibly closed
	assert.Regexp(t, `reset|forcibly closed`, err.Error())
	assert.Equal(t, 1, n, "只有照常关闭的那个会话计入")
	assert.Equal(t, "reset", (<-ok)["sub"], "其余会话照常收到 reset")
	_, statErr := os.Stat(filepath.Join(TaskDir(dir, "task1"), "broken.json"))
	assert.NoError(t, statErr, "关不掉的端点不删（服务可能还在）")
}

// 服务回的不是协议的 JSON（比如换了实现）：连接还在就当作服务在，不删端点、计入关闭数。
func TestReleaseTask_GarbageReplyStillCountsClosed(t *testing.T) {
	dir := t.TempDir()
	garbage := fakeService(t, dir, "task1", "default", "不是 JSON 的回包\n")
	n, err := ReleaseTask(t.Context(), dir, "task1")
	require.NoError(t, err)
	assert.Equal(t, 1, n, "认不出回包但连接在：按服务在处理")
	assert.Equal(t, "reset", (<-garbage)["sub"])
	_, statErr := os.Stat(filepath.Join(TaskDir(dir, "task1"), "default.json"))
	assert.NoError(t, statErr, "端点不应被删")
}

// 解释器在、包装脚本也合法：Install 释放的脚本可执行（冒烟，不依赖 Python 的浏览器库）。
// 本机没有 Python 时脚本测试已各自跳过，这里不再重复。
func TestInstall_WrapperUsesConfiguredInterpreter(t *testing.T) {
	dir := t.TempDir()
	bin, err := Install(dir, "/usr/bin/true")
	require.NoError(t, err)
	b, err := os.ReadFile(filepath.Join(bin.Bin, Command))
	require.NoError(t, err)
	assert.Contains(t, string(b), "/usr/bin/true", "包装脚本应以配置的解释器运行客户端")
	assert.Contains(t, string(b), filepath.ToSlash(filepath.Join(dir, "client.py")))
	if _, err := exec.LookPath("sh"); err == nil {
		out, err := exec.Command("sh", filepath.Join(bin.Bin, Command)).CombinedOutput() // #nosec G204 // 测试内生成的脚本
		assert.NoError(t, err, "包装脚本应能被 sh 执行: %s", out)
	}
}
