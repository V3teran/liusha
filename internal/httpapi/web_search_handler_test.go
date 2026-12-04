package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/V3teran/liusha/internal/websearch"
)

// fakeWebSearch 是 WebSearchAPI 的内存桩。
type fakeWebSearch struct {
	recs  []websearch.Record
	saved *websearch.Params
}

func (f *fakeWebSearch) List(context.Context) ([]websearch.Record, error) { return f.recs, nil }

func (f *fakeWebSearch) Get(_ context.Context, id string) (websearch.Record, error) {
	for _, r := range f.recs {
		if r.ID == id {
			return r, nil
		}
	}
	return websearch.Record{}, websearch.ErrNotFound
}

func (f *fakeWebSearch) Create(_ context.Context, p websearch.Params) (websearch.Record, error) {
	f.saved = &p
	r := websearch.Record{ID: "00000000-0000-0000-0000-00000000000a", Protocol: p.Protocol, Endpoint: p.Endpoint,
		EncryptedAPIKey: p.EncryptedAPIKey, APIKeyLast4: p.APIKeyLast4, Enabled: p.Enabled, Position: len(f.recs) + 1}
	f.recs = append(f.recs, r)
	return r, nil
}

func (f *fakeWebSearch) Update(_ context.Context, id string, p websearch.Params) (websearch.Record, error) {
	f.saved = &p
	for i, r := range f.recs {
		if r.ID != id {
			continue
		}
		r.Protocol, r.Endpoint, r.Enabled = p.Protocol, p.Endpoint, p.Enabled
		if !p.KeepExistingKey {
			r.EncryptedAPIKey, r.APIKeyLast4 = p.EncryptedAPIKey, p.APIKeyLast4
		}
		f.recs[i] = r
		return r, nil
	}
	return websearch.Record{}, websearch.ErrNotFound
}

func (f *fakeWebSearch) Delete(_ context.Context, id string) error {
	for i, r := range f.recs {
		if r.ID == id {
			f.recs = slices.Delete(f.recs, i, i+1)
			return nil
		}
	}
	return websearch.ErrNotFound
}

func (f *fakeWebSearch) Reorder(_ context.Context, ids []string) error {
	if len(ids) != len(f.recs) {
		return websearch.ErrOrderMismatch
	}
	return nil
}

func (f *fakeWebSearch) AnyEnabled(context.Context) (bool, error) {
	return slices.ContainsFunc(f.recs, func(r websearch.Record) bool { return r.Enabled }), nil
}

// fakeDecrypter 解开 fakeEncrypter 封的「密文」。
type fakeDecrypter struct{}

func (fakeDecrypter) Decrypt(sealed []byte) (string, error) {
	return strings.TrimPrefix(string(sealed), "sealed:"), nil
}

const (
	svcA = "00000000-0000-0000-0000-000000000001"
	svcB = "00000000-0000-0000-0000-000000000002"
)

func webSearchRouter(f *fakeWebSearch) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	registerWebSearchRoutes(r, Deps{WebSearch: f, KeyEncrypter: fakeEncrypter{}, KeyDecrypter: fakeDecrypter{}})
	return r
}

