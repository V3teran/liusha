package proxy

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/V3teran/liusha/internal/filter"
)

// 经真实监听端口端到端：客户端把代理指到 startProxy 的地址，后端是本地的 httptest 服务。

// proxyClient 经代理发请求；信任 roots（HTTPS 经 CONNECT 隧道时校验代理签发的站点证书）。
// 只用一条连接：同一测试里的请求按先后在代理上处理完，便于判断「没有发布」。
// 不替请求协商压缩，客户端收到的就是代理转发的原始字节。
func proxyClient(addr string, roots *x509.CertPool) *http.Client {
	proxyURL, _ := url.Parse("http://" + addr)
	return &http.Client{
		Transport: &http.Transport{
			Proxy:              http.ProxyURL(proxyURL),
			TLSClientConfig:    &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
			MaxConnsPerHost:    1,
			DisableCompression: true,
		},
		Timeout: testWait,
	}
}

func rootsOf(t *testing.T, srv *Server) *x509.CertPool {
	t.Helper()
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(srv.CA().PEM) {
		t.Fatal("根证书 PEM 无法加载")
	}
	return pool
}

func hostOf(rawURL string) string {
	u, _ := url.Parse(rawURL)
	return u.Host
}

// dialConnect 经代理建一条到 target 的 CONNECT 隧道，返回隧道连接与它的读端。
func dialConnect(t *testing.T, proxyAddr, target string) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.Dial("tcp", proxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(testWait))
	_, _ = fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT 应成功，得 %d", resp.StatusCode)
	}
	return conn, br
}

// startEcho 起一个原样回送字节的 TCP 服务（非 HTTP、非 TLS）。
func startEcho(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer func() { _ = c.Close() }(); _, _ = io.Copy(c, c) }()
		}
	}()
	return ln.Addr().String()
}

func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(testWait):
		t.Fatalf("等不到：%s", what)
	}
}

// 经代理的 HTTP 请求，快照里有真实的请求体，上游收到原样字节。
func TestProxy_HTTPCapturesRequestBody(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_, _ = w.Write(body)
	}))
	t.Cleanup(backend.Close)
	pub := newFakePublisher()
	_, addr := startProxy(t, defaultCfg(), pub)

	payload := "user=admin&pass=secret"
	resp, err := proxyClient(addr, nil).Post(backend.URL+"/login", "application/x-www-form-urlencoded", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	echoed, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(echoed) != payload {
		t.Fatalf("上游应收到原样请求体 %q，实际 %q", payload, echoed)
	}
	if got := string(pub.next(t).RequestBody); got != payload {
		t.Fatalf("快照请求体应为 %q，实际 %q", payload, got)
	}
}

// HTTPS 经 CONNECT 隧道：客户端信任根证书即可校验代理签发的站点证书（IP 与域名各一次）；
// 解密后的请求体进快照，协议记为 https。
func TestProxy_HTTPSDecryptsWithTrustedRoot(t *testing.T) {
	backend := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_, _ = w.Write(append([]byte("secure:"), body...))
	}))
	t.Cleanup(backend.Close)
	pub := newFakePublisher()
	srv, addr := startProxy(t, defaultCfg(), pub)
	client := proxyClient(addr, rootsOf(t, srv))
	_, port, _ := net.SplitHostPort(hostOf(backend.URL))

	for _, base := range []string{backend.URL, "https://localhost:" + port} {
		resp, err := client.Post(base+"/token", "text/plain", strings.NewReader("token=abc"))
		if err != nil {
			t.Fatalf("%s：%v", base, err)
		}
		got, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if string(got) != "secure:token=abc" {
			t.Fatalf("%s：响应应原样到达，得 %q", base, got)
		}
		snap := pub.next(t)
		if snap.Scheme != "https" || string(snap.RequestBody) != "token=abc" || snap.Path != "/token" {
			t.Fatalf("%s：快照应记录解密后的 https 请求，得 scheme=%q path=%q body=%q", base, snap.Scheme, snap.Path, snap.RequestBody)
		}
	}
}

