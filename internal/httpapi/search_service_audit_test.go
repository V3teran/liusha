package httpapi

import (
	"net/http"
	"testing"

	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/search"
)

// createdServiceID 是测试替身给新建的搜索服务的编号。
const createdServiceID = "00000000-0000-0000-0000-00000000000a"

const (
	tavilyEndpoint = "https://api.tavily.com/search"
	duckEndpoint   = "https://html.duckduckgo.com/html/"
)

// 搜索服务带着第三方的密钥、决定检索请求发往哪里：新建、修改、删除都要在操作审计里查得到是谁、
// 对哪个服务、密钥动没动。密钥本身与尾号不进审计。
func TestSearchServiceWrites_Audited(t *testing.T) {
	f := &fakeSearchServices{}
	aud := &fakeOpAudit{}
	srv := newTestServer(t, Deps{SearchServices: f, KeyEncrypter: fakeEncrypter{}, OpAudit: aud})
	defer srv.Close()
	base := srv.URL + "/api/search-services"

	// 新建（带密钥）
	code, resp := doJSON(t, "POST", base, map[string]any{"protocol": "tavily_search", "api_key": "tvly-plaintext-secret"})
	if code != http.StatusCreated {
		t.Fatalf("新建应 201，得 %d (%v)", code, resp)
	}
	if len(aud.events) != 1 {
		t.Fatalf("新建应落一条审计，得 %d 条", len(aud.events))
	}
	assertAuditEvent(t, aud.events[0], audit.ActionSearchServiceSet, "search_service", createdServiceID, map[string]any{
		"protocol": "tavily_search", "endpoint": tavilyEndpoint, "enabled": true, "key_state": "set",
	})
	assertNoSecret(t, aud.events[0], "tvly-plaintext-secret")

	update := func(body map[string]any, endpoint, keyState string) {
		t.Helper()
		aud.events = nil
		if code, resp := doJSON(t, "PUT", base+"/"+createdServiceID, body); code != http.StatusOK {
			t.Fatalf("修改应 200，得 %d (%v)", code, resp)
		}
		if len(aud.events) != 1 {
			t.Fatalf("修改应落一条审计，得 %d 条", len(aud.events))
		}
		meta := map[string]any{"protocol": body["protocol"], "endpoint": endpoint, "enabled": true, "key_state": keyState}
		if enabled, ok := body["enabled"].(bool); ok {
			meta["enabled"] = enabled
		}
		assertAuditEvent(t, aud.events[0], audit.ActionSearchServiceSet, "search_service", createdServiceID, meta)
		assertNoSecret(t, aud.events[0], "tvly-plaintext-secret", "tvly-rotated-secret", "ddg-optional-secret")
	}

	// 不重填密钥、协议没换：沿用已存的；停用也记在详情里
	update(map[string]any{"protocol": "tavily_search", "enabled": false}, tavilyEndpoint, "kept")
	// 换了密钥
	update(map[string]any{"protocol": "tavily_search", "api_key": "tvly-rotated-secret"}, tavilyEndpoint, "set")
	// 换了协议又没有重填：原先的密钥不能带给新的服务，落库即清除
	update(map[string]any{"protocol": "duckduckgo_html_search"}, duckEndpoint, "cleared")
	// 不需要密钥的协议也可以配一把，之后明确清除
	update(map[string]any{"protocol": "duckduckgo_html_search", "api_key": "ddg-optional-secret"}, duckEndpoint, "set")
	update(map[string]any{"protocol": "duckduckgo_html_search", "clear_api_key": true}, duckEndpoint, "cleared")

	// 删除：详情来自被删的那一行（协议、地址、启用状态），不写密钥的情形
	aud.events = nil
	if code, _ := doJSON(t, "DELETE", base+"/"+createdServiceID, nil); code != http.StatusOK {
		t.Fatalf("删除应 200，得 %d", code)
	}
	if len(aud.events) != 1 {
		t.Fatalf("删除应落一条审计，得 %d 条", len(aud.events))
	}
	assertAuditEvent(t, aud.events[0], audit.ActionSearchServiceDelete, "search_service", createdServiceID, map[string]any{
		"protocol": "duckduckgo_html_search", "endpoint": duckEndpoint, "enabled": true,
	})
}

// 不需要密钥的服务（自建实例）新建时就没有密钥；带着代理的，代理地址记在详情里。
func TestSearchService_NoKeyAndProxy(t *testing.T) {
	f := &fakeSearchServices{}
	aud := &fakeOpAudit{}
	srv := newTestServer(t, Deps{SearchServices: f, KeyEncrypter: fakeEncrypter{}, OpAudit: aud})
	defer srv.Close()

	code, resp := doJSON(t, "POST", srv.URL+"/api/search-services", map[string]any{
		"protocol": "searxng_search", "endpoint": "http://127.0.0.1:8888/search", "proxy": "http://127.0.0.1:7890",
	})
	if code != http.StatusCreated {
		t.Fatalf("新建应 201，得 %d (%v)", code, resp)
	}
	assertAuditEvent(t, aud.events[0], audit.ActionSearchServiceSet, "search_service", createdServiceID, map[string]any{
		"protocol": "searxng_search", "endpoint": "http://127.0.0.1:8888/search",
		"proxy": "http://127.0.0.1:7890", "enabled": true, "key_state": "none",
	})
}

// 没做成的写操作不落审计：删除不存在、修改不存在、请求不合法。调整先后顺序也不落：只是几个
// 服务之间先试谁，不涉及密钥与地址。
func TestSearchServiceWrites_NotAudited(t *testing.T) {
	f := &fakeSearchServices{recs: []search.Record{{ID: svcA, Protocol: search.ProtocolTavily, Endpoint: tavilyEndpoint, Enabled: true}}}
	aud := &fakeOpAudit{}
	srv := newTestServer(t, Deps{SearchServices: f, KeyEncrypter: fakeEncrypter{}, OpAudit: aud})
	defer srv.Close()
	base := srv.URL + "/api/search-services"

	for name, tc := range map[string]struct {
		method, path string
		body         any
		want         int
	}{
		"删除不存在":   {"DELETE", "/" + svcB, nil, http.StatusNotFound},
		"修改不存在":   {"PUT", "/" + svcB, map[string]any{"protocol": "tavily_search"}, http.StatusNotFound},
		"新建请求不合法": {"POST", "", map[string]any{"protocol": "tavily_search"}, http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			aud.events = nil
			code, _ := doJSON(t, tc.method, base+tc.path, tc.body)
			if code != tc.want {
				t.Fatalf("应 %d，得 %d", tc.want, code)
			}
			if len(aud.events) != 0 {
				t.Fatalf("没做成不该落审计，得 %+v", aud.events)
			}
		})
	}

	aud.events = nil
	if code, _ := doJSON(t, "PUT", base+"/order", map[string]any{"ids": []string{svcA}}); code != http.StatusOK || len(aud.events) != 0 {
		t.Fatalf("调整顺序应 200 且不落审计，得 %d、%+v", code, aud.events)
	}
}
