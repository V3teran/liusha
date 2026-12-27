package embedding

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 上游报错（非 2xx）：响应体前段放进错误里（那是排查线索），错误里不得出现密钥。
func TestPost_Non2xxReportsStatusAndBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = w.Write([]byte("上游欠费，请充值"))
	}))
	t.Cleanup(srv.Close)
	c, err := NewClient(Config{APIKey: "sk-secret", BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.EmbedQuery(t.Context(), "查一下")
	if err == nil {
		t.Fatal("非 2xx 应报错")
	}
	if !strings.Contains(err.Error(), "402") || !strings.Contains(err.Error(), "上游欠费") {
		t.Fatalf("错误应带状态码与响应体，得 %v", err)
	}
	if strings.Contains(err.Error(), "sk-secret") {
		t.Fatalf("错误里不得出现密钥，得 %v", err)
	}
}

// 响应是 2xx 但不是协议的 JSON：解码失败如实报错。
func TestPost_DecodeFailureIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html>不是 JSON</html>"))
	}))
	t.Cleanup(srv.Close)
	c, err := NewClient(Config{APIKey: "k", BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.EmbedQuery(t.Context(), "查一下"); err == nil || !strings.Contains(err.Error(), "decode response") {
		t.Fatalf("解码失败应报错，得 %v", err)
	}
}

// 服务连不上（地址没人监听）：请求失败原样报出，不重试不挂起。
func TestPost_ConnectionRefusedIsAnError(t *testing.T) {
	c, err := NewClient(Config{APIKey: "k", BaseURL: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.EmbedQuery(t.Context(), "查一下"); err == nil || !strings.Contains(err.Error(), "send request") {
		t.Fatalf("连不上应报错，得 %v", err)
	}
	if _, err := c.Rerank(t.Context(), "查一下", []string{"a"}, 1); err == nil {
		t.Fatal("重排同样应报错")
	}
}

// 向量维度与库结构不符：整批拒收并提示换多少维的模型（数量对、内容对、维度不对也不行）。
func TestEmbedPassage_WrongDimensionIsRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"data":[{"index":0,"embedding":[0.1,0.2]}]}`)
	}))
	t.Cleanup(srv.Close)
	c, err := NewClient(Config{APIKey: "k", BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.EmbedPassage(t.Context(), []string{"一段话"})
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("维度 2 与库结构 %d 不符", EmbedDim)) {
		t.Fatalf("维度不符应拒收并提示，得 %v", err)
	}
}

// 向量个数与输入不符：整批拒收（少给、多给都认不出对应关系）。
func TestEmbed_CountMismatchIsRejected(t *testing.T) {
	// 少给：两段输入只回来一个向量。
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[` + item(0, 10) + `]}`))
	}))
	t.Cleanup(srv.Close)
	c, err := NewClient(Config{APIKey: "k", BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.EmbedPassage(t.Context(), []string{"a", "b"}); err == nil || !strings.Contains(err.Error(), "期望 2 个向量，得到 1") {
		t.Fatalf("个数不符应拒收，得 %v", err)
	}

	// query 多给：个数校验拦在 embed 里（1 个输入回来了 2 个向量）。
	multi := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[` + item(0, 10) + `,` + item(1, 11) + `]}`))
	}))
	t.Cleanup(multi.Close)
	q, err := NewClient(Config{APIKey: "k", BaseURL: multi.URL})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.EmbedQuery(t.Context(), "查询"); err == nil || !strings.Contains(err.Error(), "期望 1 个向量，得到 2") {
		t.Fatalf("query 多向量应报错，得 %v", err)
	}
}

// 空输入不发请求：向量与重排的空列表都直接返回空结果。
func TestEmptyInputsSendNoRequest(t *testing.T) {
	var hit bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hit = true
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	c, err := NewClient(Config{APIKey: "k", BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	vecs, err := c.EmbedPassage(t.Context(), nil)
	if err != nil || vecs != nil {
		t.Fatalf("空输入应返回 nil，得 (%v, %v)", vecs, err)
	}
	if hit {
		t.Fatal("空输入不得发请求")
	}
}

// 同源重定向跟随到底：协议、主机、端口都一致的服务不算「别处」，最终照常拿到结果。
func TestPost_FollowsSameOriginRedirect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/final" {
			_, _ = fmt.Fprintf(w, `{"data":[%s]}`, item(0, 42))
			return
		}
		http.Redirect(w, r, "/final", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)
	c, err := NewClient(Config{APIKey: "k", BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.EmbedQuery(t.Context(), "查询")
	if err != nil {
		t.Fatalf("同源重定向应跟随: %v", err)
	}
	if got[0] != 42 {
		t.Fatalf("重定向后的结果应可用，得 %v", got[0])
	}
}

// 重定向次数过多（回环跳个不停）按中止处理，不无限跟随。
func TestPost_TooManyRedirectsIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/loop", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)
	c, err := NewClient(Config{APIKey: "k", BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.EmbedQuery(t.Context(), "查询"); err == nil || !strings.Contains(err.Error(), "重定向次数过多") {
		t.Fatalf("重定向次数过多应报错，得 %v", err)
	}
}
