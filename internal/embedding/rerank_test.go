package embedding

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// 重排：topN 钳到文档数（非法值与超出都落成「全量」），响应里越界的下标剔除（认不出属于
// 哪条文档）、其余按响应顺序保留；空文档不发请求直接返回 nil。
func TestRerank(t *testing.T) {
	var gotReq rerankRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/rerank" {
			t.Errorf("应请求重排端点，得 %s", r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			t.Errorf("解析请求体: %v", err)
		}
		// score 0.99 的下标越界：服务端失真也要剔除，不能混进结果。
		_, _ = w.Write([]byte(`{"results":[{"index":2,"relevance_score":0.9},{"index":9,"relevance_score":0.99},{"index":0,"relevance_score":0.5}]}`))
	}))
	t.Cleanup(srv.Close)
	c, err := NewClient(Config{APIKey: "k", BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}

	out, err := c.Rerank(t.Context(), "怎么绕过", nil, 3)
	if err != nil || out != nil {
		t.Fatalf("空文档应返回 nil，得 (%v, %v)", out, err)
	}

	out, err = c.Rerank(t.Context(), "怎么绕过", []string{"a", "b", "c"}, 99)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 {
		t.Fatalf("越界下标应剔除，得 %d 条", len(out))
	}
	if out[0].Index != 2 || out[0].Score != 0.9 || out[1].Index != 0 || out[1].Score != 0.5 {
		t.Fatalf("结果应按响应顺序保留，得 %v", out)
	}
	if gotReq.TopN != 3 {
		t.Fatalf("top_n 应钳到文档数 3，得 %d", gotReq.TopN)
	}
	if gotReq.Query != "怎么绕过" || len(gotReq.Documents) != 3 || gotReq.ReturnDocuments {
		t.Fatalf("请求应带查询与文档、不回带原文，得 %+v", gotReq)
	}

	// 非法 topN（0 / 负数）同样钳到文档数。
	if _, err = c.Rerank(t.Context(), "q", []string{"a"}, 0); err != nil {
		t.Fatal(err)
	}
	if gotReq.TopN != 1 {
		t.Fatalf("top_n=0 应钳到文档数，得 %d", gotReq.TopN)
	}
}

// Models 装配知识库的语义检索模型：密钥为空返回零值（知识库只做字面检索，不报错），
// 有密钥时同一个客户端同时充当向量与重排两个角色，模型名按配置（空 = 出厂默认）。
func TestModels(t *testing.T) {
	if got := Models(Config{}); got.Embedder != nil || got.Reranker != nil || got.EmbeddingModel != "" {
		t.Fatalf("无密钥应返回零值，得 %+v", got)
	}

	got := Models(Config{APIKey: "k"})
	embedder, _ := got.Embedder.(*Client)
	reranker, _ := got.Reranker.(*Client)
	if embedder == nil || embedder != reranker {
		t.Fatal("应装配同一个客户端充当向量与重排两个角色")
	}
	if got.EmbeddingModel != EmbeddingModelName || got.RerankModel != RerankModelName {
		t.Fatalf("空模型名应落出厂默认，得 %s / %s", got.EmbeddingModel, got.RerankModel)
	}

	got = Models(Config{APIKey: "k", EmbeddingModel: "m1", RerankModel: "m2"})
	if got.EmbeddingModel != "m1" || got.RerankModel != "m2" {
		t.Fatalf("应采用配置的模型名，得 %s / %s", got.EmbeddingModel, got.RerankModel)
	}
}
