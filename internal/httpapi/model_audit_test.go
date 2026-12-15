package httpapi

import (
	"net/http"
	"strings"
	"testing"

	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/embedding"
	"github.com/V3teran/liusha/internal/llmconfig"
)

// assertNoSecret 断言审计详情的原文里没有密钥的任何部分：明文、写在地址里的、加密后的密文、
// 尾号，也不出现名为 api_key 的字段。审计只说密钥换没换，不说密钥是什么。
func assertNoSecret(t *testing.T, e audit.Event, secrets ...string) {
	t.Helper()
	raw := string(e.Metadata)
	for _, s := range append(secrets, "api_key", "sealed:", "key_last4") {
		if s != "" && strings.Contains(raw, s) {
			t.Fatalf("审计详情里不应出现 %q: %s", s, raw)
		}
	}
}

// probeBody 是一份能通过校验的新建 provider 请求体（不含密钥与地址）；updateBody 是同样一行
// 的修改请求体（整份替换，地址必填）。
func probeBody() map[string]any {
	return map[string]any{
		"code": "probe", "type": "openai_chat_completions", "display_name": "审计实测", "default_model": "m",
		"context_window": 200000, "enabled": false,
	}
}

func updateBody() map[string]any {
	body := probeBody()
	body["base_url"] = "https://api.example.com/v1"
	return body
}

// probeMeta 是这一行在审计详情里的内容（地址与密钥的情形另加）。
func probeMeta() map[string]any {
	return map[string]any{
		"name": "审计实测", "type": "openai_chat_completions", "base_url": "https://api.example.com/v1",
		"model": "m", "enabled": false,
	}
}

// 新建与修改 provider 都落 provider.set：详情里认得出是哪一行（显示名称）、请求发往哪里、密钥
// 动没动。地址里的查询串、密钥的明文都不进审计。
func TestProviderSave_Audited(t *testing.T) {
	fm := &fakeModel{}
	aud := &fakeOpAudit{}
	srv := newTestServer(t, Deps{Models: fm, KeyEncrypter: fakeEncrypter{}, OpAudit: aud})
	defer srv.Close()

	body := probeBody()
	body["base_url"] = "https://api.example.com/v1?api_key=sk-in-url"
	body["api_key"] = "sk-plaintext-secret"
	code, resp := doJSON(t, "POST", srv.URL+"/api/models/providers", body)
	if code != http.StatusOK {
		t.Fatalf("新建应 200，得 %d (%v)", code, resp)
	}
	if len(aud.events) != 1 {
		t.Fatalf("应落一条审计，得 %d 条", len(aud.events))
	}
	want := probeMeta()
	want["key_state"] = "set"
	assertAuditEvent(t, aud.events[0], audit.ActionProviderSet, "provider", "probe", want)
	assertNoSecret(t, aud.events[0], "sk-plaintext-secret", "sk-in-url")

	// 修改但不重填密钥：沿用已存的
	aud.events = nil
	body = updateBody()
	body["enabled"] = true
	if code, _ = doJSON(t, "PUT", srv.URL+"/api/models/providers/probe", body); code != http.StatusOK {
		t.Fatalf("修改应 200，得 %d", code)
	}
	if len(aud.events) != 1 {
		t.Fatalf("修改应落一条审计，得 %d 条", len(aud.events))
	}
	want["enabled"], want["key_state"] = true, "kept"
	assertAuditEvent(t, aud.events[0], audit.ActionProviderSet, "provider", "probe", want)
	assertNoSecret(t, aud.events[0], "sk-plaintext-secret")

	// 换了地址却不重填密钥：已存的密钥不带过去，400、不落审计
	aud.events = nil
	body["base_url"] = "https://relay.example.com/v1"
	if code, _ = doJSON(t, "PUT", srv.URL+"/api/models/providers/probe", body); code != http.StatusBadRequest || len(aud.events) != 0 {
		t.Fatalf("换了地址不重填密钥应 400 且不落审计，得 %d、%+v", code, aud.events)
	}

	// 换了地址并重填密钥
	aud.events = nil
	body["api_key"] = "sk-rotated-secret"
	if code, _ = doJSON(t, "PUT", srv.URL+"/api/models/providers/probe", body); code != http.StatusOK {
		t.Fatalf("修改应 200，得 %d", code)
	}
	want["base_url"], want["key_state"] = "https://relay.example.com/v1", "set"
	assertAuditEvent(t, aud.events[0], audit.ActionProviderSet, "provider", "probe", want)
	assertNoSecret(t, aud.events[0], "sk-plaintext-secret", "sk-rotated-secret")
}

