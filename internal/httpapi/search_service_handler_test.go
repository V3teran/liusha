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

	"github.com/V3teran/liusha/internal/search"
)

// fakeSearchServices 是 SearchServicesAPI 的内存桩。
type fakeSearchServices struct {
	recs  []search.Record
	saved *search.Params
}

func (f *fakeSearchServices) List(context.Context) ([]search.Record, error) { return f.recs, nil }

func (f *fakeSearchServices) Get(_ context.Context, id string) (search.Record, error) {
	for _, r := range f.recs {
		if r.ID == id {
			return r, nil
		}
	}
	return search.Record{}, search.ErrNotFound
}

func (f *fakeSearchServices) Create(_ context.Context, p search.Params) (search.Record, error) {
	f.saved = &p
	r := search.Record{ID: "00000000-0000-0000-0000-00000000000a", Protocol: p.Protocol, Endpoint: p.Endpoint, Proxy: p.Proxy,
		EncryptedAPIKey: p.EncryptedAPIKey, APIKeyLast4: p.APIKeyLast4, Enabled: p.Enabled, Position: len(f.recs) + 1}
	f.recs = append(f.recs, r)
	return r, nil
}

func (f *fakeSearchServices) Update(_ context.Context, id string, p search.Params) (search.Record, error) {
	f.saved = &p
	for i, r := range f.recs {
		if r.ID != id {
			continue
		}
		r.Protocol, r.Endpoint, r.Proxy, r.Enabled = p.Protocol, p.Endpoint, p.Proxy, p.Enabled
		if !p.KeepExistingKey {
			r.EncryptedAPIKey, r.APIKeyLast4 = p.EncryptedAPIKey, p.APIKeyLast4
		}
		f.recs[i] = r
		return r, nil
	}
	return search.Record{}, search.ErrNotFound
}

func (f *fakeSearchServices) Delete(_ context.Context, id string) (search.Record, error) {
	for i, r := range f.recs {
		if r.ID == id {
			f.recs = slices.Delete(f.recs, i, i+1)
			return r, nil
		}
	}
	return search.Record{}, search.ErrNotFound
}

// Reorder 没列全即冲突；否则把位置按新顺序落下来（位置真的变了，调用方才比得出顺序有没有变）。
func (f *fakeSearchServices) Reorder(_ context.Context, ids []string) error {
	if len(ids) != len(f.recs) {
		return search.ErrOrderMismatch
	}
	for i, id := range ids {
		for j := range f.recs {
			if f.recs[j].ID == id {
				f.recs[j].Position = i + 1
			}
		}
	}
	return nil
}

func (f *fakeSearchServices) AnyEnabled(_ context.Context, t search.Target) (bool, error) {
	return slices.ContainsFunc(f.recs, func(r search.Record) bool { return r.Enabled && r.Protocol.Target() == t }), nil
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

func searchServiceRouter(f *fakeSearchServices) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	registerSearchServiceRoutes(r, Deps{SearchServices: f, KeyEncrypter: fakeEncrypter{}, KeyDecrypter: fakeDecrypter{}})
	return r
}

