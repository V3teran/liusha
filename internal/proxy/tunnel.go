package proxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"
)

const (
	// tunnelSniffTimeout 是 CONNECT 成功后等客户端第一个字节的时限。TLS 与 HTTP 都是客户端先说话，
	// 这一刻就能分辨；等不到说明是服务端先说话的协议（SSH、SMTP、数据库……），按原样转发字节处理。
	tunnelSniffTimeout = 2 * time.Second
	// clientTLSHandshakeTimeout 是与客户端完成 TLS 握手的时限。
	clientTLSHandshakeTimeout = 10 * time.Second
	// tlsRecordHandshake 是 TLS 握手记录的首字节（RFC 8446 §5.1 ContentType.handshake）。
	tlsRecordHandshake = 0x16
)

// handleConnect 劫持 CONNECT 连接建隧道，按隧道里客户端说的第一个字节分流：
//   - TLS 握手：用根证书即时签发的站点证书终止 TLS，解密后按 HTTP 处理；
//   - 大写字母（HTTP 方法）：明文 HTTP；
//   - 其余：不解析，原样双向转发字节到 CONNECT 目标，不采集。
//
// 隧道里的请求一律连 CONNECT 目标（authority），Host 头原样转发、不用来选目标。
func (s *Server) handleConnect(w http.ResponseWriter, r *http.Request) {
	authority := r.Host // CONNECT 的请求目标就是 authority（主机:端口）
	if _, port, err := net.SplitHostPort(authority); err != nil || port == "" {
		http.Error(w, "CONNECT 的目标须为 主机:端口", http.StatusBadRequest)
		return
	}
	if !s.holdTunnel() {
		http.Error(w, "代理正在停止", http.StatusServiceUnavailable)
		return
	}
	defer s.tunnels.Done()

	conn, brw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		s.logger.Debug().Err(err).Str("authority", authority).Msg("劫持 CONNECT 连接失败")
		return
	}
	defer func() { _ = conn.Close() }()
	// 劫持的连接不归 http.Server 管：隧道的生命周期挂在代理的服务 ctx 上，停止时由这个钩子关闭。
	// 不用请求的 ctx——劫持后经服务器的读端出一次错（如下面窥探的超时）它就会被取消。
	ctx := s.serviceContext()
	stopClosing := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopClosing()

	if _, err := conn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		return
	}
	// 先取走劫持时服务器已缓冲的字节，之后直接读连接：不再经服务器的读端。
	var buffered []byte
	if n := brw.Reader.Buffered(); n > 0 {
		head, _ := brw.Peek(n)
		buffered = append([]byte(nil), head...)
	}
	br := bufio.NewReader(io.MultiReader(bytes.NewReader(buffered), conn))
	client := &peekedConn{Conn: conn, r: br}
	_ = conn.SetReadDeadline(time.Now().Add(tunnelSniffTimeout))
	first, err := br.Peek(1)
	_ = conn.SetReadDeadline(time.Time{})
	var netErr net.Error
	switch {
	case err != nil && errors.As(err, &netErr) && netErr.Timeout():
		// 超时说明一个字节也没收到；不能再经 br 读——它会把这次超时再交给下一次读一遍。
		s.relay(ctx, conn, authority)
	case err != nil:
		return
	case first[0] == tlsRecordHandshake:
		s.serveTLSTunnel(ctx, client, authority)
	case first[0] >= 'A' && first[0] <= 'Z':
		s.serveTunnel(ctx, client, "http", authority)
	default:
		s.relay(ctx, client, authority)
	}
}

// holdTunnel 登记一条在途隧道；代理已进入收尾时拒绝（收尾要等全部隧道关完）。
func (s *Server) holdTunnel() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return false
	}
	s.tunnels.Add(1)
	return true
}

// serveTLSTunnel 与客户端完成 TLS 握手后按 HTTPS 服务隧道。证书按 SNI 签发，客户端没发 SNI
// （按 IP 访问时）取 CONNECT 主机。ALPN 只给 http/1.1：隧道内按 HTTP/1.1 解析与转发。
func (s *Server) serveTLSTunnel(ctx context.Context, client net.Conn, authority string) {
	connectHost, _, _ := net.SplitHostPort(authority)
	tlsConn := tls.Server(client, &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"http/1.1"},
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if hello.ServerName != "" {
				return s.leaves.certificate(hello.ServerName)
			}
			return s.leaves.certificate(connectHost)
		},
	})
	hctx, cancel := context.WithTimeout(ctx, clientTLSHandshakeTimeout)
	err := tlsConn.HandshakeContext(hctx)
	cancel()
	if err != nil {
		s.logger.Debug().Err(err).Str("authority", authority).
			Msg("与客户端的 TLS 握手失败（客户端可能没有信任根证书）")
		return
	}
	s.serveTunnel(ctx, tlsConn, "https", authority)
}