// 声明了长度的大请求体：上游在客户端发完之前就开始收到数据（代理不先把整个请求体读进内存），
// 收到的字节与原始完全一致。
func TestProxy_StreamsDeclaredLengthRequestBody(t *testing.T) {
	const total, head = 8 << 20, 1 << 20
	firstBytes := make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := sha256.New()
		buf := make([]byte, 32<<10)
		n, _ := io.ReadAtLeast(r.Body, buf, 1)
		h.Write(buf[:n])
		close(firstBytes)
		rest, _ := io.Copy(h, r.Body)
		_, _ = fmt.Fprintf(w, "%d:%x", int64(n)+rest, h.Sum(nil))
	}))
	t.Cleanup(backend.Close)
	_, addr := startProxy(t, defaultCfg(), newFakePublisher())

	payload := make([]byte, total)
	_, _ = rand.Read(payload)
	pr, pw := io.Pipe()
	req, _ := http.NewRequest(http.MethodPost, backend.URL+"/upload", pr)
	req.ContentLength = total
	type result struct {
		body string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := proxyClient(addr, nil).Do(req)
		if err != nil {
			done <- result{err: err}
			return
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		done <- result{body: string(b)}
	}()
	if _, err := pw.Write(payload[:head]); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, firstBytes, "客户端发完之前上游就收到请求体的前段")
	_, _ = pw.Write(payload[head:])
	_ = pw.Close()

	res := <-done
	if res.err != nil {
		t.Fatal(res.err)
	}
	if want := fmt.Sprintf("%d:%x", total, sha256.Sum256(payload)); res.body != want {
		t.Fatalf("上游收到的请求体应与原始一致：期望 %s，实际 %s", want, res.body)
	}
}

// 长度未知（分块）的大请求体：上游收到完整字节，快照只留前 max_request_body_bytes 字节。
func TestProxy_RequestBodyCapturedAsBoundedPrefix(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := sha256.New()
		n, _ := io.Copy(h, r.Body)
		_, _ = fmt.Fprintf(w, "%d:%x", n, h.Sum(nil))
	}))
	t.Cleanup(backend.Close)
	cfg := defaultCfg()
	cfg.MaxRequestBodyBytes = 1024
	pub := newFakePublisher()
	_, addr := startProxy(t, cfg, pub)

	payload := make([]byte, 4<<20)
	_, _ = rand.Read(payload)
	req, _ := http.NewRequest(http.MethodPost, backend.URL+"/upload", struct{ io.Reader }{bytes.NewReader(payload)})
	resp, err := proxyClient(addr, nil).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if want := fmt.Sprintf("%d:%x", len(payload), sha256.Sum256(payload)); string(got) != want {
		t.Fatalf("上游收到的请求体应与原始一致：期望 %s，实际 %s", want, got)
	}
	snap := pub.next(t)
	if !bytes.Equal(snap.RequestBody, payload[:1024]) {
		t.Fatalf("快照请求体应为前 1024 字节，实际 %d 字节", len(snap.RequestBody))
	}
	if snap.RequestBodyTruncatedAt != 1024 || snap.ResponseBodyTruncatedAt != 0 {
		t.Fatalf("请求体截断处应记为 1024、响应体采全了，实际 %d / %d", snap.RequestBodyTruncatedAt, snap.ResponseBodyTruncatedAt)
	}
}

