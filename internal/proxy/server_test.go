package proxy

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/config"
	"github.com/V3teran/liusha/internal/filter"
)

// fakePublisher 在内存中捕获 snapshot，避免单测起 Redis。
type fakePublisher struct {
	mu        sync.Mutex
	snapshots []*TrafficSnapshot
	failOn    error
}

func (p *fakePublisher) Publish(_ context.Context, snap *TrafficSnapshot) error {
	if p.failOn != nil {
		return p.failOn
	}
	p.mu.Lock()
	p.snapshots = append(p.snapshots, snap)
	p.mu.Unlock()
	return nil
}

func (p *fakePublisher) Snapshots() []*TrafficSnapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]*TrafficSnapshot, len(p.snapshots))
	copy(out, p.snapshots)
	return out
}

// 共用：构造一台带 fake publisher 的 Server（不会真启 listener，仅做回调测试）。
func newTestServer(t *testing.T, listenAddr, certDir string, cfg config.ProxyConfig) (*Server, *fakePublisher) {
	t.Helper()
	tf := filter.NewTrafficFilter(cfg)
	pub := &fakePublisher{}

	srv, err := NewServer(ServerDeps{
		Filter:     tf,
		Publisher:  pub,
		Cfg:        cfg,
		ListenAddr: listenAddr,
		CertDir:    certDir,
		Source:     "external",
		Logger:     zerolog.Nop(),
	})
	if err != nil {
		t.Fatalf("NewServer 失败: %v", err)
	}
	return srv, pub
}

// 默认放行全部的 cfg；上限设大避免误截断。
func defaultCfg() config.ProxyConfig {
	return config.ProxyConfig{
		MaxRequestBodyBytes:  1 << 20,
		MaxResponseBodyBytes: 1 << 20,
	}
}

// 监听地址与证书目录没有代码内的默认值：缺任一都拒绝构造。
func TestNewServer_RequiresListenAddrAndCertDir(t *testing.T) {
	f := filter.NewTrafficFilter(defaultCfg())
	pub := &fakePublisher{}
	for _, deps := range []ServerDeps{
		{Filter: f, Publisher: pub, CertDir: t.TempDir(), Source: "external"},
		{Filter: f, Publisher: pub, ListenAddr: "127.0.0.1:0", Source: "external"},
	} {
		if _, err := NewServer(deps); err == nil {
			t.Fatalf("缺监听地址或证书目录应报错: %+v", deps)
		}
	}
}

func TestNewServer_CertDirCreated(t *testing.T) {
	tmp := filepath.Join(t.TempDir(), "nested-not-exist-yet")
	srv, _ := newTestServer(t, "127.0.0.1:0", tmp, defaultCfg())
	if srv.certDir != tmp {
		t.Fatalf("certDir 期望 %q, 实际 %q", tmp, srv.certDir)
	}
	for _, name := range []string{"cacert.pem", "cakey.pem"} {
		path := filepath.Join(tmp, name)
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("证书文件 %s 应已生成: %v", path, err)
		}
	}
}

func TestNewServer_NilDeps(t *testing.T) {
	tmp := t.TempDir()
	if _, err := NewServer(ServerDeps{Filter: nil, Publisher: nil, CertDir: tmp}); err == nil {
		t.Fatal("Filter / Publisher 必填，应返回错误")
	}
}

// 拒绝过滤：方法在黑名单 → snapshot 不入 publisher。
func TestServer_OnResponse_FilterReject(t *testing.T) {
	tmp := t.TempDir()
	cfg := defaultCfg()
	cfg.ExcludeMethods = []string{"OPTIONS"}
	srv, pub := newTestServer(t, "127.0.0.1:0", tmp, cfg)

	resp := makeResponse(t, "OPTIONS", "http://api.example.com/foo", nil, 200, []byte("{}"))
	if err := srv.onResponse(resp, nil); err != nil {
		t.Fatalf("onResponse 不应返回错误: %v", err)
	}
	if got := len(pub.Snapshots()); got != 0 {
		t.Fatalf("被过滤的流量不应 publish, snapshots=%d", got)
	}
}

