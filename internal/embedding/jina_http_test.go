package embedding

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// vec 造一个 EmbedDim 维、首分量为 v 的向量，用首分量认出它是哪条输入的向量。
func vec(v float32) []float32 {
	out := make([]float32, EmbedDim)
	out[0] = v
	return out
}

func embedServer(t *testing.T, data string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":` + data + `}`))
	}))
	t.Cleanup(srv.Close)
	c, err := NewClient(Config{APIKey: "k", BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func item(index int, v float32) string {
	b, _ := json.Marshal(map[string]any{"index": index, "embedding": vec(v)})
	return string(b)
}

// 向量按协议的 index 归位：兼容接口可以乱序返回，按响应顺序绑定会把向量写到别的条目名下，
// 数量与维度都对得上，语义召回却已失真。
func TestEmbedPassage_OrdersByIndex(t *testing.T) {
	c := embedServer(t, "["+item(1, 11)+","+item(0, 10)+"]")
	got, err := c.EmbedPassage(context.Background(), []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if got[0][0] != 10 || got[1][0] != 11 {
		t.Fatalf("应按 index 归位，得 %v / %v", got[0][0], got[1][0])
	}
}

// index 重复、越界：认不出哪条向量属于哪条输入，整批拒收。
func TestEmbedPassage_RejectsBadIndexes(t *testing.T) {
	for name, data := range map[string]string{
		"重复": "[" + item(0, 10) + "," + item(0, 11) + "]",
		"越界": "[" + item(0, 10) + "," + item(2, 11) + "]",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := embedServer(t, data).EmbedPassage(context.Background(), []string{"a", "b"}); err == nil {
				t.Fatal("应报错")
			}
		})
	}
}

// 没给 index 的实现按响应顺序（唯一可用的对应关系）。
func TestEmbedPassage_NoIndexKeepsOrder(t *testing.T) {
	data := fmt.Sprintf(`[{"embedding":%s},{"embedding":%s}]`, mustJSON(vec(10)), mustJSON(vec(11)))
	got, err := embedServer(t, data).EmbedPassage(context.Background(), []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if got[0][0] != 10 || got[1][0] != 11 {
		t.Fatalf("应按响应顺序，得 %v / %v", got[0][0], got[1][0])
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// 密钥与请求体（知识正文、查询）不随重定向带去别处：同主机换端口即是另一个服务，标准库
// 照带 Authorization；307/308 还会把原请求体重发过去。跨源跳转一律不跟随。
func TestPost_DoesNotFollowCrossOriginRedirect(t *testing.T) {
	var reached bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()

	c, err := NewClient(Config{APIKey: "secret", BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.EmbedQuery(context.Background(), "知识正文")
	if reached {
		t.Fatal("跨源跳转不应跟随")
	}
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("应报错且不含密钥，得 %v", err)
	}
}