// 声明长度超过采集上限的交换照样采集：消息体截断到上限、截断处记下。曾经它整笔不采，而分块传输
// 的同样大小只截前一段——同一件事两种结局，大上传整笔不入库。
func TestProxy_DeclaredOversizeExchangeCapturedTruncated(t *testing.T) {
	big := bytes.Repeat([]byte("B"), 4096)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Length", strconv.Itoa(len(big)))
		_, _ = w.Write(big)
	}))
	t.Cleanup(backend.Close)
	cfg := defaultCfg()
	cfg.MaxRequestBodyBytes = 100
	cfg.MaxResponseBodyBytes = 200
	pub := newFakePublisher()
	_, addr := startProxy(t, cfg, pub)

	resp, err := proxyClient(addr, nil).Post(backend.URL+"/upload", "application/octet-stream", bytes.NewReader(big))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !bytes.Equal(got, big) {
		t.Fatalf("转发的响应应完整 %d 字节，实际 %d", len(big), len(got))
	}
	snap := pub.next(t)
	if len(snap.RequestBody) != 100 || len(snap.ResponseBody) != 200 {
		t.Fatalf("快照应截断到上限：请求体 100、响应体 200，实际 %d / %d", len(snap.RequestBody), len(snap.ResponseBody))
	}
	if snap.RequestBodyTruncatedAt != 100 || snap.ResponseBodyTruncatedAt != 200 {
		t.Fatalf("截断处应记为 100 / 200，实际 %d / %d", snap.RequestBodyTruncatedAt, snap.ResponseBodyTruncatedAt)
	}
}

// SSE：第一个事件在上游结束之前就到达客户端；响应体采满上限即发布快照，不等流结束。
func TestProxy_SSEStreamsAndPublishesBeforeStreamEnds(t *testing.T) {
	release := make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: first-event-payload\n\n")
		_ = http.NewResponseController(w).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
		_, _ = io.WriteString(w, "data: last\n\n")
	}))
	t.Cleanup(backend.Close)
	t.Cleanup(func() { close(release) })
	cfg := defaultCfg()
	cfg.MaxResponseBodyBytes = 16
	pub := newFakePublisher()
	_, addr := startProxy(t, cfg, pub)

	resp, err := proxyClient(addr, nil).Get(backend.URL + "/events")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil || line != "data: first-event-payload\n" {
		t.Fatalf("第一个事件应在流结束前到达，得 %q（%v）", line, err)
	}
	snap := pub.next(t)
	if string(snap.ResponseBody) != "data: first-even" {
		t.Fatalf("快照应在流未结束时以采满的 16 字节发布，得 %q", snap.ResponseBody)
	}
}

// WebSocket 升级：101 之后的字节双向转发。
func TestProxy_WebSocketUpgrade(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			http.Error(w, "需要升级", http.StatusBadRequest)
			return
		}
		conn, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		_ = brw.Flush()
		buf := make([]byte, 4)
		if _, err := io.ReadFull(brw, buf); err == nil {
			_, _ = conn.Write(append([]byte("echo:"), buf...))
		}
	}))
	t.Cleanup(backend.Close)
	_, addr := startProxy(t, defaultCfg(), newFakePublisher())

	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(testWait))
	host := hostOf(backend.URL)
	_, _ = fmt.Fprintf(conn, "GET http://%s/ws HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n", host, host)
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("应升级成功（101），得 %d", resp.StatusCode)
	}
	_, _ = conn.Write([]byte("ping"))
	got := make([]byte, len("echo:ping"))
	if _, err := io.ReadFull(br, got); err != nil || string(got) != "echo:ping" {
		t.Fatalf("升级后的字节应双向转发，得 %q（%v）", got, err)
	}
}

// 被过滤的流量照常转发、不发布；被过滤的请求也算「收到过请求」。
func TestProxy_FilteredTrafficNotPublished(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok:"+r.URL.Path)
	}))
	t.Cleanup(backend.Close)
	cfg := defaultCfg()
	cfg.ExcludeSuffixes = []string{".css"}
	pub := newFakePublisher()
	srv, addr := startProxy(t, cfg, pub)
	client := proxyClient(addr, nil)
	if !srv.LastRequestAt().IsZero() {
		t.Fatal("还没收到请求时 LastRequestAt 应为零值")
	}

	for _, path := range []string{"/site.css", "/page"} {
		resp, err := client.Get(backend.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if string(body) != "ok:"+path {
			t.Fatalf("%s 应照常转发，得 %q", path, body)
		}
	}
	if snap := pub.next(t); snap.Path != "/page" {
		t.Fatalf("只应发布没被过滤的 /page，得 %s", snap.Path)
	}
	if n := len(pub.Snapshots()); n != 1 {
		t.Fatalf("被过滤的流量不应发布，共发布 %d 条", n)
	}
	if srv.LastRequestAt().IsZero() {
		t.Fatal("收到请求后 LastRequestAt 应被记下")
	}
}