// 通过过滤：snapshot 字段正确填充。
func TestServer_OnResponse_BuildSnapshot(t *testing.T) {
	tmp := t.TempDir()
	srv, pub := newTestServer(t, "127.0.0.1:0", tmp, defaultCfg())

	reqBody := []byte(`{"a":1}`)
	respBody := []byte(`{"ok":true}`)
	resp := makeResponse(t, "POST", "http://target.example.com/api/v1/login?x=1", reqBody, 201, respBody)
	resp.Header.Set("Content-Type", "application/json")
	resp.Header.Add("Set-Cookie", "a=1")
	resp.Header.Add("Set-Cookie", "b=2")

	if err := srv.onResponse(resp, nil); err != nil {
		t.Fatalf("onResponse: %v", err)
	}

	snaps := pub.Snapshots()
	if len(snaps) != 1 {
		t.Fatalf("应有 1 条 snapshot, 实际 %d", len(snaps))
	}
	snap := snaps[0]
	if snap.Method != "POST" {
		t.Errorf("Method=%q, 期望 POST", snap.Method)
	}
	if snap.Host != "target.example.com" {
		t.Errorf("Host=%q, 期望 target.example.com", snap.Host)
	}
	if !strings.HasPrefix(snap.URI, "/api/v1/login") {
		t.Errorf("URI=%q, 期望以 /api/v1/login 开头", snap.URI)
	}
	if !strings.Contains(snap.URI, "x=1") {
		t.Errorf("URI 应保留 query, 实际 %q", snap.URI)
	}
	if snap.StatusCode != 201 {
		t.Errorf("StatusCode=%d, 期望 201", snap.StatusCode)
	}
	if !bytes.Equal(snap.RequestBody, reqBody) {
		t.Errorf("RequestBody=%q, 期望 %q", snap.RequestBody, reqBody)
	}
	if !bytes.Equal(snap.ResponseBody, respBody) {
		t.Errorf("ResponseBody=%q, 期望 %q", snap.ResponseBody, respBody)
	}
	if snap.ID == "" || len(snap.ID) != 64 {
		t.Errorf("ID 期望 sha256 十六进制（64 字符）, 实际 %q", snap.ID)
	}
	// Set-Cookie 必须保留独立多值条目（RFC 6265），不能被合并 join。
	gotCookies := snap.ResponseHeaders["set-cookie"]
	if len(gotCookies) != 2 || gotCookies[0] != "a=1" || gotCookies[1] != "b=2" {
		t.Errorf("Set-Cookie 多值切片错: %#v, 期望 [a=1, b=2]", gotCookies)
	}
	// 单值 header 仍以单元素切片返回（与 http.Header 原 shape 一致）。
	gotCT := snap.ResponseHeaders["content-type"]
	if len(gotCT) != 1 || gotCT[0] != "application/json" {
		t.Errorf("Content-Type lower-case 失败: %#v", gotCT)
	}
	if snap.Timestamp.IsZero() {
		t.Error("Timestamp 应被设置")
	}
}

// onResponse 读完 body 后必须重建，下游可继续读到完整内容。
func TestServer_OnResponse_BodyRebuild(t *testing.T) {
	tmp := t.TempDir()
	srv, _ := newTestServer(t, "127.0.0.1:0", tmp, defaultCfg())

	reqBody := []byte("hello-req")
	respBody := []byte("hello-resp")
	resp := makeResponse(t, "GET", "http://x.example.com/", reqBody, 200, respBody)

	if err := srv.onResponse(resp, nil); err != nil {
		t.Fatalf("onResponse: %v", err)
	}

	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("重读 resp.Body: %v", err)
	}
	if !bytes.Equal(got, respBody) {
		t.Fatalf("resp.Body 重建失败: 期望 %q, 实际 %q", respBody, got)
	}
	gotReq, err := io.ReadAll(resp.Request.Body)
	if err != nil {
		t.Fatalf("重读 req.Body: %v", err)
	}
	if !bytes.Equal(gotReq, reqBody) {
		t.Fatalf("req.Body 重建失败: 期望 %q, 实际 %q", reqBody, gotReq)
	}
}