// serveTunnel 用一台只服务这一条连接的 http.Server 处理隧道里的请求，直到连接关闭。
func (s *Server) serveTunnel(ctx context.Context, conn net.Conn, scheme, authority string) {
	target := url.URL{Scheme: scheme, Host: urlHost(scheme, authority)}
	srv := s.newHTTPServer(ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.markRequest()
		if r.Method == http.MethodConnect {
			http.Error(w, "隧道内不支持再次 CONNECT", http.StatusBadRequest)
			return
		}
		u := *r.URL
		u.Scheme, u.Host = target.Scheme, target.Host
		s.forward(w, r, &u)
	}))
	_ = srv.Serve(newSingleConnListener(conn))
}

// urlHost 把 authority 写成 URL 的主机部分：去掉协议的缺省端口（https 的 443、http 的 80），
// 与客户端在 URL 里的写法一致——快照的主机、凭证库的键都按它区分。
func urlHost(scheme, authority string) string {
	host, port, err := net.SplitHostPort(authority)
	if err != nil {
		return authority
	}
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		if ip := net.ParseIP(host); ip != nil && ip.To4() == nil {
			return "[" + host + "]"
		}
		return host
	}
	return authority
}

// relay 原样双向转发字节到 CONNECT 目标。一个方向读到结尾就对另一端半关闭写，两个方向都结束
// 才返回；代理停止（ctx 取消）时两端一起关。
func (s *Server) relay(ctx context.Context, client net.Conn, authority string) {
	upstream, err := s.dialer.DialContext(ctx, "tcp", authority)
	if err != nil {
		s.logger.Debug().Err(err).Str("authority", authority).Msg("隧道连接目标失败")
		return
	}
	defer func() { _ = upstream.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = client.Close(); _ = upstream.Close() })
	defer stop()

	done := make(chan struct{}, 2)
	pipe := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		closeWrite(dst)
		done <- struct{}{}
	}
	go pipe(upstream, client)
	go pipe(client, upstream)
	<-done
	<-done
}

// closeWrite 半关闭连接的写方向（TCP FIN），对端据此知道这一方向的数据结束了。
func closeWrite(c net.Conn) {
	if pc, ok := c.(*peekedConn); ok {
		c = pc.Conn
	}
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
}

// peekedConn 经窥探用过的读端读：先交出劫持时已缓冲与窥探过的字节，再读连接本身。
type peekedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *peekedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// singleConnListener 把一条连接交给 http.Server：第一次 Accept 交出连接，之后阻塞到这条连接被
// 关闭再报监听已关——Serve 因此在连接结束时才返回。
type singleConnListener struct {
	conn   net.Conn
	once   sync.Once // 交出连接
	closed chan struct{}
	shut   sync.Once
}

func newSingleConnListener(conn net.Conn) *singleConnListener {
	l := &singleConnListener{closed: make(chan struct{})}
	l.conn = &closeNotifyConn{Conn: conn, onClose: l.close}
	return l
}

func (l *singleConnListener) Accept() (net.Conn, error) {
	var c net.Conn
	l.once.Do(func() { c = l.conn })
	if c != nil {
		return c, nil
	}
	<-l.closed
	return nil, net.ErrClosed
}

func (l *singleConnListener) Close() error   { l.close(); return nil }
func (l *singleConnListener) Addr() net.Addr { return l.conn.LocalAddr() }
func (l *singleConnListener) close()         { l.shut.Do(func() { close(l.closed) }) }

// closeNotifyConn 在连接被关闭时通知监听器（http.Server 结束连接、或协议升级后 ReverseProxy 关它）。
type closeNotifyConn struct {
	net.Conn
	onClose func()
}

func (c *closeNotifyConn) Close() error {
	err := c.Conn.Close()
	c.onClose()
	return err
}