// Stop 关闭监听器与在途的隧道：隧道对端读到连接结束，端口可以再次监听。
func TestProxy_StopClosesListenerAndTunnels(t *testing.T) {
	srv, addr := startProxy(t, defaultCfg(), newFakePublisher())
	conn, br := dialConnect(t, addr, startEcho(t))
	_, _ = conn.Write([]byte("\x00ping"))
	got := make([]byte, 5)
	if _, err := io.ReadFull(br, got); err != nil || string(got) != "\x00ping" {
		t.Fatalf("隧道应先可用，得 %q（%v）", got, err)
	}

	srv.Stop()
	if _, err := br.ReadByte(); err == nil {
		t.Fatal("Stop 之后隧道应已关闭")
	} else if ne := net.Error(nil); errors.As(err, &ne) && ne.Timeout() {
		t.Fatal("Stop 之后隧道仍开着（读超时）")
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("Stop 之后端口应可再次监听: %v", err)
	}
	_ = ln.Close()
}

// CONNECT 到明文 HTTP 服务：隧道里的请求按 HTTP 解析转发并采集（协议 http）。
func TestProxy_ConnectToPlainHTTP(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "plain ok")
	}))
	t.Cleanup(backend.Close)
	pub := newFakePublisher()
	_, addr := startProxy(t, defaultCfg(), pub)
	target := hostOf(backend.URL)

	conn, br := dialConnect(t, addr, target)
	_, _ = fmt.Fprintf(conn, "GET /plain HTTP/1.1\r\nHost: %s\r\n\r\n", target)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != "plain ok" {
		t.Fatalf("隧道里的明文 HTTP 应被转发，得 %d %q", resp.StatusCode, body)
	}
	if snap := pub.next(t); snap.Scheme != "http" || snap.Host != target {
		t.Fatalf("快照应记为 http://%s，得 %s://%s", target, snap.Scheme, snap.Host)
	}
}

// CONNECT 到既非 TLS 也非 HTTP 的服务：原样双向转发字节。
func TestProxy_ConnectRelaysOpaqueBytes(t *testing.T) {
	_, addr := startProxy(t, defaultCfg(), newFakePublisher())
	conn, br := dialConnect(t, addr, startEcho(t))
	msg := []byte{0x00, 0x01, 0xfe, 'r', 'a', 'w'}
	_, _ = conn.Write(msg)
	got := make([]byte, len(msg))
	if _, err := io.ReadFull(br, got); err != nil || !bytes.Equal(got, msg) {
		t.Fatalf("隧道应原样转发字节，得 %v（%v）", got, err)
	}
}

// 服务端先说话的协议（SSH、SMTP、数据库……）：客户端连上隧道后一直不发字节，等不到首字节时
// 按原样转发处理，服务端的问候照常到达，之后双向可用。
func TestProxy_ConnectRelaysServerFirstProtocol(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		_, _ = io.WriteString(c, "220 banner\r\n")
		_, _ = io.Copy(c, c)
	}()
	_, addr := startProxy(t, defaultCfg(), newFakePublisher())

	conn, br := dialConnect(t, addr, ln.Addr().String())
	if line, err := br.ReadString('\n'); err != nil || line != "220 banner\r\n" {
		t.Fatalf("服务端的问候应经隧道到达，得 %q（%v）", line, err)
	}
	_, _ = io.WriteString(conn, "QUIT\r\n")
	if line, err := br.ReadString('\n'); err != nil || line != "QUIT\r\n" {
		t.Fatalf("问候之后客户端的字节应照常转发，得 %q（%v）", line, err)
	}
}