// 大 body 截断：MaxResponseBodyBytes=10，原始 body=20 → 实际只保留 10 字节。
func TestServer_OnResponse_BodyTruncated(t *testing.T) {
	tmp := t.TempDir()
	cfg := defaultCfg()
	cfg.MaxResponseBodyBytes = 10
	srv, pub := newTestServer(t, "127.0.0.1:0", tmp, cfg)

	full := bytes.Repeat([]byte("A"), 20)
	resp := makeResponse(t, "GET", "http://x.example.com/", nil, 200, full)
	if err := srv.onResponse(resp, nil); err != nil {
		t.Fatalf("onResponse: %v", err)
	}

	snaps := pub.Snapshots()
	if len(snaps) != 1 {
		t.Fatalf("snapshots=%d", len(snaps))
	}
	if got := len(snaps[0].ResponseBody); got != 10 {
		t.Fatalf("body 应被截断到 10 字节, 实际 %d", got)
	}
}

// 快照截断只作用于采集副本：转发给客户端的响应体必须完整（chunked/未知长度的大响应
// 不被过滤器拦下时，截断转发等于代理改坏业务响应）。
func TestServer_OnResponse_TruncationDoesNotAlterForwardedBody(t *testing.T) {
	cfg := defaultCfg()
	cfg.MaxResponseBodyBytes = 10
	srv, pub := newTestServer(t, "127.0.0.1:0", t.TempDir(), cfg)

	full := bytes.Repeat([]byte("A"), 20)
	resp := makeResponse(t, "GET", "http://x.example.com/", nil, 200, full)
	if err := srv.onResponse(resp, nil); err != nil {
		t.Fatalf("onResponse: %v", err)
	}
	forwarded, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读转发体: %v", err)
	}
	if !bytes.Equal(forwarded, full) {
		t.Fatalf("转发体应完整 %d 字节，实际 %d", len(full), len(forwarded))
	}
	if got := len(pub.Snapshots()[0].ResponseBody); got != 10 {
		t.Fatalf("快照应截断到 10 字节，实际 %d", got)
	}
}

// 解压只作用于快照：转发响应保持原压缩字节与 Content-Encoding 头，否则客户端收到
// 无编码声明的 gzip 字节而无法解析。
func TestServer_OnResponse_DecompressOnlyForSnapshot(t *testing.T) {
	srv, pub := newTestServer(t, "127.0.0.1:0", t.TempDir(), defaultCfg())

	plain := []byte(`{"ok":true}`)
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write(plain)
	_ = zw.Close()
	compressed := gz.Bytes()

	resp := makeResponse(t, "GET", "http://x.example.com/", nil, 200, compressed)
	resp.Header.Set("Content-Encoding", "gzip")
	if err := srv.onResponse(resp, nil); err != nil {
		t.Fatalf("onResponse: %v", err)
	}
	forwarded, _ := io.ReadAll(resp.Body)
	if !bytes.Equal(forwarded, compressed) {
		t.Fatal("转发体应保持原 gzip 字节")
	}
	if resp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatal("转发响应的 Content-Encoding 头不应被删除")
	}
	snap := pub.Snapshots()[0]
	if !bytes.Equal(snap.ResponseBody, plain) {
		t.Fatalf("快照应为解压后明文，实际 %q", snap.ResponseBody)
	}
	if _, has := snap.ResponseHeaders["content-encoding"]; has {
		t.Fatal("快照头不应再声明 Content-Encoding（正文已是明文）")
	}
}

