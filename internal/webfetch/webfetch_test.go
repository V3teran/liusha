package webfetch

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/text/encoding/simplifiedchinese"
)

func TestPublic(t *testing.T) {
	cases := map[string]bool{
		"8.8.8.8":              true,
		"1.1.1.1":              true,
		"2606:4700::1111":      true,
		"127.0.0.1":            false,
		"10.1.2.3":             false,
		"172.16.0.1":           false,
		"192.168.3.1":          false,
		"169.254.169.254":      false, // 云平台元数据地址
		"100.64.0.1":           false,
		"0.0.0.0":              false,
		"192.0.2.10":           false,
		"198.18.0.1":           false,
		"240.0.0.1":            false,
		"255.255.255.255":      false,
		"224.0.0.1":            false,
		"::1":                  false,
		"::":                   false,
		"fc00::1":              false,
		"fe80::1":              false,
		"2001:db8::1":          false,
		"::ffff:127.0.0.1":     false, // IPv4 映射按 IPv4 判定
		"::ffff:8.8.8.8":       true,
		"64:ff9b::a00:1":       false, // NAT64 嵌着 10.0.0.1
		"64:ff9b::808:808":     true,  // NAT64 嵌着 8.8.8.8
		"2002:a00:1::1":        false, // 6to4 嵌着 10.0.0.1
		"2002:808:808::1":      true,
		"::127.0.0.1":          false,
		"fec0::1":              false,
		"100::1":               false,
		"2a00:1450:4001::200e": true,
	}
	for s, want := range cases {
		if got := Public(netip.MustParseAddr(s)); got != want {
			t.Errorf("Public(%s) = %v，期望 %v", s, got, want)
		}
	}
}

func allowAll(netip.Addr) bool { return true }

func renderHTML(t *testing.T, src string) (string, string) {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	base, _ := url.Parse("https://docs.example.org/guide/intro.html")
	return render(doc, base)
}

func TestRender(t *testing.T) {
	title, text := renderHTML(t, `<!doctype html><html><head><title> 安全公告 · 示例 </title>
		<style>.x{}</style><script>alert(1)</script></head><body>
		<header><a href="/">首页</a></header>
		<nav><a href="/a">导航一</a></nav>
		<main>
		  <header><h1>公告  标题</h1></header>
		  <p>受影响版本：<b>2.0</b> 至 <code>2.14.1</code>，见 <a href="../adv/1.html">原文</a>。</p>
		  <p hidden>隐藏的</p><div style="display: none">也隐藏</div><span aria-hidden="true">读屏不读</span>
		  <h2>修复</h2>
		  <ul><li>升级到 2.17.1</li><li>移除类<ul><li>嵌套项</li></ul></li></ul>
		  <ol><li>一</li><li>二</li></ol>
		  <pre><code>line1
  indented

line4</code></pre>
		  <blockquote><p>引用一段</p></blockquote>
		  <table><thead><tr><th>版本</th><th>状态</th></tr></thead>
		    <tbody><tr><td>2.15.0</td><td>a|b</td></tr></tbody></table>
		  <a href="javascript:void(0)">脚本链接</a> <a href="#top">本页锚点</a>
		  <a href="https://cdn.example.org/x.png"><img src="x.png"></a>
		  <form><input value="不该出现"></form>
		</main>
		<footer>版权</footer></body></html>`)
	if title != "安全公告 · 示例" {
		t.Errorf("标题 = %q", title)
	}
	for _, want := range []string{
		"# 公告 标题",
		"受影响版本：2.0 至 `2.14.1`，见 [原文](https://docs.example.org/adv/1.html)。",
		"## 修复",
		"- 升级到 2.17.1",
		"  - 嵌套项",
		"1. 一\n2. 二",
		"```\nline1\n  indented\n\nline4\n```",
		"> 引用一段",
		"| 版本 | 状态 |\n| --- | --- |\n| 2.15.0 | a\\|b |",
		"脚本链接",
		"本页锚点",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("正文应包含 %q，得：\n%s", want, text)
		}
	}
	for _, unwanted := range []string{"alert", "首页", "导航一", "隐藏的", "也隐藏", "读屏不读", "不该出现", "版权", "javascript:", "x.png"} {
		if strings.Contains(text, unwanted) {
			t.Errorf("正文不应包含 %q，得：\n%s", unwanted, text)
		}
	}
}