// 隧道里的 Host 头与 CONNECT 目标不同：仍连 CONNECT 目标，Host 头原样转发。
func TestProxy_ConnectDialsAuthorityNotHostHeader(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "host="+r.Host)
	}))
	t.Cleanup(backend.Close)
	_, addr := startProxy(t, defaultCfg(), newFakePublisher())

	conn, br := dialConnect(t, addr, hostOf(backend.URL))
	_, _ = io.WriteString(conn, "GET /who HTTP/1.1\r\nHost: elsewhere.invalid\r\n\r\n")
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "host=elsewhere.invalid" {
		t.Fatalf("应连 CONNECT 目标并原样转发 Host 头，得 %d %q", resp.StatusCode, body)
	}
}

// 既非绝对 URI 也非 CONNECT 的请求不是代理请求，回 400、不转发。
func TestProxy_RejectsNonProxyRequests(t *testing.T) {
	_, addr := startProxy(t, defaultCfg(), newFakePublisher())
	resp, err := http.Get("http://" + addr + "/")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("非代理请求应回 400，得 %d", resp.StatusCode)
	}
}

// 快照截断只作用于采集副本：转发给客户端的响应体完整。
func TestProxy_ResponseTruncatedOnlyInSnapshot(t *testing.T) {
	full := bytes.Repeat([]byte("A"), 20)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(full[:10])
		_ = http.NewResponseController(w).Flush() // 分块传输：长度未知，不被大小规则过滤
		_, _ = w.Write(full[10:])
	}))
	t.Cleanup(backend.Close)
	cfg := defaultCfg()
	cfg.MaxResponseBodyBytes = 10
	pub := newFakePublisher()
	_, addr := startProxy(t, cfg, pub)

	resp, err := proxyClient(addr, nil).Get(backend.URL + "/big")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !bytes.Equal(got, full) {
		t.Fatalf("转发体应完整 20 字节，实际 %d", len(got))
	}
	if snap := pub.next(t); len(snap.ResponseBody) != 10 || snap.ResponseBodyTruncatedAt != 10 {
		t.Fatalf("快照应截断到 10 字节并记下截断处，实际 %d 字节、截断处 %d", len(snap.ResponseBody), snap.ResponseBodyTruncatedAt)
	}
}

// 解压只作用于快照：客户端收到原 gzip 字节与编码头，快照是明文、不再声明编码。
func TestProxy_DecompressesOnlyForSnapshot(t *testing.T) {
	plain := []byte(`{"ok":true}`)
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write(plain)
	_ = zw.Close()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(gz.Bytes())
	}))
	t.Cleanup(backend.Close)
	pub := newFakePublisher()
	_, addr := startProxy(t, defaultCfg(), pub)

	resp, err := proxyClient(addr, nil).Get(backend.URL + "/json")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !bytes.Equal(got, gz.Bytes()) || resp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("客户端应收到原 gzip 字节与编码头，得 %d 字节，编码 %q", len(got), resp.Header.Get("Content-Encoding"))
	}
	snap := pub.next(t)
	if !bytes.Equal(snap.ResponseBody, plain) {
		t.Fatalf("快照应为解压后的明文，得 %q", snap.ResponseBody)
	}
	if _, has := snap.ResponseHeaders["content-encoding"]; has {
		t.Fatal("快照头不应再声明 Content-Encoding（正文已是明文）")
	}
}