// 解压炸弹：小体积高膨胀率的压缩体，解压结果不得超过采集上限。
func TestDecompressIfEncoded_BoundedOutput(t *testing.T) {
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write(bytes.Repeat([]byte{0}, 8<<20)) // 8 MiB 零字节压缩后仅数 KB
	_ = zw.Close()

	out, _, err := decompressIfEncoded(gz.Bytes(), "gzip", 1024)
	if err != nil {
		t.Fatalf("decompress: %v", err)
	}
	if len(out) != 1024 {
		t.Fatalf("解压输出应被钳到 1024 字节，实际 %d", len(out))
	}
}

// 浏览器缺省协商 gzip、deflate、br：三种都要解成明文，解开才算 ok（调用方据此剥编码头）。
func TestDecompressIfEncoded_DecodesSupportedEncodings(t *testing.T) {
	plain := []byte(`<html><body>hello, decoded body</body></html>`)
	encoders := map[string]func(io.Writer) io.WriteCloser{
		"gzip": func(w io.Writer) io.WriteCloser { return gzip.NewWriter(w) },
		"deflate": func(w io.Writer) io.WriteCloser {
			fw, _ := flate.NewWriter(w, flate.DefaultCompression)
			return fw
		},
		"br": func(w io.Writer) io.WriteCloser { return brotli.NewWriter(w) },
	}
	for encoding, newWriter := range encoders {
		t.Run(encoding, func(t *testing.T) {
			var buf bytes.Buffer
			w := newWriter(&buf)
			if _, err := w.Write(plain); err != nil {
				t.Fatalf("压缩: %v", err)
			}
			if err := w.Close(); err != nil {
				t.Fatalf("压缩收尾: %v", err)
			}

			out, ok, err := decompressIfEncoded(buf.Bytes(), encoding, 1<<20)
			if err != nil {
				t.Fatalf("decompress: %v", err)
			}
			if !ok {
				t.Fatalf("%s 正文应被解开（ok=true）", encoding)
			}
			if !bytes.Equal(out, plain) {
				t.Fatalf("解压结果应为原明文，实际 %q", out)
			}
		})
	}
}

// br 同样要钳住解压输出：高膨胀率的压缩体解压结果不得超过上限。
func TestDecompressIfEncoded_BrotliBoundedOutput(t *testing.T) {
	var buf bytes.Buffer
	bw := brotli.NewWriter(&buf)
	_, _ = bw.Write(bytes.Repeat([]byte{0}, 8<<20)) // 8 MiB 零字节压缩后仅数十字节
	_ = bw.Close()

	out, ok, err := decompressIfEncoded(buf.Bytes(), "br", 1024)
	if err != nil {
		t.Fatalf("decompress: %v", err)
	}
	if !ok {
		t.Fatal("br 正文应被解开（ok=true）")
	}
	if len(out) != 1024 {
		t.Fatalf("解压输出应被钳到 1024 字节，实际 %d", len(out))
	}
}

// 损坏的 br 正文解不开：如实报错、交还原字节，调用方保留编码头。
func TestDecompressIfEncoded_CorruptBrotli(t *testing.T) {
	corrupt := []byte{0xff, 0xff, 0xff, 0xff}
	out, ok, err := decompressIfEncoded(corrupt, "br", 1024)
	if err == nil || ok {
		t.Fatalf("损坏的 br 正文应报错且 ok=false，得 ok=%v err=%v", ok, err)
	}
	if !bytes.Equal(out, corrupt) {
		t.Fatalf("解不开时应交还原字节，实际 %q", out)
	}
}

// publish 失败不阻断转发：仅 warn，onResponse 仍返回 nil。
func TestServer_OnResponse_PublishError_NotPropagated(t *testing.T) {
	tmp := t.TempDir()
	srv, pub := newTestServer(t, "127.0.0.1:0", tmp, defaultCfg())
	pub.failOn = errors.New("synthetic-publish-fail")

	resp := makeResponse(t, "GET", "http://x.example.com/", nil, 200, []byte("ok"))
	if err := srv.onResponse(resp, nil); err != nil {
		t.Fatalf("publish 失败应被吞，onResponse=%v", err)
	}
}