func TestRender_BodyWhenNoMain(t *testing.T) {
	title, text := renderHTML(t, `<html><body><header>站点页眉</header><h1>只有 h1</h1><article><p>一</p></article><article><p>二</p></article></body></html>`)
	if title != "只有 h1" {
		t.Errorf("没有 <title> 时取第一个 h1，得 %q", title)
	}
	if strings.Contains(text, "站点页眉") || !strings.Contains(text, "一") || !strings.Contains(text, "二") {
		t.Errorf("多个 article 时取 body，页面级页眉不算正文；得：\n%s", text)
	}
}

func serveFetch(t *testing.T, h http.HandlerFunc) (*Fetcher, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return newFetcher(allowAll), srv
}

func TestFetch_HTMLAndCharset(t *testing.T) {
	gbk, _ := simplifiedchinese.GBK.NewEncoder().String(`<html><head><meta charset="gbk"><title>中文页</title></head><body><main><p>编码转换正确</p></main></body></html>`)
	f, srv := serveFetch(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(gbk))
	})
	p, err := f.Fetch(context.Background(), srv.URL+"/page#frag")
	if err != nil {
		t.Fatal(err)
	}
	if p.Title != "中文页" || p.Text != "编码转换正确" || p.ContentType != "text/html" || p.URL != srv.URL+"/page" {
		t.Fatalf("得 %+v", p)
	}
}

func TestFetch_TextTypes(t *testing.T) {
	f, srv := serveFetch(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/a.json":
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = w.Write([]byte(`{"k":"值"}`))
		case "/plain":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("  纯文本\n第二行  "))
		case "/sniff":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte("<!DOCTYPE html><html><body><p>嗅探出网页</p></body></html>"))
		}
	})
	for path, want := range map[string]string{"/a.json": `{"k":"值"}`, "/plain": "纯文本\n第二行", "/sniff": "嗅探出网页"} {
		p, err := f.Fetch(context.Background(), srv.URL+path)
		if err != nil || p.Text != want {
			t.Errorf("%s: 得 %q err=%v", path, p.Text, err)
		}
	}
}

func TestFetch_Failures(t *testing.T) {
	f, srv := serveFetch(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/pdf":
			w.Header().Set("Content-Type", "application/pdf")
			w.Header().Set("Content-Length", "2048")
			_, _ = w.Write(make([]byte, 2048))
		case "/missing":
			http.NotFound(w, req)
		case "/loop":
			http.Redirect(w, req, "/loop", http.StatusFound)
		case "/to-private":
			http.Redirect(w, req, "http://10.0.0.1/admin", http.StatusFound)
		}
	})
	ctx := context.Background()
	var unsupported *UnsupportedTypeError
	if _, err := f.Fetch(ctx, srv.URL+"/pdf"); !errors.As(err, &unsupported) || unsupported.MediaType != "application/pdf" || !strings.Contains(err.Error(), "2.0 KiB") {
		t.Errorf("PDF 应报内容类型不支持，得 %v", err)
	}
	var status *StatusError
	if _, err := f.Fetch(ctx, srv.URL+"/missing"); !errors.As(err, &status) || status.Code != 404 {
		t.Errorf("404 应报 StatusError，得 %v", err)
	}
	if _, err := f.Fetch(ctx, srv.URL+"/loop"); err == nil || !strings.Contains(err.Error(), "重定向超过") {
		t.Errorf("重定向次数应有上限，得 %v", err)
	}
	// 用只放行本机测试服务的判定：重定向到内网地址被拒
	strict := newFetcher(func(ip netip.Addr) bool { return ip.IsLoopback() })
	var blocked *BlockedAddressError
	if _, err := strict.Fetch(ctx, srv.URL+"/to-private"); !errors.As(err, &blocked) {
		t.Errorf("重定向到内网地址应被拒，得 %v", err)
	}
	for _, bad := range []string{"ftp://x.test/a", "//x.test/a", "https://user:pw@x.test/", "not a url"} {
		if _, err := f.Fetch(ctx, bad); !errors.Is(err, ErrInvalidURL) {
			t.Errorf("%q 应报 ErrInvalidURL，得 %v", bad, err)
		}
	}
}