func TestSearchServices_ListGivesProtocolsAndHidesKeys(t *testing.T) {
	f := &fakeSearchServices{recs: []search.Record{
		{ID: svcA, Protocol: search.ProtocolTavily, Endpoint: "https://api.tavily.com/search", EncryptedAPIKey: []byte("sealed:tvly-abcd"), APIKeyLast4: "abcd", Enabled: true, Position: 1},
		{ID: svcB, Protocol: search.ProtocolDuckDuckGo, Endpoint: "https://html.duckduckgo.com/html/", Proxy: "http://127.0.0.1:7890", Enabled: true, Position: 2},
	}}
	w := serve(searchServiceRouter(f), http.MethodGet, "/search-services", "")
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "sealed") || strings.Contains(w.Body.String(), "tvly-abcd") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	var resp struct {
		Services []struct {
			Label      string `json:"label"`
			Target     string `json:"target"`
			Proxy      string `json:"proxy"`
			KeyPresent bool   `json:"key_present"`
			KeyLast4   string `json:"key_last4"`
		} `json:"services"`
		Protocols []search.ProtocolSpec `json:"protocols"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if len(resp.Services) != 2 || resp.Services[0].Label != "Tavily" || !resp.Services[0].KeyPresent || resp.Services[0].KeyLast4 != "abcd" ||
		resp.Services[0].Target != "web" || resp.Services[1].Proxy != "http://127.0.0.1:7890" {
		t.Fatalf("服务 = %+v", resp.Services)
	}
	if len(resp.Protocols) != len(search.Protocols()) {
		t.Fatalf("应附全部协议的接入要点：%+v", resp.Protocols)
	}
}

func TestSearchServices_Create(t *testing.T) {
	t.Run("需要密钥的协议没有密钥：400", func(t *testing.T) {
		for _, p := range []string{"bocha_web_search", "github_code_search"} {
			w := serve(searchServiceRouter(&fakeSearchServices{}), http.MethodPost, "/search-services", `{"protocol":"`+p+`"}`)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("%s：%d %s", p, w.Code, w.Body.String())
			}
		}
	})
	t.Run("未知协议、代理不合法：400", func(t *testing.T) {
		for _, body := range []string{`{"protocol":"bing","api_key":"k"}`, `{"protocol":"duckduckgo_html_search","proxy":"127.0.0.1:7890"}`} {
			if w := serve(searchServiceRouter(&fakeSearchServices{}), http.MethodPost, "/search-services", body); w.Code != http.StatusBadRequest {
				t.Fatalf("%s：%d %s", body, w.Code, w.Body.String())
			}
		}
	})
	t.Run("地址留空落协议的缺省地址；密钥加密落库；代理落库；默认启用", func(t *testing.T) {
		f := &fakeSearchServices{}
		w := serve(searchServiceRouter(f), http.MethodPost, "/search-services", `{"protocol":"bocha_web_search","api_key":"sk-12345678","proxy":" http://127.0.0.1:7890 "}`)
		if w.Code != http.StatusCreated || f.saved == nil {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		if f.saved.Endpoint != "https://api.bocha.cn/v1/web-search" || string(f.saved.EncryptedAPIKey) != "sealed:sk-12345678" ||
			f.saved.APIKeyLast4 != "5678" || !f.saved.Enabled || f.saved.Proxy != "http://127.0.0.1:7890" {
			t.Fatalf("入参 = %+v", f.saved)
		}
		if strings.Contains(w.Body.String(), "sk-12345678") {
			t.Fatal("响应不应回显密钥")
		}
	})
	t.Run("自建实例必须填地址，不要密钥", func(t *testing.T) {
		f := &fakeSearchServices{}
		if w := serve(searchServiceRouter(f), http.MethodPost, "/search-services", `{"protocol":"searxng_search"}`); w.Code != http.StatusBadRequest {
			t.Fatalf("没填地址应 400，得 %d", w.Code)
		}
		if w := serve(searchServiceRouter(f), http.MethodPost, "/search-services", `{"protocol":"searxng_search","endpoint":"http://127.0.0.1:8888/search","enabled":false}`); w.Code != http.StatusCreated || f.saved.Enabled {
			t.Fatalf("%d %s %+v", w.Code, w.Body.String(), f.saved)
		}
	})
}

func TestSearchServices_Update(t *testing.T) {
	newF := func() *fakeSearchServices {
		return &fakeSearchServices{recs: []search.Record{
			{ID: svcA, Protocol: search.ProtocolTavily, Endpoint: "https://api.tavily.com/search", EncryptedAPIKey: []byte("sealed:old-key1"), APIKeyLast4: "key1", Enabled: true},
		}}
	}
	t.Run("不重填密钥即保留", func(t *testing.T) {
		f := newF()
		w := serve(searchServiceRouter(f), http.MethodPut, "/search-services/"+svcA, `{"protocol":"tavily_search","enabled":false}`)
		if w.Code != http.StatusOK || !f.saved.KeepExistingKey || f.recs[0].Enabled {
			t.Fatalf("%d %s %+v", w.Code, w.Body.String(), f.saved)
		}
	})
	t.Run("清除密钥后需要密钥的协议不成立：400", func(t *testing.T) {
		w := serve(searchServiceRouter(newF()), http.MethodPut, "/search-services/"+svcA, `{"protocol":"tavily_search","clear_api_key":true}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	})
	t.Run("换了协议而没重填密钥：原来那家的密钥不带去新服务", func(t *testing.T) {
		f := newF()
		w := serve(searchServiceRouter(f), http.MethodPut, "/search-services/"+svcA, `{"protocol":"searxng_search","endpoint":"http://10.0.0.2/search"}`)
		if w.Code != http.StatusOK || f.saved.KeepExistingKey || f.recs[0].HasKey() {
			t.Fatalf("%d %s %+v", w.Code, w.Body.String(), f.saved)
		}
		if w := serve(searchServiceRouter(newF()), http.MethodPut, "/search-services/"+svcA, `{"protocol":"bocha_web_search"}`); w.Code != http.StatusBadRequest {
			t.Fatalf("换成同样要密钥的协议必须重填密钥，得 %d", w.Code)
		}
	})
	t.Run("同协议换了主机或端口、没重填密钥：已存的密钥不带过去", func(t *testing.T) {
		f := newF()
		for _, endpoint := range []string{"https://relay.example.com/search", "https://api.tavily.com:8443/search"} {
			w := serve(searchServiceRouter(f), http.MethodPut, "/search-services/"+svcA, `{"protocol":"tavily_search","endpoint":"`+endpoint+`"}`)
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "已存的密钥只属于它原来那家服务（https://api.tavily.com）") {
				t.Fatalf("%s：%d %s", endpoint, w.Code, w.Body.String())
			}
		}
		if f.saved != nil || !f.recs[0].HasKey() || f.recs[0].Endpoint != "https://api.tavily.com/search" {
			t.Fatalf("被挡下的修改不该写进去：%+v", f.saved)
		}
		w := serve(searchServiceRouter(f), http.MethodPut, "/search-services/"+svcA, `{"protocol":"tavily_search","endpoint":"https://relay.example.com/search","api_key":"k"}`)
		if w.Code != http.StatusOK || f.saved.KeepExistingKey {
			t.Fatalf("重填了密钥才换得了地址：%d %s %+v", w.Code, w.Body.String(), f.saved)
		}
	})
	t.Run("地址留空即协议的公共地址：自建地址上存着密钥，留空也是换了服务", func(t *testing.T) {
		f := &fakeSearchServices{recs: []search.Record{
			{ID: svcA, Protocol: search.ProtocolGitHubCode, Endpoint: "https://relay.example.com/search", EncryptedAPIKey: []byte("sealed:old-key1"), Enabled: true},
		}}
		w := serve(searchServiceRouter(f), http.MethodPut, "/search-services/"+svcA, `{"protocol":"github_code_search"}`)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "已存的密钥只属于它原来那家服务（https://relay.example.com）") {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	})
	t.Run("同源改路径照常沿用", func(t *testing.T) {
		f := newF()
		w := serve(searchServiceRouter(f), http.MethodPut, "/search-services/"+svcA, `{"protocol":"tavily_search","endpoint":"https://api.tavily.com/other"}`)
		if w.Code != http.StatusOK || !f.saved.KeepExistingKey || !f.recs[0].HasKey() {
			t.Fatalf("%d %s %+v", w.Code, w.Body.String(), f.saved)
		}
	})
	t.Run("改成自建实例并清除密钥", func(t *testing.T) {
		f := newF()
		w := serve(searchServiceRouter(f), http.MethodPut, "/search-services/"+svcA, `{"protocol":"searxng_search","endpoint":"http://10.0.0.2/search","clear_api_key":true}`)
		if w.Code != http.StatusOK || f.saved.KeepExistingKey || f.saved.EncryptedAPIKey != nil || f.recs[0].HasKey() {
			t.Fatalf("%d %s %+v", w.Code, w.Body.String(), f.saved)
		}
	})
	t.Run("不存在：404", func(t *testing.T) {
		w := serve(searchServiceRouter(newF()), http.MethodPut, "/search-services/"+svcB, `{"protocol":"tavily_search","api_key":"k"}`)
		if w.Code != http.StatusNotFound {
			t.Fatalf("%d", w.Code)
		}
	})
}