// 热换过滤链：SwapFilter 后同一条流量的处置随新规则改变（原子替换生效）。
func TestServer_SwapFilter_HotReload(t *testing.T) {
	tmp := t.TempDir()
	srv, pub := newTestServer(t, "127.0.0.1:0", tmp, defaultCfg())

	// 初始：OPTIONS 放行 → 有 snapshot。
	resp1 := makeResponse(t, "OPTIONS", "http://api.example.com/foo", nil, 200, []byte("{}"))
	if err := srv.onResponse(resp1, nil); err != nil {
		t.Fatalf("onResponse#1: %v", err)
	}
	if got := len(pub.Snapshots()); got != 1 {
		t.Fatalf("热换前 OPTIONS 应放行，snapshots=%d", got)
	}

	// 热换：把 OPTIONS 加入方法黑名单 + 收紧 body 上限。
	newCfg := defaultCfg()
	newCfg.ExcludeMethods = []string{"OPTIONS"}
	newCfg.MaxResponseBodyBytes = 5
	srv.SwapFilter(filter.NewTrafficFilter(newCfg), newCfg.MaxRequestBodyBytes, newCfg.MaxResponseBodyBytes)

	// 换后：同样的 OPTIONS 流量被拦 → snapshot 数不增。
	resp2 := makeResponse(t, "OPTIONS", "http://api.example.com/foo", nil, 200, []byte("{}"))
	if err := srv.onResponse(resp2, nil); err != nil {
		t.Fatalf("onResponse#2: %v", err)
	}
	if got := len(pub.Snapshots()); got != 1 {
		t.Fatalf("热换后 OPTIONS 应被拦，snapshots=%d（应仍为 1）", got)
	}

	// 换后：GET 放行，且 body 上限用新值（5 字节截断）。
	resp3 := makeResponse(t, "GET", "http://api.example.com/bar", nil, 200, bytes.Repeat([]byte("A"), 20))
	if err := srv.onResponse(resp3, nil); err != nil {
		t.Fatalf("onResponse#3: %v", err)
	}
	snaps := pub.Snapshots()
	if len(snaps) != 2 {
		t.Fatalf("热换后 GET 应放行，snapshots=%d（应为 2）", len(snaps))
	}
	if got := len(snaps[1].ResponseBody); got != 5 {
		t.Fatalf("热换后 body 上限应为新值 5，实际截断到 %d", got)
	}
}

func TestServer_RunCancellation(t *testing.T) {
	tmp := t.TempDir()
	srv, _ := newTestServer(t, "127.0.0.1:0", tmp, defaultCfg())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := srv.Run(ctx)
	if err == nil {
		t.Fatal("ctx 已取消, Run 应返回错误")
	}
}

// 工具：构造一个带 req 的 *http.Response（body 为流式 ReadCloser）。
func makeResponse(t *testing.T, method, rawURL string, reqBody []byte, status int, respBody []byte) *http.Response {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	req := &http.Request{
		Method: method,
		URL:    u,
		Host:   u.Host,
		Header: http.Header{},
		Body:   io.NopCloser(bytes.NewReader(reqBody)),
	}
	resp := &http.Response{
		StatusCode: status,
		Header:     http.Header{},
		Request:    req,
		Body:       io.NopCloser(bytes.NewReader(respBody)),
	}
	return resp
}

