package httpreplay

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

// directClient 是测试用的直连客户端：与 sandbox.Egress 同样不跟随重定向。
var directClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// TestReplay_TransportFailureIsMarked：没拿到目标响应（连接被拒 / 对端断开）必须带
// ErrTransport——调用方（复现门）据此把「目标不可达」与 LLM 侧瞬时故障、配方缺陷区分开。
func TestReplay_TransportFailureIsMarked(t *testing.T) {
	// 对端接受连接后不回任何字节直接断开 → EOF
	hang := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hj, _ := w.(http.Hijacker)
		c, _, _ := hj.Hijack()
		_ = c.Close()
	}))
	defer hang.Close()

	// 取一个已释放的端口 → connection refused
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	refused := "http://" + ln.Addr().String() + "/"
	_ = ln.Close()

	for name, u := range map[string]string{"EOF": hang.URL + "/search?q=x", "refused": refused} {
		t.Run(name, func(t *testing.T) {
			_, err := Replay(context.Background(), directClient, Source{Method: "GET", URL: u, Headers: json.RawMessage(`{}`)})
			if !errors.Is(err, ErrTransport) {
				t.Fatalf("传输失败应带 ErrTransport，得 %v", err)
			}
		})
	}
}

// TestReplay_MalformedSourceIsNotTransport：请求本身构造不出来是确定性缺陷，不是传输失败。
func TestReplay_MalformedSourceIsNotTransport(t *testing.T) {
	_, err := Replay(context.Background(), directClient, Source{Method: "GET", URL: "http://127.0.0.1/", Headers: json.RawMessage(`[1,2]`)})
	if err == nil || errors.Is(err, ErrTransport) {
		t.Fatalf("headers 非法应报错且不标传输失败，得 %v", err)
	}
}

// TestReplay_DoesNotFollowRedirects：客户端不跟随时复现取的是 3xx 本身。复现原样重发一条请求、取它自己的响应。执行时的
// http_request 不跟随重定向，配方记下的是 3xx 本身（开放重定向一类主张断言的就是它）；
// 跟随会让复现看到另一条请求的响应，还会把请求发到配方之外的地址。
func TestReplay_DoesNotFollowRedirects(t *testing.T) {
	var followed bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/next" {
			followed = true
			return
		}
		http.Redirect(w, r, "/next", http.StatusFound)
	}))
	defer srv.Close()

	res, err := Replay(context.Background(), directClient, Source{Method: "GET", URL: srv.URL + "/start"})
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	if res.StatusCode != http.StatusFound || followed {
		t.Fatalf("应返回 302 本身且不跟随，得 status=%d followed=%v", res.StatusCode, followed)
	}
	if res.ResponseHeaders["location"] != "/next" {
		t.Fatalf("应保留 Location，得 %q", res.ResponseHeaders["location"])
	}
}

// TestReplay_BodyReadFailureIsTransport：响应体没读完连接就断了，拿到的不是目标的完整响应——
// 当成完整响应求值，body_not_contains 会在半截响应上误判通过。
func TestReplay_BodyReadFailureIsTransport(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "1000")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("partial"))
		hj, _ := w.(http.Hijacker)
		c, _, _ := hj.Hijack()
		_ = c.Close()
	}))
	defer srv.Close()

	_, err := Replay(context.Background(), directClient, Source{Method: "GET", URL: srv.URL + "/"})
	if !errors.Is(err, ErrTransport) {
		t.Fatalf("响应体读取失败应带 ErrTransport，得 %v", err)
	}
}

// TestReplay_MarksTruncatedBody：响应体超过上限时如实标出截断，调用方才知道「不含某串」无从确认。
func TestReplay_MarksTruncatedBody(t *testing.T) {
	big := make([]byte, respLimit+10)
	for i := range big {
		big[i] = 'a'
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(big)
	}))
	defer srv.Close()

	res, err := Replay(context.Background(), directClient, Source{Method: "GET", URL: srv.URL + "/"})
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	if !res.Truncated || len(res.ResponseBody) != respLimit {
		t.Fatalf("应截断到上限并标出，得 truncated=%v len=%d", res.Truncated, len(res.ResponseBody))
	}
}

// TestReplay_NoClientIsAnError：没给客户端是装配错误，不发请求。
func TestReplay_NoClientIsAnError(t *testing.T) {
	if _, err := Replay(context.Background(), nil, Source{Method: "GET", URL: "http://127.0.0.1/"}); err == nil {
		t.Fatal("没有客户端应报错")
	}
}