func TestWebSearch_ListGivesProtocolsAndHidesKeys(t *testing.T) {
	f := &fakeWebSearch{recs: []websearch.Record{
		{ID: svcA, Protocol: websearch.ProtocolTavily, Endpoint: "https://api.tavily.com/search", EncryptedAPIKey: []byte("sealed:tvly-abcd"), APIKeyLast4: "abcd", Enabled: true, Position: 1},
	}}
	w := serve(webSearchRouter(f), http.MethodGet, "/web-search", "")
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "sealed") || strings.Contains(w.Body.String(), "tvly-abcd") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	var resp struct {
		Services []struct {
			Label      string `json:"label"`
			KeyPresent bool   `json:"key_present"`
			KeyLast4   string `json:"key_last4"`
		} `json:"services"`
		Protocols []websearch.ProtocolSpec `json:"protocols"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if len(resp.Services) != 1 || resp.Services[0].Label != "Tavily" || !resp.Services[0].KeyPresent || resp.Services[0].KeyLast4 != "abcd" {
		t.Fatalf("服务 = %+v", resp.Services)
	}
	if len(resp.Protocols) != len(websearch.Protocols()) {
		t.Fatalf("应附全部协议的接入要点：%+v", resp.Protocols)
	}
}

func TestWebSearch_Create(t *testing.T) {
	t.Run("需要密钥的协议没有密钥：400", func(t *testing.T) {
		w := serve(webSearchRouter(&fakeWebSearch{}), http.MethodPost, "/web-search/services", `{"protocol":"bocha_web_search"}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	})
	t.Run("未知协议：400", func(t *testing.T) {
		w := serve(webSearchRouter(&fakeWebSearch{}), http.MethodPost, "/web-search/services", `{"protocol":"bing","api_key":"k"}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	})
	t.Run("地址留空落协议的缺省地址；密钥加密落库；默认启用", func(t *testing.T) {
		f := &fakeWebSearch{}
		w := serve(webSearchRouter(f), http.MethodPost, "/web-search/services", `{"protocol":"bocha_web_search","api_key":"sk-12345678"}`)
		if w.Code != http.StatusCreated || f.saved == nil {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		if f.saved.Endpoint != "https://api.bocha.cn/v1/web-search" || string(f.saved.EncryptedAPIKey) != "sealed:sk-12345678" ||
			f.saved.APIKeyLast4 != "5678" || !f.saved.Enabled {
			t.Fatalf("入参 = %+v", f.saved)
		}
		if strings.Contains(w.Body.String(), "sk-12345678") {
			t.Fatal("响应不应回显密钥")
		}
	})
	t.Run("自建实例必须填地址，不要密钥", func(t *testing.T) {
		f := &fakeWebSearch{}
		if w := serve(webSearchRouter(f), http.MethodPost, "/web-search/services", `{"protocol":"searxng_search"}`); w.Code != http.StatusBadRequest {
			t.Fatalf("没填地址应 400，得 %d", w.Code)
		}
		if w := serve(webSearchRouter(f), http.MethodPost, "/web-search/services", `{"protocol":"searxng_search","endpoint":"http://127.0.0.1:8888/search","enabled":false}`); w.Code != http.StatusCreated || f.saved.Enabled {
			t.Fatalf("%d %s %+v", w.Code, w.Body.String(), f.saved)
		}
	})
}

func TestWebSearch_Update(t *testing.T) {
	newF := func() *fakeWebSearch {
		return &fakeWebSearch{recs: []websearch.Record{
			{ID: svcA, Protocol: websearch.ProtocolTavily, Endpoint: "https://api.tavily.com/search", EncryptedAPIKey: []byte("sealed:old-key1"), APIKeyLast4: "key1", Enabled: true},
		}}
	}
	t.Run("不重填密钥即保留", func(t *testing.T) {
		f := newF()
		w := serve(webSearchRouter(f), http.MethodPut, "/web-search/services/"+svcA, `{"protocol":"tavily_search","enabled":false}`)
		if w.Code != http.StatusOK || !f.saved.KeepExistingKey || f.recs[0].Enabled {
			t.Fatalf("%d %s %+v", w.Code, w.Body.String(), f.saved)
		}
	})
	t.Run("清除密钥后需要密钥的协议不成立：400", func(t *testing.T) {
		w := serve(webSearchRouter(newF()), http.MethodPut, "/web-search/services/"+svcA, `{"protocol":"tavily_search","clear_api_key":true}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	})
	t.Run("换了协议而没重填密钥：原来那家的密钥不带去新服务", func(t *testing.T) {
		f := newF()
		w := serve(webSearchRouter(f), http.MethodPut, "/web-search/services/"+svcA, `{"protocol":"searxng_search","endpoint":"http://10.0.0.2/search"}`)
		if w.Code != http.StatusOK || f.saved.KeepExistingKey || f.recs[0].HasKey() {
			t.Fatalf("%d %s %+v", w.Code, w.Body.String(), f.saved)
		}
		if w := serve(webSearchRouter(newF()), http.MethodPut, "/web-search/services/"+svcA, `{"protocol":"bocha_web_search"}`); w.Code != http.StatusBadRequest {
			t.Fatalf("换成同样要密钥的协议必须重填密钥，得 %d", w.Code)
		}
	})
	t.Run("改成自建实例并清除密钥", func(t *testing.T) {
		f := newF()
		w := serve(webSearchRouter(f), http.MethodPut, "/web-search/services/"+svcA, `{"protocol":"searxng_search","endpoint":"http://10.0.0.2/search","clear_api_key":true}`)
		if w.Code != http.StatusOK || f.saved.KeepExistingKey || f.saved.EncryptedAPIKey != nil || f.recs[0].HasKey() {
			t.Fatalf("%d %s %+v", w.Code, w.Body.String(), f.saved)
		}
	})
	t.Run("不存在：404", func(t *testing.T) {
		w := serve(webSearchRouter(newF()), http.MethodPut, "/web-search/services/"+svcB, `{"protocol":"tavily_search","api_key":"k"}`)
		if w.Code != http.StatusNotFound {
			t.Fatalf("%d", w.Code)
		}
	})
}

