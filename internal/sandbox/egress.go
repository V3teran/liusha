package sandbox

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ErrEgressUnavailable 标记出口自身没打通隧道：连不上沙盒、令牌被拒、沙盒故障，或本 run 已被
// 后继接手（栅栏拒绝）。与目标无关——请求根本没发到目标，调用方不能把它算成目标不可达。
var ErrEgressUnavailable = errors.New("沙盒出口不可用")

// ErrTargetUnreachable 标记沙盒在自己的网络里连不上目标（DNS 失败、连接被拒、超时）。
var ErrTargetUnreachable = errors.New("沙盒连不上目标")

// tunnelDialTimeout 是连上沙盒并等它打通隧道的上限（沙盒连目标自己另有时限，见服务端）。
const tunnelDialTimeout = 45 * time.Second

// Tunnel 实现 Client：以 run 的名义请沙盒打通到 addr（host:port）的隧道，返回隧道的连接——此后写进
// 去的字节原样到达目标。
func (c *HTTPClient) Tunnel(ctx context.Context, run Run, addr string) (net.Conn, error) {
	base, err := url.Parse(c.baseURL)
	if err != nil {
		return nil, fmt.Errorf("%w: 沙盒地址 %q 解析失败: %w", ErrEgressUnavailable, c.baseURL, err)
	}
	ctx, cancel := context.WithTimeout(ctx, tunnelDialTimeout)
	defer cancel()
	conn, err := dialSandbox(ctx, base)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrEgressUnavailable, err)
	}
	// 握手期间 ctx 结束（调用方放弃、超时）即关掉连接，让阻塞的读写返回
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	tunnel, err := c.connect(conn, run, addr)
	if !stop() || err != nil {
		_ = conn.Close()
		if err == nil {
			err = fmt.Errorf("%w: %w", ErrEgressUnavailable, ctx.Err())
		}
		return nil, err
	}
	return tunnel, nil
}

// dialSandbox 连上沙盒服务（https 地址再做 TLS 握手）。
func dialSandbox(ctx context.Context, base *url.URL) (net.Conn, error) {
	host := base.Host
	if base.Port() == "" {
		if base.Scheme == "https" {
			host = net.JoinHostPort(base.Hostname(), "443")
		} else {
			host = net.JoinHostPort(base.Hostname(), "80")
		}
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", host)
	if err != nil {
		return nil, fmt.Errorf("连接沙盒 %s: %w", host, err)
	}
	if base.Scheme != "https" {
		return conn, nil
	}
	tc := tls.Client(conn, &tls.Config{ServerName: base.Hostname(), MinVersion: tls.VersionTLS12})
	if err := tc.HandshakeContext(ctx); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("与沙盒 TLS 握手: %w", err)
	}
	return tc, nil
}

// connect 在已连上沙盒的 conn 上发 CONNECT 并读回应答：200 即隧道打通。
func (c *HTTPClient) connect(conn net.Conn, run Run, addr string) (net.Conn, error) {
	req := &http.Request{
		Method: http.MethodConnect,
		URL:    &url.URL{Opaque: addr},
		Host:   addr,
		Header: http.Header{},
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set(HeaderAssignmentID, run.AssignmentID)
	req.Header.Set(HeaderTaskID, run.TaskID)
	req.Header.Set(HeaderAgentRunID, run.AgentRunID)
	req.Header.Set(HeaderRunSeq, strconv.FormatInt(run.RunSeq, 10))
	if err := req.Write(conn); err != nil {
		return nil, fmt.Errorf("%w: 发送隧道请求: %w", ErrEgressUnavailable, err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		return nil, fmt.Errorf("%w: 读取隧道应答: %w", ErrEgressUnavailable, err)
	}
	if resp.StatusCode == http.StatusOK {
		if br.Buffered() > 0 {
			// 沙盒不会先于调用方发数据；万一读多了，先交还缓冲里的字节
			return &bufferedConn{Conn: conn, r: br}, nil
		}
		return conn, nil
	}
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	se := &StatusError{Code: resp.StatusCode, Body: strings.TrimSpace(string(msg))}
	if resp.StatusCode == http.StatusBadGateway {
		return nil, fmt.Errorf("%w %s: %w", ErrTargetUnreachable, addr, se)
	}
	return nil, fmt.Errorf("%w: %w", ErrEgressUnavailable, se)
}

// bufferedConn 先读完握手时多读进缓冲的字节，再读连接本身。
type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (b *bufferedConn) Read(p []byte) (int, error) { return b.r.Read(p) }

// Egress 返回以 run 的名义经沙盒访问目标的 HTTP 客户端：每条连接都是沙盒打通的隧道，TLS 与 HTTP
// 仍在调用方这一侧——请求与响应原样可见，凭证注入与流量记录照旧，只是连接从沙盒的网络出去
// （与命令、浏览器同一个出口）。客户端按 run 各建一个：连接池里的隧道带着建它的 run 的身份，不能
// 给别的 run 复用；run 结束时调用方 CloseIdleConnections。目标常自签名，不校验证书；不跟随重定向
// （3xx 本身可能就是要看的结果，跟随还会把请求发到别处）。超时由调用方按请求设定。
func Egress(c Client, run Run) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
				return c.Tunnel(ctx, run, addr)
			},
			TLSClientConfig:       &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // 测试目标常为自签名证书
			TLSHandshakeTimeout:   15 * time.Second,
			IdleConnTimeout:       90 * time.Second,
			MaxIdleConnsPerHost:   8,
			ExpectContinueTimeout: time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