// 已存的密钥只属于它原来那家服务：修改时换了主机或端口而没有重填密钥，不给沿用——400，文案说明
// 已存的地址是哪一个，什么都没写、不落审计。同源改路径、本来就没有密钥的，照常保存。
func TestStoredKey_StaysWithItsService(t *testing.T) {
	fm := &fakeModel{
		providers: []llmconfig.Provider{
			{
				Code: "probe", Type: "openai_chat_completions", BaseURL: "https://api.example.com/v1", DefaultModel: "m",
				DisplayName: "审计实测", EncryptedAPIKey: []byte("sealed:sk-plaintext-secret"), APIKeyLast4: "cret",
			},
			{Code: "bare", Type: "openai_chat_completions", BaseURL: "https://api.example.com/v1", DefaultModel: "m"},
		},
		retrieval: llmconfig.RetrievalModel{EncryptedAPIKey: []byte("sealed:jina-plaintext-secret"), APIKeyLast4: "cret"},
	}
	aud := &fakeOpAudit{}
	srv := newTestServer(t, Deps{Models: fm, KeyEncrypter: fakeEncrypter{}, OpAudit: aud})
	defer srv.Close()

	// rejected 发一次应当被挡下的保存：400，文案带已存的地址，不落审计。
	rejected := func(path string, body map[string]any, storedOrigin string) {
		t.Helper()
		aud.events = nil
		code, resp := doJSON(t, "PUT", srv.URL+path, body)
		if code != http.StatusBadRequest {
			t.Fatalf("%s：换了地址不重填密钥应 400，得 %d (%v)", path, code, resp)
		}
		if msg, _ := resp["error"].(string); !strings.Contains(msg, "已存的密钥只属于它原来那家服务（"+storedOrigin+"）") {
			t.Fatalf("%s：报错应说明已存的地址是 %s，得 %q", path, storedOrigin, msg)
		}
		if len(aud.events) != 0 {
			t.Fatalf("%s：没写进去不该落审计，得 %+v", path, aud.events)
		}
	}

	body := updateBody()
	body["base_url"] = "https://relay.example.com/v1"
	rejected("/api/models/providers/probe", body, "https://api.example.com")
	body["base_url"] = "https://api.example.com:8443/v1"
	rejected("/api/models/providers/probe", body, "https://api.example.com")
	rejected("/api/models/retrieval", map[string]any{"base_url": "https://emb.example.com/v1"}, llmconfig.Origin(embedding.DefaultBaseURL))
	if fm.providers[0].BaseURL != "https://api.example.com/v1" || fm.retrieval.BaseURL != "" {
		t.Fatalf("被挡下的保存不该写进去: provider=%q retrieval=%q", fm.providers[0].BaseURL, fm.retrieval.BaseURL)
	}

	// 同源改路径：沿用已存的密钥
	body["base_url"] = "https://api.example.com/v2"
	if code, _ := doJSON(t, "PUT", srv.URL+"/api/models/providers/probe", body); code != http.StatusOK {
		t.Fatalf("同源改路径应 200，得 %d", code)
	}
	want := probeMeta()
	want["base_url"], want["key_state"] = "https://api.example.com/v2", "kept"
	assertAuditEvent(t, aud.events[0], audit.ActionProviderSet, "provider", "probe", want)
	assertNoSecret(t, aud.events[0], "sk-plaintext-secret")

	// 本来就没有密钥的：地址随便换
	aud.events = nil
	bare := updateBody()
	delete(bare, "code")
	bare["base_url"] = "https://relay.example.com/v1"
	if code, _ := doJSON(t, "PUT", srv.URL+"/api/models/providers/bare", bare); code != http.StatusOK {
		t.Fatalf("没有密钥的 provider 换地址应 200，得 %d", code)
	}
	assertAuditEvent(t, aud.events[0], audit.ActionProviderSet, "provider", "bare", map[string]any{
		"name": "审计实测", "type": "openai_chat_completions", "base_url": "https://relay.example.com/v1",
		"model": "m", "enabled": false, "key_state": "none",
	})

	// 检索模型：重填了密钥才换得了地址，换过之后同源改路径照常沿用
	aud.events = nil
	if code, _ := doJSON(t, "PUT", srv.URL+"/api/models/retrieval", map[string]any{
		"base_url": "https://emb.example.com/v1", "api_key": "emb-plaintext-secret",
	}); code != http.StatusOK {
		t.Fatalf("重填密钥后换地址应 200，得 %d", code)
	}
	assertAuditEvent(t, aud.events[0], audit.ActionRetrievalModelSet, "retrieval_model", "default", map[string]any{
		"base_url": "https://emb.example.com/v1", "embedding_model": embedding.EmbeddingModelName,
		"rerank_model": embedding.RerankModelName, "key_state": "set",
	})
	aud.events = nil
	if code, _ := doJSON(t, "PUT", srv.URL+"/api/models/retrieval", map[string]any{"base_url": "https://emb.example.com/v2"}); code != http.StatusOK {
		t.Fatalf("同源改路径应 200，得 %d", code)
	}
	assertAuditEvent(t, aud.events[0], audit.ActionRetrievalModelSet, "retrieval_model", "default", map[string]any{
		"base_url": "https://emb.example.com/v2", "embedding_model": embedding.EmbeddingModelName,
		"rerank_model": embedding.RerankModelName, "key_state": "kept",
	})
	assertNoSecret(t, aud.events[0], "jina-plaintext-secret", "emb-plaintext-secret")
}