// 解不开的编码（zstd 等）正文保留原字节，归档报文照实声明它的编码。
func TestProxy_UndecodedEncodingKeptInSnapshot(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "zstd")
		_, _ = w.Write([]byte{0x28, 0xb5, 0x2f, 0xfd})
	}))
	t.Cleanup(backend.Close)
	pub := newFakePublisher()
	_, addr := startProxy(t, defaultCfg(), pub)

	resp, err := proxyClient(addr, nil).Get(backend.URL + "/z")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if raw := string(pub.next(t).ResponseRaw()); !strings.Contains(raw, "Content-Encoding: zstd\r\n") {
		t.Fatalf("没解开的正文，报文应保留编码头:\n%s", raw)
	}
}

// 要采集的请求：Accept-Encoding 只留快照解得开的编码（保留 q 值）；被过滤的请求原样转发。
func TestProxy_AcceptEncodingNarrowedOnlyForCapturedTraffic(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.Header.Get("Accept-Encoding"))
	}))
	t.Cleanup(backend.Close)
	cfg := defaultCfg()
	cfg.ExcludeSuffixes = []string{".css"}
	_, addr := startProxy(t, cfg, newFakePublisher())
	client := proxyClient(addr, nil)

	cases := map[string]string{
		"/page":     "gzip, deflate;q=0.9, br",
		"/site.css": "gzip, deflate;q=0.9, br, zstd;q=0.5",
	}
	for path, want := range cases {
		req, _ := http.NewRequest(http.MethodGet, backend.URL+path, nil)
		req.Header.Set("Accept-Encoding", "gzip, deflate;q=0.9, br, zstd;q=0.5")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if string(got) != want {
			t.Fatalf("%s：上游应收到 Accept-Encoding %q，实际 %q", path, want, got)
		}
	}
}

// 客户端自己发的 X-Forwarded-For 原样到达上游；客户端没发时代理不添加。
func TestProxy_ForwardedForPassesThroughUnchanged(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "%q", r.Header.Values("X-Forwarded-For"))
	}))
	t.Cleanup(backend.Close)
	_, addr := startProxy(t, defaultCfg(), newFakePublisher())
	client := proxyClient(addr, nil)

	for xff, want := range map[string]string{"1.2.3.4": `["1.2.3.4"]`, "": `[]`} {
		req, _ := http.NewRequest(http.MethodGet, backend.URL+"/xff", nil)
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if string(got) != want {
			t.Fatalf("X-Forwarded-For=%q：上游应收到 %s，实际 %s", xff, want, got)
		}
	}
}

// 没有请求体的请求转发后仍然没有请求体：不能因为采集把它变成分块传输的空请求体。
func TestProxy_BodylessRequestStaysBodyless(t *testing.T) {
	type seen struct {
		te []string
		cl int64
	}
	got := make(chan seen, 1)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- seen{te: r.TransferEncoding, cl: r.ContentLength}
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(backend.Close)
	pub := newFakePublisher()
	_, addr := startProxy(t, defaultCfg(), pub)

	resp, err := proxyClient(addr, nil).Get(backend.URL + "/page")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if s := <-got; len(s.te) != 0 || s.cl != 0 {
		t.Fatalf("GET 到达上游时不应带请求体：Transfer-Encoding=%v Content-Length=%d", s.te, s.cl)
	}
	if snap := pub.next(t); len(snap.RequestBody) != 0 {
		t.Fatalf("快照不应有请求体，得 %q", snap.RequestBody)
	}
}

// 主机名按系统解析（hosts 文件里的 localhost 即是），与发起请求的浏览器一致。
func TestProxy_ResolvesHostnamesWithSystemResolver(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "hello from "+r.Host)
	}))
	t.Cleanup(backend.Close)
	_, port, _ := net.SplitHostPort(hostOf(backend.URL))
	_, addr := startProxy(t, defaultCfg(), newFakePublisher())

	resp, err := proxyClient(addr, nil).Get("http://localhost:" + port + "/x")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "hello from localhost:"+port {
		t.Fatalf("应经系统解析代理到后端，得 %d %q", resp.StatusCode, body)
	}
}

