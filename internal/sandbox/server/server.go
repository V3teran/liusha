// Package server 实现沙盒服务（liusha sandbox）的 HTTP 端点。
//
//	GET  /healthz              健康检查（无需令牌）
//	POST /exec                 以配置的 POSIX shell 执行一条命令（$OUTPUT_DIR 产物作为附件返回）
//	GET  /tools                工具清单中各 CLI 工具与浏览器能力的安装状态
//	POST /tasks/{id}/release   结束任务遗留的全部进程组、浏览器会话与隧道（请求方的 run 已被接手时不动）
//	CONNECT <host:port>        打通到目标的隧道：发往目标的流量从沙盒出去（见 tunnel.go）
//	/files/*                   任务文件的读写（api 的文件面经它，见 files.go）
//
// /exec、隧道与释放都以 run 的名义发出（run ID 与序号必填），沙盒按序号给每个任务立栅栏（见 fence.go）。
//
// 除 /healthz 外都要求 Authorization: Bearer <令牌>。
//
// 另有一个只供本机任务进程使用的回环接口（见 localAPI）：浏览器客户端经它启停浏览器服务，
// 浏览器服务经它回灌流量，沙盒带令牌转发给 runner。令牌只在沙盒进程内，不进入任何进程的环境。
package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/V3teran/liusha/internal/sandbox"
)

// 附件上限：单文件不限（视口截图 200KB+、复杂页 1-2MB 都合理），
// 仅总量 10MB + 数量 5 兜底，防一次返回巨量文件撑爆 HTTP 响应。
const (
	maxTotalSize = 10 * 1024 * 1024
	maxFileCount = 5
)

// Config 是沙盒服务参数。
type Config struct {
	// Token 是共享密钥：调用方须携带它；沙盒转发浏览器流量给 runner 时也用它。
	Token string
	// WorkspaceDir 是任务工作区根目录（<根>/<批次>/<任务>/{work,out,state}）。
	WorkspaceDir string
	// Shell 是执行命令的 POSIX shell（可执行文件路径）。
	Shell string
	// Tools 是工具清单中的 CLI 工具名（GET /tools 的探测范围）。
	Tools []string
	// BrowserBin 是浏览器包装脚本所在目录，加到命令 PATH 最前；BrowserPython 是其解释器（能力探测用）。
	BrowserBin    string
	BrowserPython string
	// BrowserService 是浏览器服务脚本：沙盒按需以 BrowserPython 启动它（见 browserServices）。
	BrowserService string
	// BrowserDir 是浏览器服务的端点文件目录（每个身份一个，见 browser 包），须只对本用户开放。
	BrowserDir string
	// IngestURL 是浏览器抓到的流量回灌 runner 的地址；空 = 不回灌。
	IngestURL string
	// ViewportWidth/Height 是浏览器视口尺寸。
	ViewportWidth  int
	ViewportHeight int
	// Listener 是这台沙盒的对外可达性（监听段与回连地址），随盘点接口报告给 runner。
	Listener sandbox.Listener
}

// Server 是沙盒服务。
type Server struct {
	cfg       Config
	mux       *http.ServeMux
	procs     *taskProcesses
	inventory *inventoryCache
	// local 是本机接口（ListenAndServe 启动它之后才有地址）。
	local    localAPI
	browsers *browserServices
	// taskLocks 串行化同一任务的 run 栅栏推进与释放（见 fence.go）。
	taskLocks *taskLocks
	// tunnels 是开着的隧道，任务释放时断开该任务的（见 tunnel.go）。
	tunnels *tunnelSet
	// files 是任务文件接口用的工作区（见 files.go）。
	files fileStore
	// browsersPath 是本机已装浏览器内核的位置：命令的 HOME 指向任务状态目录，按 HOME 推算
	// 的缺省位置会漂到每个任务各一份（每个任务重新下载内核）。沙盒按自身环境解析后显式注入。
	browsersPath string
}