func TestSearchServices_DeleteAndReorder(t *testing.T) {
	f := &fakeSearchServices{recs: []search.Record{{ID: svcA}, {ID: svcB}}}
	r := searchServiceRouter(f)
	if w := serve(r, http.MethodPut, "/search-services/order", `{"ids":["`+svcB+`"]}`); w.Code != http.StatusConflict {
		t.Fatalf("没列全应 409，得 %d", w.Code)
	}
	if w := serve(r, http.MethodPut, "/search-services/order", `{"ids":["x","y"]}`); w.Code != http.StatusBadRequest {
		t.Fatalf("编号不合法应 400，得 %d", w.Code)
	}
	if w := serve(r, http.MethodPut, "/search-services/order", `{"ids":["`+svcB+`","`+svcA+`"]}`); w.Code != http.StatusOK {
		t.Fatalf("得 %d", w.Code)
	}
	if w := serve(r, http.MethodDelete, "/search-services/"+svcA, ""); w.Code != http.StatusOK || len(f.recs) != 1 {
		t.Fatalf("得 %d", w.Code)
	}
	if w := serve(r, http.MethodDelete, "/search-services/"+svcA, ""); w.Code != http.StatusNotFound {
		t.Fatalf("删不存在的应 404，得 %d", w.Code)
	}
}

