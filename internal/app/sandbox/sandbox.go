// Package sandbox 是 sandbox 组件：在本机执行 agent 工具命令的 HTTP 服务。
//
// 单镜像 / 多镜像部署时运行在自建的 Kali 工具镜像里；二进制部署时工具取决于本机安装。
// runner 与 api 经沙盒池（config 的 sandboxes，每台一个地址）加 sandbox.token 调用它：
// runner 在上面执行命令、打通出目标的隧道、释放任务资源，api 经它的文件接口读写任务文件，
// 控制台的组件健康检查经它的盘点接口查工具安装状态。
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/config"
	"github.com/V3teran/liusha/internal/logx"
	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/sandbox/browser"
	"github.com/V3teran/liusha/internal/sandbox/server"
	"github.com/V3teran/liusha/internal/tools/manifest"
)

// ConfigView 是沙盒进程读到的配置：启动流程读的数据目录与日志，runner.url（浏览器流量回灌到
// 哪里），以及沙盒段。liusha sandbox 子命令按它加载配置文件（见 config.View）——多镜像部署里
// 沙盒镜像由部署方本地构建，升级主程序后常常还是旧的，而配置文件随主程序更新。
//
// Run 新读一个键时要加进来：按视角加载时视角之外的键不读，字段是零值。本包的测试守住这一点。
var ConfigView = config.ProcessView("runner.url", "sandbox")

// Run 运行沙盒服务直到 ctx 取消。cfg 须是整份加载的配置（serve），或按 ConfigView 加载的（子命令）。
func Run(ctx context.Context, cfg config.AppConfig) error {
	logger := logx.New("sandbox")
	sc := cfg.Sandbox
	if sc.Token == "" {
		return errors.New("sandbox.token 未配置（环境变量 LIUSHA_SANDBOX_TOKEN）：沙盒执行任意命令，不接受无鉴权运行")
	}
	workspaceDir := cfg.WorkspaceDir()
	if err := os.MkdirAll(workspaceDir, 0o750); err != nil {
		return fmt.Errorf("创建任务工作区 %s: %w", workspaceDir, err)
	}
	shell, err := resolveShell(sc.Shell, systemShellLookup())
	if err != nil {
		return err
	}
	logger.Info().Str("shell", shell).Msg("命令 shell 已就绪")

	runDir, err := runtimeDir(sc.ListenAddr)
	if err != nil {
		return err
	}
	browserScripts, err := browser.Install(runDir, sc.BrowserPython)
	if err != nil {
		return fmt.Errorf("释放浏览器脚本: %w", err)
	}
	browserDir := filepath.Join(runDir, "browser")
	if err := os.MkdirAll(browserDir, 0o700); err != nil {
		return fmt.Errorf("创建浏览器端点目录: %w", err)
	}

	srv := server.New(server.Config{
		Token:          sc.Token,
		WorkspaceDir:   workspaceDir,
		Shell:          shell,
		Tools:          manifest.Default().Names(),
		BrowserBin:     browserScripts.Bin,
		BrowserService: browserScripts.Service,
		BrowserPython:  sc.BrowserPython,
		BrowserDir:     browserDir,
		IngestURL:      strings.TrimRight(cfg.Runner.URL, "/") + sandbox.TrafficIngestPath,
		ViewportWidth:  sc.ViewportWidth,
		ViewportHeight: sc.ViewportHeight,
		Listener:       resolveListener(sc, logger),
	})
	go server.RunWorkspaceSweep(ctx, workspaceDir, sc.WorkspaceRetentionDays)

	logger.Info().Str("addr", sc.ListenAddr).Str("workspace", workspaceDir).Msg("sandbox listening")
	if err := srv.ListenAndServe(ctx, sc.ListenAddr); err != nil {
		return fmt.Errorf("沙盒服务: %w", err)
	}
	logger.Info().Msg("sandbox stopped")
	return nil
}

// runtimeDir 是本实例的运行目录（浏览器脚本、浏览器服务端点），权限 0700，按监听地址区分：
// 同一用户可在同一台机器上运行多个沙盒，同时监听的实例地址必然不同，互不覆盖；同一地址
// 重启沿用原目录，上一实例拉起、仍在运行的浏览器服务继续可用。
func runtimeDir(listenAddr string) (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		base = os.TempDir()
	}
	name := strings.NewReplacer(":", "_", "/", "_", "[", "", "]", "").Replace(listenAddr)
	dir := filepath.Join(base, "liusha", "sandbox-"+name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("创建沙盒运行目录 %s: %w", dir, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil { // #nosec G302 // 目录须有执行位才能进入；0700 只对本用户开放
		return "", fmt.Errorf("设置沙盒运行目录权限: %w", err)
	}
	return dir, nil
}

// resolveListener 解析这台沙盒的对外可达性契约（监听段 + 回连地址），随盘点接口报告给 runner。
// 段格式非法不致命：告警后按未提供处理（沙盒仍可用，只是没有外部回连）。回连地址没配时探测本机
// 默认路由的源地址——这是沙盒所在机器的地址，目标回连的正是它。
func resolveListener(sc config.SandboxConfig, logger zerolog.Logger) sandbox.Listener {
	ports := sc.ListenerPorts
	if _, _, err := sandbox.ParseListenerPorts(ports); err != nil {
		logger.Warn().Err(err).Str("listener_ports", ports).
			Msg("监听段配置非法，对外监听不提供（反弹 shell / 代理不可达）")
		ports = ""
	}
	host := sc.CallbackHost
	if host == "" {
		host = detectCallbackHost()
		switch {
		case host == "":
			logger.Warn().Msg("回连地址自动探测失败（无默认路由？），建议显式配置 sandbox.callback_host")
		case runningInContainer():
			// 容器内探测到的是容器网内地址，外部目标不可达——不能静默报一个看似可信的错地址。
			logger.Warn().Str("detected", host).
				Msg("沙盒在容器内：自动探测的回连地址是容器网内 IP，外部目标不可达——请显式配置 sandbox.callback_host（宿主对目标可达的 IP / 域名）")
		}
	}
	logger.Info().Str("listener_ports", ports).Str("callback_host", host).Msg("对外可达性契约已解析")
	return sandbox.Listener{Ports: ports, CallbackHost: host}
}

// detectCallbackHost 取默认路由的源 IP 作为回连地址默认值。UDP Dial 不发包，仅让内核选路。
// NAT / 多网卡 / 域名 / 容器部署的探测值不正确，须显式配置 callback_host。
func detectCallbackHost() string {
	conn, err := net.Dial("udp", "192.0.2.1:80") // TEST-NET-1：仅选路，不可达也无妨
	if err != nil {
		return ""
	}
	defer func() { _ = conn.Close() }()
	if udp, ok := conn.LocalAddr().(*net.UDPAddr); ok {
		return udp.IP.String()
	}
	return ""
}

func runningInContainer() bool {
	_, err := os.Stat("/.dockerenv")
	return err == nil
}
