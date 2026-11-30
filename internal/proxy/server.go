package proxy

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	stdlog "log"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/config"
	"github.com/V3teran/liusha/internal/filter"
)

// SnapshotPublisher 抽象快照发布行为，便于单元测试不依赖 Redis（生产实现 XADD）。
type SnapshotPublisher interface {
	Publish(ctx context.Context, snap *TrafficSnapshot) error
}

// filterState 是 proxy_filter 组的运行期快照：过滤链 + 两个 body 上限一并原子替换。
// 三者同属 proxy_filter 分组 KV，热改时整体换入，避免链与上限撕裂（半旧半新）。
type filterState struct {
	filter               *filter.TrafficFilter
	maxRequestBodyBytes  int
	maxResponseBodyBytes int
}

const (
	// readHeaderTimeout / idleTimeout 约束客户端连接（外层与隧道内同一口径）：读完请求头的时限与
	// 两个请求之间的空闲时限。不设整体读写时限——上传、下载、SSE 都是流式的，时长没有上限。
	readHeaderTimeout = 30 * time.Second
	idleTimeout       = 2 * time.Minute
	// dialTimeout / upstreamTLSHandshakeTimeout 约束连目标：连不上的目标及早报 502。
	dialTimeout                 = 10 * time.Second
	upstreamTLSHandshakeTimeout = 10 * time.Second
	// shutdownGrace 是停止时等在途的普通请求完成的时限；到时与隧道一并强制关闭。
	shutdownGrace = 5 * time.Second
	// publishTimeout 是发布一条快照（XADD）的时限：Redis 卡住不能拖住转发。
	publishTimeout = 5 * time.Second
)

// Server 是进程内的 MITM 代理：只用标准库实现。
//
//   - 外层监听收两种请求：绝对 URI 的 HTTP 请求直接转发；CONNECT 劫持连接建隧道（tunnel.go）——
//     隧道里是 TLS 就用根证书即时签发的站点证书解密，是明文 HTTP 就直接解析，其余原样转发字节。
//   - 转发经 httputil.ReverseProxy：请求体与响应体都边读边转发，逐跳头、协议升级、trailer 由它处理。
//   - 过滤链判定通过的交换，经有界的 bodyCapture 采两端消息体的前缀，组装快照发布到 Stream
//     （forward.go）；切窗、落库、建任务都在消费端。
type Server struct {
	publisher  SnapshotPublisher
	listenAddr string
	certDir    string
	source     string // 'external' / 'internal'，注入到每条 snapshot 用于 ingestor 分流
	logger     zerolog.Logger
	ca         CA
	leaves     *leafIssuer
	dialer     *net.Dialer
	proxy      *httputil.ReverseProxy

	filterState atomic.Pointer[filterState] // proxy_filter 组热改：proxy 组件订阅失效后 SwapFilter 原子换入
	// lastRequest 是最近收到请求的时刻（UnixNano，0 = 尚未收到）：被过滤掉的请求也算，
	// 用来判断客户端是否已经把代理指到这里。
	lastRequest atomic.Int64

	stopCh chan struct{} // Stop 关闭它，通知正在服务的 Serve 收尾

	mu      sync.Mutex
	stopped bool            // Stop 过：之后不再服务
	base    context.Context // 服务 ctx：在途请求与隧道都从它派生，收尾时取消
	done    chan struct{}   // Serve 登记时建、返回时关；nil = 没有在服务
	closing bool            // 进入收尾后不再接新的隧道
	tunnels sync.WaitGroup  // 在途隧道：收尾时等它们关完
}

// ServerDeps 注入服务依赖；ListenAddr（MITM 代理的监听地址）与 CertDir（根证书目录）必填。
// Source 必填——按入口区分 'external'（代理入口）/ 'internal'（agent 工具入口）；
// ingestor 据此决定是否触发代理流量分析。
type ServerDeps struct {
	Filter     *filter.TrafficFilter
	Publisher  SnapshotPublisher
	Cfg        config.ProxyConfig
	ListenAddr string
	CertDir    string
	Source     string // 必填：'external' / 'internal'
	Logger     zerolog.Logger
}