// 地址里写账号密码的保存被校验拦下：地址是明文存放、回显给页面的，账号密码写在这里等于把密钥
// 摆在列表里。400，不落审计。
func TestAddressWithUserinfo_Rejected(t *testing.T) {
	cases := []struct {
		name   string
		method string
		path   string
		body   map[string]any
	}{
		{"新建 provider", "POST", "/api/models/providers", func() map[string]any {
			b := probeBody()
			b["base_url"], b["api_key"] = "https://user:pass@api.example.com/v1", "sk-plaintext-secret"
			return b
		}()},
		{"修改 provider", "PUT", "/api/models/providers/probe", func() map[string]any {
			b := updateBody()
			b["base_url"] = "https://user:pass@api.example.com/v1"
			return b
		}()},
		{"保存检索模型", "PUT", "/api/models/retrieval", map[string]any{"base_url": "https://u:p@emb.example.com/v1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			aud := &fakeOpAudit{}
			srv := newTestServer(t, Deps{Models: &fakeModel{}, KeyEncrypter: fakeEncrypter{}, OpAudit: aud})
			defer srv.Close()
			code, resp := doJSON(t, tc.method, srv.URL+tc.path, tc.body)
			if code != http.StatusBadRequest {
				t.Fatalf("地址带账号密码应 400，得 %d (%v)", code, resp)
			}
			if msg, _ := resp["error"].(string); !strings.Contains(msg, "不要写账号密码") {
				t.Fatalf("报错应说明原因，得 %q", msg)
			}
			if len(aud.events) != 0 {
				t.Fatalf("没写进去不该落审计，得 %+v", aud.events)
			}
		})
	}
}

// 删除 provider 落 provider.delete，详情来自被删的那一行（显示名称、地址、模型）；这一行连同
// 密钥一起没了，所以不写密钥的情形，密文也照样不进审计。
func TestProviderDelete_Audited(t *testing.T) {
	fm := &fakeModel{providers: []llmconfig.Provider{{
		Code: "probe", Type: "openai_chat_completions", BaseURL: "https://api.example.com/v1", DefaultModel: "m",
		DisplayName: "审计实测", EncryptedAPIKey: []byte("sealed:sk-plaintext-secret"), APIKeyLast4: "cret", Enabled: true,
	}}}
	aud := &fakeOpAudit{}
	srv := newTestServer(t, Deps{Models: fm, KeyEncrypter: fakeEncrypter{}, OpAudit: aud})
	defer srv.Close()

	if code, _ := doJSON(t, "DELETE", srv.URL+"/api/models/providers/probe", nil); code != http.StatusOK {
		t.Fatalf("删除应 200，得 %d", code)
	}
	if len(aud.events) != 1 {
		t.Fatalf("应落一条审计，得 %d 条", len(aud.events))
	}
	want := probeMeta()
	want["enabled"] = true
	assertAuditEvent(t, aud.events[0], audit.ActionProviderDelete, "provider", "probe", want)
	assertNoSecret(t, aud.events[0], "sk-plaintext-secret", "cret")
}