// runProxy 在空闲端口上运行代理，返回经它发请求的客户端。
func runProxy(t *testing.T, resolver IPResolver) *http.Client {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	proxyAddr := ln.Addr().String()
	_ = ln.Close()
	cfg := defaultCfg()
	srv, err := NewServer(ServerDeps{
		Filter: filter.NewTrafficFilter(cfg), Publisher: &fakePublisher{}, Cfg: cfg,
		ListenAddr: proxyAddr, CertDir: t.TempDir(), Source: "external", Logger: zerolog.Nop(),
		Resolver: resolver,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = srv.Run(ctx) }()
	proxyURL, _ := url.Parse("http://" + proxyAddr)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}, Timeout: 10 * time.Second}
	for i := 0; i < 50; i++ {
		c, err := net.Dial("tcp", proxyAddr)
		if err == nil {
			_ = c.Close()
			return client
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("代理未就绪")
	return nil
}

// 请求体原样转发（代理不得在转发途中读走或替换它）；Accept-Encoding 去掉 br：快照只解
// gzip / deflate，brotli 压缩的响应存进快照是乱码。
func TestServer_ForwardsRequestBodyIntact(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_, _ = w.Write([]byte(r.Header.Get("Accept-Encoding") + "|" + string(body)))
	}))
	t.Cleanup(backend.Close)
	client := runProxy(t, nil)

	payload := strings.Repeat("q=<svg/onload=alert(1)>&", 2000)
	req, _ := http.NewRequest(http.MethodPost, backend.URL+"/form", strings.NewReader(payload))
	req.Header.Set("Accept-Encoding", "gzip, deflate, br")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	echoed, _ := io.ReadAll(resp.Body)
	if want := "gzip, deflate|" + payload; string(echoed) != want {
		t.Fatalf("请求体应原样到达后端、Accept-Encoding 去掉 br，得 %q…", string(echoed)[:min(len(echoed), 80)])
	}
}

// 代理按系统解析目标主机名，与发起请求的浏览器一致：只有本机解析得到的名字（容器服务名、
// 内网域名）也能代理到；不经公共 DNS（公共 DNS 解析不到它，或被劫持到别处）。
func TestServer_ResolvesTargetsWithSystemResolver(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("hello from " + r.Host))
	}))
	t.Cleanup(backend.Close)
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(backend.URL, "http://"))
	client := runProxy(t, fakeResolver{"app.internal": {net.ParseIP("127.0.0.1")}})

	resp, err := client.Get("http://app.internal:" + port + "/x")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != "hello from app.internal:"+port {
		t.Fatalf("应经系统解析代理到后端，得 %d %q", resp.StatusCode, body)
	}
}

// 解不开的编码（zstd 等）正文保留原字节，归档报文就得照实声明它的编码：剥掉编码头，
// 读报文的人与程序会把压缩字节当明文。
func TestServer_OnResponse_UndecodedKeepsEncoding(t *testing.T) {
	srv, pub := newTestServer(t, "127.0.0.1:0", t.TempDir(), defaultCfg())

	resp := makeResponse(t, "GET", "http://x.example.com/", nil, 200, []byte{0x28, 0xb5, 0x2f, 0xfd})
	resp.Header.Set("Content-Encoding", "zstd")
	if err := srv.onResponse(resp, nil); err != nil {
		t.Fatalf("onResponse: %v", err)
	}
	snap := pub.Snapshots()[0]
	if !strings.Contains(string(snap.ResponseRaw()), "Content-Encoding: zstd\r\n") {
		t.Fatalf("没解开的正文，报文应保留编码头:\n%s", snap.ResponseRaw())
	}
}

// 请求体从不解压：请求带的编码头同样照实保留。
func TestSnapshot_RequestRawKeepsEncoding(t *testing.T) {
	s := &TrafficSnapshot{Method: "POST", URI: "/u", Host: "x", RequestHeaders: map[string]string{"content-encoding": "gzip"}, RequestBody: []byte{0x1f, 0x8b}}
	if !strings.Contains(string(s.RequestRaw()), "Content-Encoding: gzip\r\n") {
		t.Fatalf("请求报文应保留编码头:\n%s", s.RequestRaw())
	}
}