// NewServer 构造 MITM 代理；根证书见 EnsureCA。监听在 Run / Serve 时才开始。
func NewServer(deps ServerDeps) (*Server, error) {
	if deps.Filter == nil {
		return nil, errors.New("proxy.NewServer: Filter 必填")
	}
	if deps.Publisher == nil {
		return nil, errors.New("proxy.NewServer: Publisher 必填")
	}
	listenAddr := strings.TrimSpace(deps.ListenAddr)
	certDir := strings.TrimSpace(deps.CertDir)
	if listenAddr == "" || certDir == "" {
		return nil, errors.New("proxy.NewServer: ListenAddr 与 CertDir 必填")
	}
	source := strings.TrimSpace(deps.Source)
	if source != "external" && source != "internal" {
		return nil, fmt.Errorf("proxy.NewServer: Source 必填且必须是 'external' 或 'internal'（实际值 %q）", deps.Source)
	}
	if err := os.MkdirAll(certDir, 0o750); err != nil {
		return nil, fmt.Errorf("创建证书目录 %s 失败: %w", certDir, err)
	}
	ca, replaced, err := EnsureCA(certDir)
	if err != nil {
		return nil, fmt.Errorf("准备根证书: %w", err)
	}
	if replaced {
		deps.Logger.Warn().Str("cert_dir", certDir).Str("fingerprint", ca.Fingerprint).
			Msg("根证书已更换为永久有效的新证书，客户端需要重新安装（控制台「代理接入」下载）")
	}
	leaves, err := newLeafIssuer(ca)
	if err != nil {
		return nil, err
	}

	srv := &Server{
		publisher:  deps.Publisher,
		listenAddr: listenAddr,
		certDir:    certDir,
		source:     source,
		logger:     deps.Logger,
		ca:         ca,
		leaves:     leaves,
		// 系统解析：hosts 文件、容器内置 DNS、VPN 分域解析都与发起请求的浏览器一致。
		dialer: &net.Dialer{Timeout: dialTimeout},
		stopCh: make(chan struct{}),
	}
	srv.filterState.Store(&filterState{
		filter:               deps.Filter,
		maxRequestBodyBytes:  deps.Cfg.MaxRequestBodyBytes,
		maxResponseBodyBytes: deps.Cfg.MaxResponseBodyBytes,
	})
	srv.proxy = &httputil.ReverseProxy{
		Rewrite:        srv.rewrite,
		ModifyResponse: srv.modifyResponse,
		ErrorHandler:   srv.forwardError,
		Transport:      newUpstreamTransport(srv.dialer),
		FlushInterval:  -1, // 每次写都立即推给客户端：SSE、长轮询、流式下载不被缓冲
		ErrorLog:       srv.debugLog(),
	}
	return srv, nil
}

// newUpstreamTransport 是连目标的 Transport。
func newUpstreamTransport(d *net.Dialer) *http.Transport {
	return &http.Transport{
		// 不走环境变量里的代理：目标常在内网或本机，经别的代理出站会连不到或连错。
		Proxy:       nil,
		DialContext: d.DialContext,
		// 测试目标常为老旧或自签服务：不校验证书，并接受 TLS 1.0 起的版本。客户端信任的是本代理
		// 签发的证书，校验上游证书挡下的只会是要测的目标本身。
		TLSClientConfig:     &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS10}, //nolint:gosec // 见上
		TLSHandshakeTimeout: upstreamTLSHandshakeTimeout,
		// 每次交换用一条新的上游连接、交换完即关：同一条连接上不会混进别的客户端或别的会话的请求
		// （按连接保存状态的认证、粘性会话都依赖这一点）。
		DisableKeepAlives: true,
		// 不替客户端协商压缩、也不替它解压：客户端收到的就是目标发出的字节。
		DisableCompression: true,
	}
}

// CA 返回代理正在使用的根证书。
func (s *Server) CA() CA { return s.ca }

// LastRequestAt 返回最近收到请求的时刻；尚未收到过请求时为零值。
func (s *Server) LastRequestAt() time.Time {
	if ns := s.lastRequest.Load(); ns != 0 {
		return time.Unix(0, ns)
	}
	return time.Time{}
}

func (s *Server) markRequest() { s.lastRequest.Store(time.Now().UnixNano()) }

// SwapFilter 原子换入新的过滤链 + body 上限（proxy_filter 组热改）。
// 换入后下一条流量即走新规则，进行中的流量仍用其开始时的快照，无锁无撕裂。
func (s *Server) SwapFilter(f *filter.TrafficFilter, maxReqBody, maxRespBody int) {
	s.filterState.Store(&filterState{
		filter:               f,
		maxRequestBodyBytes:  maxReqBody,
		maxResponseBodyBytes: maxRespBody,
	})
}