// 没做成的写操作不落审计：provider 不存在、仍被模型池引用、请求不合法。
func TestProviderWrites_NotHappenedNotAudited(t *testing.T) {
	cases := []struct {
		name   string
		fm     *fakeModel
		method string
		path   string
		body   any
		want   int
	}{
		{"删除不存在", &fakeModel{deleteMissing: true}, "DELETE", "/api/models/providers/ghost", nil, http.StatusNotFound},
		{"删除仍被模型池引用", &fakeModel{fkOn: map[string]bool{"delete_provider": true}}, "DELETE", "/api/models/providers/probe", nil, http.StatusConflict},
		{"修改不存在", &fakeModel{updateMissing: true}, "PUT", "/api/models/providers/probe", updateBody(), http.StatusNotFound},
		{"新建缺密钥", &fakeModel{}, "POST", "/api/models/providers", probeBody(), http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			aud := &fakeOpAudit{}
			srv := newTestServer(t, Deps{Models: tc.fm, KeyEncrypter: fakeEncrypter{}, OpAudit: aud})
			defer srv.Close()
			code, _ := doJSON(t, tc.method, srv.URL+tc.path, tc.body)
			if code != tc.want {
				t.Fatalf("应 %d，得 %d", tc.want, code)
			}
			if len(aud.events) != 0 {
				t.Fatalf("没做成不该落审计，得 %+v", aud.events)
			}
		})
	}
}

// 保存模型池落 model_pool.set：成员按顺位列出，带 provider 的显示名称（编号在审计页的行内认不出
// 是谁）；清空落 model_pool.clear，详情是被清掉的成员。池本来是空的时候什么都没发生，不落。
func TestPoolWrites_Audited(t *testing.T) {
	fm := &fakeModel{providers: []llmconfig.Provider{
		{Code: "deepseek", DisplayName: "DeepSeek 官方"},
		{Code: "glm", DisplayName: "GLM"},
	}}
	aud := &fakeOpAudit{}
	srv := newTestServer(t, Deps{Models: fm, OpAudit: aud})
	defer srv.Close()

	// 请求里靠前的排在后一档：审计详情按顺位列，不按请求里的先后
	members := []any{
		map[string]any{"name": "GLM", "provider_code": "glm", "tier": float64(1)},
		map[string]any{"name": "DeepSeek 官方", "provider_code": "deepseek", "tier": float64(2)},
	}
	code, _ := doJSON(t, "PUT", srv.URL+"/api/models/pools/planner", map[string]any{"members": []map[string]any{
		{"provider_code": "deepseek", "tier": 2},
		{"provider_code": "glm", "tier": 1},
	}})
	if code != http.StatusOK {
		t.Fatalf("保存应 200，得 %d", code)
	}
	if len(aud.events) != 1 {
		t.Fatalf("应落一条审计，得 %d 条", len(aud.events))
	}
	assertAuditEvent(t, aud.events[0], audit.ActionModelPoolSet, "model_pool", "planner", map[string]any{"members": members})

	// 清空：详情是被清掉的成员，仍然带着名称
	aud.events = nil
	if code, _ = doJSON(t, "DELETE", srv.URL+"/api/models/pools/planner", nil); code != http.StatusOK {
		t.Fatalf("清空应 200，得 %d", code)
	}
	if len(aud.events) != 1 {
		t.Fatalf("清空应落一条审计，得 %d 条", len(aud.events))
	}
	assertAuditEvent(t, aud.events[0], audit.ActionModelPoolClear, "model_pool", "planner", map[string]any{"members": members})

	// 池已空：再清一次什么都不发生
	aud.events = nil
	if code, _ = doJSON(t, "DELETE", srv.URL+"/api/models/pools/planner", nil); code != http.StatusOK || len(aud.events) != 0 {
		t.Fatalf("池已空时清空应 200 且不落审计，得 %d、%+v", code, aud.events)
	}

	// 存一份空池照常落（整份替换是发生过的写入）
	aud.events = nil
	if code, _ = doJSON(t, "PUT", srv.URL+"/api/models/pools/planner", map[string]any{"members": []map[string]any{}}); code != http.StatusOK || len(aud.events) != 1 {
		t.Fatalf("存空池应 200 并落一条审计，得 %d、%+v", code, aud.events)
	}
	assertAuditEvent(t, aud.events[0], audit.ActionModelPoolSet, "model_pool", "planner", map[string]any{"members": []any{}})

	// 取不到名称的成员（provider 已不在）只列编号
	aud.events = nil
	if code, _ = doJSON(t, "PUT", srv.URL+"/api/models/pools/executor", map[string]any{"members": []map[string]any{{"provider_code": "ghost", "tier": 1}}}); code != http.StatusOK {
		t.Fatalf("保存应 200，得 %d", code)
	}
	assertAuditEvent(t, aud.events[0], audit.ActionModelPoolSet, "model_pool", "executor", map[string]any{
		"members": []any{map[string]any{"provider_code": "ghost", "tier": float64(1)}},
	})
}