type diagnoseResp struct {
	OK          bool     `json:"ok"`
	ResultCount int      `json:"result_count"`
	Titles      []string `json:"titles"`
	Failure     string   `json:"failure"`
	Reason      string   `json:"reason"`
}

func TestSearchServices_Diagnose(t *testing.T) {
	var gotAuth, gotQuery string
	var hits int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		gotAuth, gotQuery = r.Header.Get("Authorization"), r.URL.Query().Get("q")
		switch r.URL.Path {
		case "/broken":
			w.WriteHeader(http.StatusUnauthorized)
		case "/code":
			_, _ = w.Write([]byte(`{"total_count":1,"items":[{"path":"a.go","html_url":"https://github.com/o/r/blob/main/a.go","repository":{"full_name":"o/r"}}]}`))
		default:
			_, _ = w.Write([]byte(`{"results":[{"title":"一","url":"https://x.test/1"}]}`))
		}
	}))
	defer upstream.Close()
	f := &fakeSearchServices{recs: []search.Record{
		{ID: svcA, Protocol: search.ProtocolSearXNG, Endpoint: upstream.URL, EncryptedAPIKey: []byte("sealed:stored-k"), APIKeyLast4: "ed-k", Enabled: true, UpdatedAt: time.Now()},
	}}
	r := searchServiceRouter(f)
	decode := func(w *httptest.ResponseRecorder) diagnoseResp {
		var resp diagnoseResp
		_ = json.Unmarshal(w.Body.Bytes(), &resp)
		return resp
	}

	w := serve(r, http.MethodPost, "/search-services/diagnose", `{"id":"`+svcA+`","protocol":"searxng_search","endpoint":"`+upstream.URL+`"}`)
	if resp := decode(w); w.Code != http.StatusOK || !resp.OK || resp.ResultCount != 1 || gotAuth != "Bearer stored-k" {
		t.Fatalf("测已保存的服务应带已存的密钥：%d %s auth=%q", w.Code, w.Body.String(), gotAuth)
	}

	// 测已保存的服务、地址却换了主机：已存的密钥不带过去（400），一个请求都不发
	before := hits
	w = serve(r, http.MethodPost, "/search-services/diagnose", `{"id":"`+svcA+`","protocol":"searxng_search","endpoint":"https://elsewhere.example/search"}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "已存的密钥只属于它原来那家服务（"+upstream.URL+"）") {
		t.Fatalf("换了地址不应带着已存的密钥去测：%d %s", w.Code, w.Body.String())
	}
	if hits != before {
		t.Fatalf("被挡下的实测不该发请求：多发了 %d 个", hits-before)
	}

	w = serve(r, http.MethodPost, "/search-services/diagnose", `{"protocol":"searxng_search","endpoint":"`+upstream.URL+`/broken"}`)
	if resp := decode(w); w.Code != http.StatusOK || resp.OK || resp.Failure != "misconfigured" || resp.Reason == "" {
		t.Fatalf("接入有误应如实报出：%d %s", w.Code, w.Body.String())
	}

	// 代码检索用代码检索接受的查询来测
	w = serve(r, http.MethodPost, "/search-services/diagnose", `{"protocol":"github_code_search","endpoint":"`+upstream.URL+`/code","api_key":"k"}`)
	if resp := decode(w); w.Code != http.StatusOK || !resp.OK || !strings.Contains(gotQuery, "language:") {
		t.Fatalf("代码检索的测试：%d %s 查询 %q", w.Code, w.Body.String(), gotQuery)
	}

	if w := serve(r, http.MethodPost, "/search-services/diagnose", `{"protocol":"tavily_search"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("没有密钥应 400，得 %d", w.Code)
	}
}