// New 构造沙盒服务。
func New(cfg Config) *Server {
	s := &Server{
		cfg:          cfg,
		mux:          http.NewServeMux(),
		procs:        newTaskProcesses(),
		browsersPath: browsersPath(),
		local:        localAPI{key: newLocalKey()},
		browsers:     newBrowserServices(),
		taskLocks:    newTaskLocks(),
		tunnels:      newTunnelSet(),
	}
	s.inventory = newInventoryCache(s.probeInventory)
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.Handle("POST /exec", s.requireToken(http.HandlerFunc(s.handleExec)))
	s.mux.Handle("GET /tools", s.requireToken(http.HandlerFunc(s.handleTools)))
	s.mux.Handle("POST /tasks/{id}/release", s.requireToken(http.HandlerFunc(s.handleRelease)))
	s.routeFiles()
	return s
}

// Handler 返回 HTTP 处理器（测试与自定义 http.Server 用）。CONNECT 没有路径，不经路由表：
// 带令牌的转去打隧道。
func (s *Server) Handler() http.Handler {
	tunnel := s.requireToken(http.HandlerFunc(s.handleTunnel))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			tunnel.ServeHTTP(w, r)
			return
		}
		s.mux.ServeHTTP(w, r)
	})
}

// ListenAndServe 监听 addr 与本机接口直到 ctx 取消，然后优雅关闭（10s 超时）。
//
// 不设 ReadTimeout/WriteTimeout：命令可长达数十分钟，HTTP 同步长连接由调用方按命令超时兜底。
func (s *Server) ListenAndServe(ctx context.Context, addr string) error {
	servers := []*http.Server{{Addr: addr, Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}}
	listeners := []net.Listener{nil}
	// 本机接口先于主服务就绪：命令环境里要带上它的地址。
	ln, err := listenLocal()
	if err != nil {
		return err
	}
	s.local.url = "http://" + ln.Addr().String()
	servers = append(servers, &http.Server{Handler: s.localHandler(), ReadHeaderTimeout: 10 * time.Second})
	listeners = append(listeners, ln)

	serveErr := make(chan error, len(servers))
	for i, srv := range servers {
		go func() {
			if listeners[i] == nil {
				serveErr <- srv.ListenAndServe()
				return
			}
			serveErr <- srv.Serve(listeners[i])
		}()
	}

	var runErr error
	select {
	case <-ctx.Done():
	case err := <-serveErr:
		runErr = fmt.Errorf("http server: %w", err)
	}
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	for _, srv := range servers {
		if err := srv.Shutdown(shutdownCtx); err != nil && runErr == nil {
			runErr = fmt.Errorf("graceful shutdown: %w", err)
		}
	}
	// 隧道是接管了的连接，http.Server 的关闭管不到它们
	s.tunnels.closeAll()
	// 文件接口持有的工作区根句柄：开着时 Windows 不允许删掉或改名那个目录
	if err := s.Close(); err != nil && runErr == nil {
		runErr = fmt.Errorf("close workspace: %w", err)
	}
	return runErr
}

// browsersPath 解析浏览器内核位置：已显式设置的照用，否则取本机用户缓存目录下的缺省位置
// （与浏览器库按沙盒自身环境推算的结果一致）。
func browsersPath() string {
	if v := os.Getenv("PLAYWRIGHT_BROWSERS_PATH"); v != "" {
		return v
	}
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "ms-playwright")
}

// requireToken 校验 Bearer 令牌（常量时间比较，不泄露前缀匹配长度）。
func (s *Server) requireToken(next http.Handler) http.Handler {
	want := []byte(s.cfg.Token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || len(want) == 0 || subtle.ConstantTimeCompare([]byte(got), want) != 1 {
			writeError(w, http.StatusUnauthorized, "令牌无效")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleTools(w http.ResponseWriter, r *http.Request) {
	inv, err := s.inventory.get(r.Context())
	if err != nil {
		// 只有请求方在首次探测结束前放弃时才会走到这里，响应已无人接收
		return
	}
	inv.ProtocolVersion = sandbox.ProtocolVersion
	inv.WorkspaceDir = sandbox.AgentPath(s.cfg.WorkspaceDir)
	inv.Listener = s.cfg.Listener
	writeJSON(w, http.StatusOK, inv)
}

// writeError 写 plain text 错误响应。响应体只由服务端自己的错误文本拼成（不带请求输入），
// Content-Type 是 text/plain，不当作能被渲染的 HTML。
//
//nolint:gosec // G705：响应体是 text/plain 的服务端消息，不是 HTML
func writeError(w http.ResponseWriter, code int, format string, args ...any) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(code)
	_, _ = fmt.Fprintf(w, format, args...)
}

// writeJSON 写 JSON 响应。
func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