// 保存检索模型落 retrieval_model.set：详情是生效的地址与模型名（空字段落出厂默认）与密钥的情形。
// 目标只有一行，没有编号，记 default。
func TestRetrievalSave_Audited(t *testing.T) {
	fm := &fakeModel{}
	aud := &fakeOpAudit{}
	srv := newTestServer(t, Deps{Models: fm, KeyEncrypter: fakeEncrypter{}, OpAudit: aud})
	defer srv.Close()

	save := func(body map[string]any) {
		t.Helper()
		aud.events = nil
		if code, resp := doJSON(t, "PUT", srv.URL+"/api/models/retrieval", body); code != http.StatusOK {
			t.Fatalf("保存应 200，得 %d (%v)", code, resp)
		}
		if len(aud.events) != 1 {
			t.Fatalf("保存应落一条审计，得 %d 条", len(aud.events))
		}
	}
	want := map[string]any{
		"base_url": embedding.DefaultBaseURL, "embedding_model": embedding.EmbeddingModelName,
		"rerank_model": embedding.RerankModelName, "key_state": "none",
	}

	// 首次保存、不带密钥：全部出厂默认，没有密钥
	save(map[string]any{})
	assertAuditEvent(t, aud.events[0], audit.ActionRetrievalModelSet, "retrieval_model", "default", want)

	// 带密钥：换上了
	save(map[string]any{"api_key": "jina-plaintext-secret"})
	want["key_state"] = "set"
	assertAuditEvent(t, aud.events[0], audit.ActionRetrievalModelSet, "retrieval_model", "default", want)
	assertNoSecret(t, aud.events[0], "jina-plaintext-secret")

	// 改向量模型名、不重填密钥：沿用已存的
	save(map[string]any{"embedding_model": "embed-x"})
	want["embedding_model"], want["key_state"] = "embed-x", "kept"
	assertAuditEvent(t, aud.events[0], audit.ActionRetrievalModelSet, "retrieval_model", "default", want)
	assertNoSecret(t, aud.events[0], "jina-plaintext-secret")

	// 换了地址并重填密钥（向量模型名没带，落回出厂默认）
	save(map[string]any{"base_url": "https://emb.example.com/v1", "api_key": "emb-plaintext-secret"})
	want["base_url"], want["embedding_model"], want["key_state"] = "https://emb.example.com/v1", embedding.EmbeddingModelName, "set"
	assertAuditEvent(t, aud.events[0], audit.ActionRetrievalModelSet, "retrieval_model", "default", want)
	assertNoSecret(t, aud.events[0], "jina-plaintext-secret", "emb-plaintext-secret")

	// 地址不合法：400，不落
	aud.events = nil
	if code, _ := doJSON(t, "PUT", srv.URL+"/api/models/retrieval", map[string]any{"base_url": "emb.example.com"}); code != http.StatusBadRequest || len(aud.events) != 0 {
		t.Fatalf("地址不合法应 400 且不落审计，得 %d、%+v", code, aud.events)
	}
}

// 清除检索模型密钥落 retrieval_model.key_clear；本就没有密钥时什么都没发生，不落。
func TestRetrievalKeyClear_Audited(t *testing.T) {
	fm := &fakeModel{retrieval: llmconfig.RetrievalModel{EncryptedAPIKey: []byte("sealed:jina-plaintext-secret"), APIKeyLast4: "cret"}}
	aud := &fakeOpAudit{}
	srv := newTestServer(t, Deps{Models: fm, KeyEncrypter: fakeEncrypter{}, OpAudit: aud})
	defer srv.Close()

	if code, _ := doJSON(t, "DELETE", srv.URL+"/api/models/retrieval/key", nil); code != http.StatusOK {
		t.Fatalf("清除应 200，得 %d", code)
	}
	if len(aud.events) != 1 {
		t.Fatalf("应落一条审计，得 %d 条", len(aud.events))
	}
	if e := aud.events[0]; e.Action != audit.ActionRetrievalModelKeyClear || e.TargetKind != "retrieval_model" ||
		e.TargetID != "default" || !strings.HasPrefix(e.Actor, "user:") || len(e.Metadata) != 0 {
		t.Fatalf("审计内容不符: %+v", e)
	}

	aud.events = nil
	if code, _ := doJSON(t, "DELETE", srv.URL+"/api/models/retrieval/key", nil); code != http.StatusOK || len(aud.events) != 0 {
		t.Fatalf("已无密钥时再清应 200 且不落审计，得 %d、%+v", code, aud.events)
	}
}