// 发布失败不影响转发。
func TestProxy_PublishFailureDoesNotBreakForwarding(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "fine")
	}))
	t.Cleanup(backend.Close)
	pub := newFakePublisher()
	pub.failOn = errors.New("redis down")
	_, addr := startProxy(t, defaultCfg(), pub)

	resp, err := proxyClient(addr, nil).Get(backend.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "fine" {
		t.Fatalf("发布失败时转发应照常，得 %q", body)
	}
}

// 热改过滤链与上限：下一条流量即按新规则。
func TestProxy_SwapFilterAppliesToNextExchange(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(backend.Close)
	pub := newFakePublisher()
	srv, addr := startProxy(t, defaultCfg(), pub)
	client := proxyClient(addr, nil)
	post := func(path, body string) {
		t.Helper()
		// 包一层隐藏长度：分块传输，不被声明长度的大小规则过滤
		resp, err := client.Post(backend.URL+path, "text/plain", struct{ io.Reader }{strings.NewReader(body)})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
	}

	post("/before", "hello")
	if snap := pub.next(t); string(snap.RequestBody) != "hello" {
		t.Fatalf("热改前应采到完整请求体，得 %q", snap.RequestBody)
	}
	next := defaultCfg()
	next.ExcludeSuffixes = []string{".skip"}
	srv.SwapFilter(filter.NewTrafficFilter(next), 4, next.MaxResponseBodyBytes)
	post("/x.skip", "ignored")
	post("/after", "abcdefgh")
	if snap := pub.next(t); snap.Path != "/after" || string(snap.RequestBody) != "abcd" {
		t.Fatalf("热改后应按新规则过滤并截断，得 %s %q", snap.Path, snap.RequestBody)
	}
	if n := len(pub.Snapshots()); n != 2 {
		t.Fatalf("新规则下被过滤的流量不应发布，共发布 %d 条", n)
	}
}

// 快照字段完整：方法、主机（含端口）、URI 与查询、状态码、两端消息体、多值 Set-Cookie。
func TestProxy_SnapshotFields(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Add("Set-Cookie", "a=1")
		w.Header().Add("Set-Cookie", "b=2")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(backend.Close)
	pub := newFakePublisher()
	_, addr := startProxy(t, defaultCfg(), pub)

	resp, err := proxyClient(addr, nil).Post(backend.URL+"/api/v1/login?x=1", "application/json", strings.NewReader(`{"a":1}`))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	snap := pub.next(t)
	host := hostOf(backend.URL)
	switch {
	case snap.Method != http.MethodPost, snap.Host != host, snap.HostPort != host, snap.Scheme != "http":
		t.Fatalf("请求行字段错: %s %s://%s (%s)", snap.Method, snap.Scheme, snap.Host, snap.HostPort)
	case snap.URI != "/api/v1/login?x=1", snap.Path != "/api/v1/login", len(snap.Query["x"]) != 1:
		t.Fatalf("URI 拆解错: uri=%q path=%q query=%v", snap.URI, snap.Path, snap.Query)
	case snap.StatusCode != http.StatusCreated:
		t.Fatalf("StatusCode=%d", snap.StatusCode)
	case string(snap.RequestBody) != `{"a":1}`, string(snap.ResponseBody) != `{"ok":true}`:
		t.Fatalf("消息体错: req=%q resp=%q", snap.RequestBody, snap.ResponseBody)
	case len(snap.ID) != 64, snap.Timestamp.IsZero(), snap.Source != "external":
		t.Fatalf("身份字段错: id=%q ts=%v source=%q", snap.ID, snap.Timestamp, snap.Source)
	}
	if c := snap.ResponseHeaders["set-cookie"]; len(c) != 2 || c[0] != "a=1" || c[1] != "b=2" {
		t.Fatalf("Set-Cookie 应保留为独立的多值条目，得 %#v", c)
	}
	if ct := snap.ResponseHeaders["content-type"]; len(ct) != 1 || ct[0] != "application/json" {
		t.Fatalf("Content-Type 错: %#v", ct)
	}
}