// Run 在 ListenAddr 上监听并服务，直到 ctx 取消（返回 ctx.Err()）或 Stop（返回 nil）。
func (s *Server) Run(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", s.listenAddr)
	if err != nil {
		return fmt.Errorf("监听 %s: %w", s.listenAddr, err)
	}
	s.logger.Info().Str("addr", ln.Addr().String()).Str("cert_dir", s.certDir).Msg("MITM 代理已启动")
	return s.Serve(ctx, ln)
}

// Serve 在已建好的监听器上服务，语义同 Run；返回前监听器已关闭、在途隧道已收尾。
// 一个 Server 只服务一次；已经 Stop 过的不再服务（关掉交来的监听器、立即返回）。
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	// 在途请求与隧道的 ctx 都从 base 派生：收尾时取消它，转发中的上游调用随之中止。
	base, cancelBase := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelBase()

	// 与 Stop 在同一把锁里判定：要么 Stop 先到、这里不再服务，要么这里先登记、Stop 等它收尾。
	s.mu.Lock()
	if stopped, serving := s.stopped, s.done != nil; stopped || serving {
		s.mu.Unlock()
		_ = ln.Close()
		if stopped {
			return nil
		}
		return errors.New("proxy.Server: 已经在服务，不能再次 Serve")
	}
	done := make(chan struct{})
	s.done, s.base = done, base
	s.mu.Unlock()
	defer close(done)

	srv := s.newHTTPServer(base, http.HandlerFunc(s.serveProxy))
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()

	var err error
	select {
	case <-ctx.Done():
		err = ctx.Err()
	case <-s.stopCh:
	case err = <-served:
		served = nil
	}
	s.shutdown(srv, cancelBase)
	if served != nil {
		if serveErr := <-served; err == nil {
			err = serveErr // 收尾后的正常返回是 ErrServerClosed，下面归零
		}
	}
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return err
}

// shutdown 关监听器、等在途的普通请求（至多 shutdownGrace），再中止其余的并关掉全部隧道。
// http.Server 的 Shutdown 不管被劫持的连接，隧道由它们自己挂在 base 上的关闭钩子收尾。
func (s *Server) shutdown(srv *http.Server, cancelBase context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	_ = srv.Shutdown(ctx)
	cancel()
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
	cancelBase()
	_ = srv.Close()
	s.tunnels.Wait()
}

// serviceContext 返回服务 ctx（隧道的生命周期挂在它上面）。请求只在 Serve 登记之后才会到达。
func (s *Server) serviceContext() context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.base
}

// Stop 停止服务并等它收尾完毕（监听器已关、隧道已断）。可重复调用；没有在服务时立即返回。
func (s *Server) Stop() {
	s.mu.Lock()
	if !s.stopped {
		s.stopped = true
		close(s.stopCh)
	}
	done := s.done
	s.mu.Unlock()
	if done != nil {
		<-done
	}
}

// newHTTPServer 构造外层与隧道内共用口径的 http.Server。
func (s *Server) newHTTPServer(base context.Context, h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		BaseContext:       func(net.Listener) context.Context { return base },
		ErrorLog:          s.debugLog(),
		// 「OPTIONS *」也是要转发的流量，不由服务器自行应答。
		DisableGeneralOptionsHandler: true,
	}
}

// serveProxy 处理外层监听上的请求：CONNECT 建隧道，绝对 URI 直接转发。其余不是代理请求——
// 指向代理自己的请求若被当成转发目标会形成回环，一律 400。
func (s *Server) serveProxy(w http.ResponseWriter, r *http.Request) {
	s.markRequest()
	switch {
	case r.Method == http.MethodConnect:
		s.handleConnect(w, r)
	case r.URL.IsAbs() && (r.URL.Scheme == "http" || r.URL.Scheme == "https") && r.URL.Host != "":
		s.forward(w, r, r.URL)
	default:
		http.Error(w, "不是代理请求：请求行须为绝对 URI（http:// 或 https://）或 CONNECT", http.StatusBadRequest)
	}
}

// debugLog 把标准库服务器与 ReverseProxy 的内部日志（连接被重置、握手失败之类）记成 debug。
func (s *Server) debugLog() *stdlog.Logger {
	return stdlog.New(debugWriter{s.logger}, "", 0)
}

type debugWriter struct{ logger zerolog.Logger }

func (w debugWriter) Write(p []byte) (int, error) {
	w.logger.Debug().Msg(strings.TrimSpace(string(p)))
	return len(p), nil
}