// 只取公开网络：写成 IP 的内网地址、localhost 在请求前拒绝；域名解析到内网地址时在拨号那一刻拒绝。
func TestFetch_PublicOnly(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer srv.Close()
	port := srv.URL[strings.LastIndex(srv.URL, ":")+1:]
	f := New()
	for _, u := range []string{
		srv.URL,                             // 127.0.0.1
		"http://localhost:" + port,          // 请求前按名字拒绝
		"http://localhost.:" + port,         // 绕过名字判定，拨号时按解析出的地址拒绝
		"http://[::ffff:127.0.0.1]:" + port, // IPv4 映射
		"http://169.254.169.254/latest/meta-data/",
	} {
		var (
			blocked *BlockedAddressError
			dnsErr  *net.DNSError
		)
		_, err := f.Fetch(context.Background(), u)
		if errors.As(err, &dnsErr) { // 运行环境解析不了这个名字：这一项测不到，不算失败
			t.Logf("%s 解析失败，跳过：%v", u, err)
			continue
		}
		if !errors.As(err, &blocked) {
			t.Errorf("%s 应被拒，得 %v", u, err)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("被拒的地址一次都不应连上，实际 %d 次", hits.Load())
	}
}

func TestFetch_Cache(t *testing.T) {
	var hits atomic.Int32
	f, srv := serveFetch(t, func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("内容"))
	})
	for range 3 {
		if _, err := f.Fetch(context.Background(), srv.URL+"/x#a"); err != nil {
			t.Fatal(err)
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("同一网址应取自缓存，实际请求 %d 次", hits.Load())
	}
}

func TestCache_ExpiryAndEviction(t *testing.T) {
	c := newCache()
	now := c.now()
	c.now = func() time.Time { return now }
	c.put("a", Page{Text: "a"})
	now = now.Add(cacheTTL + time.Second)
	if _, ok := c.get("a"); ok {
		t.Fatal("过期的条目不应再命中")
	}
	for i := range cacheEntries + 3 {
		c.put(string(rune('A'+i)), Page{})
	}
	if len(c.items) != cacheEntries {
		t.Fatalf("条目数应以 %d 为上限，得 %d", cacheEntries, len(c.items))
	}
	if _, ok := c.get("A"); ok {
		t.Fatal("最久没用的应被淘汰")
	}
}

// 总字节封顶：大页面挤掉最久没用的；刚放进来的那一页即使自己就超了上限也留着（续读要用它）。
func TestCache_ByteBudget(t *testing.T) {
	c := newCache()
	big := strings.Repeat("字", cacheMaxBytes/3/3) // 每页约三分之一的上限
	for _, k := range []string{"a", "b", "c", "d"} {
		c.put(k, Page{Text: big})
	}
	if c.bytes > cacheMaxBytes {
		t.Fatalf("总字节 %d 超过上限 %d", c.bytes, cacheMaxBytes)
	}
	if _, ok := c.get("a"); ok {
		t.Fatal("超出字节上限时应淘汰最久没用的")
	}
	if _, ok := c.get("d"); !ok {
		t.Fatal("最近放进来的应留着")
	}
	huge := strings.Repeat("x", cacheMaxBytes+1)
	c.put("huge", Page{Text: huge})
	if _, ok := c.get("huge"); !ok || len(c.items) != 1 || c.bytes != len(huge) {
		t.Fatalf("单页超过上限时只留它自己：条目 %d，字节 %d", len(c.items), c.bytes)
	}
}