func TestWebSearch_DeleteAndReorder(t *testing.T) {
	f := &fakeWebSearch{recs: []websearch.Record{{ID: svcA}, {ID: svcB}}}
	r := webSearchRouter(f)
	if w := serve(r, http.MethodPut, "/web-search/order", `{"ids":["`+svcB+`"]}`); w.Code != http.StatusConflict {
		t.Fatalf("没列全应 409，得 %d", w.Code)
	}
	if w := serve(r, http.MethodPut, "/web-search/order", `{"ids":["x","y"]}`); w.Code != http.StatusBadRequest {
		t.Fatalf("编号不合法应 400，得 %d", w.Code)
	}
	if w := serve(r, http.MethodPut, "/web-search/order", `{"ids":["`+svcB+`","`+svcA+`"]}`); w.Code != http.StatusOK {
		t.Fatalf("得 %d", w.Code)
	}
	if w := serve(r, http.MethodDelete, "/web-search/services/"+svcA, ""); w.Code != http.StatusOK || len(f.recs) != 1 {
		t.Fatalf("得 %d", w.Code)
	}
	if w := serve(r, http.MethodDelete, "/web-search/services/"+svcA, ""); w.Code != http.StatusNotFound {
		t.Fatalf("删不存在的应 404，得 %d", w.Code)
	}
}

func TestWebSearch_Diagnose(t *testing.T) {
	var gotAuth string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if r.URL.Path == "/broken" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"results":[{"title":"一","url":"https://x.test/1"}]}`))
	}))
	defer upstream.Close()
	f := &fakeWebSearch{recs: []websearch.Record{
		{ID: svcA, Protocol: websearch.ProtocolSearXNG, Endpoint: upstream.URL, EncryptedAPIKey: []byte("sealed:stored-k"), APIKeyLast4: "ed-k", Enabled: true, UpdatedAt: time.Now()},
	}}
	r := webSearchRouter(f)

	w := serve(r, http.MethodPost, "/web-search/diagnose", `{"id":"`+svcA+`","protocol":"searxng_search","endpoint":"`+upstream.URL+`"}`)
	var resp struct {
		OK          bool     `json:"ok"`
		ResultCount int      `json:"result_count"`
		Titles      []string `json:"titles"`
		Failure     string   `json:"failure"`
		Reason      string   `json:"reason"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if w.Code != http.StatusOK || !resp.OK || resp.ResultCount != 1 || gotAuth != "Bearer stored-k" {
		t.Fatalf("测已保存的服务应带已存的密钥：%d %s auth=%q", w.Code, w.Body.String(), gotAuth)
	}

	w = serve(r, http.MethodPost, "/web-search/diagnose", `{"protocol":"searxng_search","endpoint":"`+upstream.URL+`/broken"}`)
	resp = struct {
		OK          bool     `json:"ok"`
		ResultCount int      `json:"result_count"`
		Titles      []string `json:"titles"`
		Failure     string   `json:"failure"`
		Reason      string   `json:"reason"`
	}{}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if w.Code != http.StatusOK || resp.OK || resp.Failure != "misconfigured" || resp.Reason == "" {
		t.Fatalf("接入有误应如实报出：%d %s", w.Code, w.Body.String())
	}

	if w := serve(r, http.MethodPost, "/web-search/diagnose", `{"protocol":"tavily_search"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("没有密钥应 400，得 %d", w.Code)
	}
}
