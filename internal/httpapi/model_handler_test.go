package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	fwllm "github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/llmconfig"
)

// pgxErrNoRows 复用底层 store 的 not-found 语义供 mock 返回。
func pgxErrNoRows() error { return pgx.ErrNoRows }

// fakeModel 是 ModelAPI 的内存实现，记录调用以断言 handler 编排。
// fkOn 里的方法名（"delete_provider"/"set_pool"）触发 23503，模拟 FK 约束。
type fakeModel struct {
	providers   []llmconfig.Provider
	poolMembers []llmconfig.PoolMember

	savedProvider *llmconfig.ProviderParams
	savedPool     []llmconfig.PoolMemberParams
	clearedPool   []string // 记录被清空的角色
	deleted       []string // 记录被删的 provider code

	fkOn          map[string]bool // 方法名 → 是否返回 FK 违反
	getErr        error
	updateMissing bool  // UpdateProvider 模拟目标不存在
	deleteMissing bool  // DeleteProvider 模拟目标不存在
	poolErr       error // SetPool 的返回错误

	retrieval        llmconfig.RetrievalModel // 当前检索模型配置行（零值 = 全部出厂默认）
	savedRetrieval   *llmconfig.RetrievalParams
	retrievalCleared bool
}

// ── 检索模型配置（内存单行）──────────────────────────────────────────

func (f *fakeModel) RetrievalModel(context.Context) (llmconfig.RetrievalModel, error) {
	return f.retrieval, nil
}

func (f *fakeModel) SetRetrievalModel(_ context.Context, p llmconfig.RetrievalParams) (llmconfig.RetrievalModel, error) {
	r := llmconfig.RetrievalModel{
		BaseURL: p.BaseURL, EmbeddingModel: p.EmbeddingModel, RerankModel: p.RerankModel,
		UpdatedAt: time.Now(),
	}
	if p.KeepExistingKey {
		r.EncryptedAPIKey = f.retrieval.EncryptedAPIKey
		r.APIKeyLast4 = f.retrieval.APIKeyLast4
	} else {
		r.EncryptedAPIKey = p.EncryptedAPIKey
		r.APIKeyLast4 = p.APIKeyLast4
	}
	f.retrieval = r
	saved := p
	f.savedRetrieval = &saved
	return r, nil
}

func (f *fakeModel) ClearRetrievalKey(context.Context) (bool, error) {
	had := f.retrieval.HasKey()
	f.retrieval.EncryptedAPIKey = nil
	f.retrieval.APIKeyLast4 = ""
	f.retrievalCleared = true
	return had, nil
}

func fkErr() error { return &pgconn.PgError{Code: "23503", Message: "FK violation"} }

func (f *fakeModel) ListProviders(_ context.Context, onlyEnabled bool) ([]llmconfig.Provider, error) {
	if !onlyEnabled {
		return f.providers, nil
	}
	out := make([]llmconfig.Provider, 0, len(f.providers))
	for _, p := range f.providers {
		if p.Enabled {
			out = append(out, p)
		}
	}
	return out, nil
}
func (f *fakeModel) ProviderByCode(_ context.Context, key string) (llmconfig.Provider, error) {
	if f.getErr != nil {
		return llmconfig.Provider{}, f.getErr
	}
	for _, p := range f.providers {
		if p.Code == key {
			return p, nil
		}
	}
	return llmconfig.Provider{}, pgxErrNoRows()
}
func (f *fakeModel) CreateProvider(_ context.Context, p llmconfig.ProviderParams) (llmconfig.Provider, error) {
	for _, existing := range f.providers {
		if existing.Code == p.Code {
			return llmconfig.Provider{}, fmt.Errorf("provider %q 已存在: %w", p.Code, llmconfig.ErrConflict)
		}
	}
	f.savedProvider = &p
	created := providerFromParams(p)
	f.providers = append(f.providers, created)
	return created, nil
}
func (f *fakeModel) UpdateProvider(_ context.Context, p llmconfig.ProviderParams) (llmconfig.Provider, error) {
	if f.updateMissing {
		return llmconfig.Provider{}, fmt.Errorf("update provider %q: %w", p.Code, pgxErrNoRows())
	}
	f.savedProvider = &p
	updated := providerFromParams(p)
	for i, existing := range f.providers {
		if existing.Code != p.Code {
			continue
		}
		if p.KeepExistingKey { // 编辑未重填密钥：沿用已存的
			updated.EncryptedAPIKey, updated.APIKeyLast4 = existing.EncryptedAPIKey, existing.APIKeyLast4
		}
		f.providers[i] = updated
	}
	return updated, nil
}
func providerFromParams(p llmconfig.ProviderParams) llmconfig.Provider {
	return llmconfig.Provider{
		Code: p.Code, Type: p.Type, BaseURL: p.BaseURL, DefaultModel: p.DefaultModel,
		EncryptedAPIKey: p.EncryptedAPIKey, MaxTokens: p.MaxTokens, ReasoningEffort: p.ReasoningEffort,
		SupportsTools: p.SupportsTools, SupportsVision: p.SupportsVision, ContextWindow: p.ContextWindow,
		DisplayName: p.DisplayName, Description: p.Description, SortOrder: p.SortOrder, Enabled: p.Enabled,
		AuthScheme: p.AuthScheme, OutputLimitParam: p.OutputLimitParam, Concurrency: p.Concurrency,
	}
}
func (f *fakeModel) DeleteProvider(_ context.Context, key string) (llmconfig.Provider, error) {
	if f.fkOn["delete_provider"] {
		return llmconfig.Provider{}, fkErr()
	}
	if f.deleteMissing {
		return llmconfig.Provider{}, fmt.Errorf("delete provider %q: %w", key, pgxErrNoRows())
	}
	f.deleted = append(f.deleted, key)
	for i, p := range f.providers {
		if p.Code == key {
			f.providers = slices.Delete(f.providers, i, i+1)
			return p, nil
		}
	}
	return llmconfig.Provider{Code: key}, nil
}

func (f *fakeModel) ListPoolMembers(_ context.Context) ([]llmconfig.PoolMember, error) {
	return f.poolMembers, nil
}
func (f *fakeModel) SetPool(_ context.Context, role string, members []llmconfig.PoolMemberParams) ([]llmconfig.PoolMember, error) {
	if f.fkOn["set_pool"] {
		return nil, fkErr()
	}
	if f.poolErr != nil {
		return nil, f.poolErr
	}
	f.savedPool = members
	out := make([]llmconfig.PoolMember, 0, len(members))
	for _, m := range members {
		out = append(out, llmconfig.PoolMember{Role: role, ProviderCode: m.ProviderCode, Tier: m.Tier})
	}
	// 整份替换：这个角色原有的成员让位，别的角色不动
	kept := f.poolMembers[:0:0]
	for _, m := range f.poolMembers {
		if m.Role != role {
			kept = append(kept, m)
		}
	}
	f.poolMembers = append(kept, out...)
	return out, nil
}
func (f *fakeModel) ClearPool(_ context.Context, role string) ([]llmconfig.PoolMember, error) {
	f.clearedPool = append(f.clearedPool, role)
	var removed []llmconfig.PoolMember
	kept := f.poolMembers[:0:0]
	for _, m := range f.poolMembers {
		if m.Role == role {
			removed = append(removed, m)
		} else {
			kept = append(kept, m)
		}
	}
	f.poolMembers = kept
	return removed, nil
}

// fakeEncrypter 是 KeyEncrypter 的测试替身：不做真加密，只加前缀方便断言「确实经过加密路径」。
type fakeEncrypter struct{}

func (fakeEncrypter) Encrypt(plaintext string) ([]byte, error) {
	return []byte("sealed:" + plaintext), nil
}

// TestListProviders_ReturnsAllWithKeyPresent：GET /models/providers 全量含 disabled，
// 每条附 key_present（是否已有可用密钥来源）但绝不含密钥值本身（明文或密文）。
func TestListProviders_ReturnsAllWithKeyPresent(t *testing.T) {
	fm := &fakeModel{providers: []llmconfig.Provider{
		{Code: "deepseek", Type: "openai_chat_completions", BaseURL: "https://api.deepseek.com", DefaultModel: "deepseek-chat", EncryptedAPIKey: []byte("sealed:x"), ContextWindow: 64000, Enabled: true},
		{Code: "qwen", Type: "openai_chat_completions", BaseURL: "https://x", DefaultModel: "qwen-max", ContextWindow: 32000, Enabled: false},
	}}
	srv := newTestServer(t, Deps{Models: fm})
	defer srv.Close()

	code, body := doJSON(t, "GET", srv.URL+"/api/models/providers", nil)
	if code != 200 {
		t.Fatalf("status=%d", code)
	}
	arr, _ := body["providers"].([]any)
	if len(arr) != 2 {
		t.Fatalf("应返回全量含 disabled，got %d", len(arr))
	}
	first, _ := arr[0].(map[string]any)
	for _, k := range []string{"code", "type", "base_url", "default_model", "key_present", "context_window", "enabled"} {
		if _, ok := first[k]; !ok {
			t.Fatalf("缺字段 %q: %v", k, first)
		}
	}
	if first["key_present"] != true {
		t.Fatalf("deepseek 已加密存密钥应 key_present=true: %v", first)
	}
	// 铁律：响应绝不含密钥值本身（无论明文还是密文）
	if _, hasKey := first["api_key"]; hasKey {
		t.Fatalf("响应不应含 api_key 字段: %v", first)
	}
	if _, hasEnc := first["encrypted_api_key"]; hasEnc {
		t.Fatalf("响应不应含 encrypted_api_key 字段: %v", first)
	}
	second, _ := arr[1].(map[string]any)
	if second["key_present"] != false {
		t.Fatalf("qwen 无密钥来源应 key_present=false: %v", second)
	}
}

// TestSaveProvider_ValidationRejects：缺关键字段或 type 非法 → 400 中文。
func TestSaveProvider_ValidationRejects(t *testing.T) {
	srv := newTestServer(t, Deps{Models: &fakeModel{}, KeyEncrypter: fakeEncrypter{}})
	defer srv.Close()

	cases := []struct {
		name string
		body map[string]any
	}{
		{"缺显示名称", map[string]any{"type": "openai_chat_completions", "base_url": "https://x", "default_model": "m", "api_key": "k", "context_window": 1}},
		{"type 非法", map[string]any{"type": "foo", "base_url": "https://x", "display_name": "n", "default_model": "m", "api_key": "k", "context_window": 1}},
		{"缺 base_url", map[string]any{"type": "openai_chat_completions", "display_name": "n", "default_model": "m", "api_key": "k", "context_window": 1}},
		{"base_url 非完整地址", map[string]any{"type": "openai_chat_completions", "base_url": "u", "display_name": "n", "default_model": "m", "api_key": "k", "context_window": 1}},
		{"新建缺 api_key", map[string]any{"type": "openai_chat_completions", "base_url": "https://x", "display_name": "n", "default_model": "m", "context_window": 1}},
		{"context_window 为负", map[string]any{"type": "openai_chat_completions", "base_url": "https://x", "display_name": "n", "default_model": "m", "api_key": "k", "context_window": -1}},
		{"max_tokens 为负", map[string]any{"type": "openai_chat_completions", "base_url": "https://x", "display_name": "n", "default_model": "m", "api_key": "k", "max_tokens": -1}},
		{"思考深度不在档位表里", map[string]any{"type": "openai_chat_completions", "base_url": "https://x", "display_name": "n", "default_model": "m", "api_key": "k", "reasoning_effort": "xhigh"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, body := doJSON(t, "POST", srv.URL+"/api/models/providers", tc.body)
			if code != 400 {
				t.Fatalf("want 400, got %d (%v)", code, body)
			}
			if _, ok := body["error"].(string); !ok {
				t.Fatalf("缺中文 error 字段: %v", body)
			}
		})
	}
}

// TestSaveProvider_WiresParams：合法 POST → CreateProvider 收到加密后的密文（非明文）与思考深度。
func TestSaveProvider_WiresParams(t *testing.T) {
	fm := &fakeModel{}
	srv := newTestServer(t, Deps{Models: fm, KeyEncrypter: fakeEncrypter{}})
	defer srv.Close()

	code, _ := doJSON(t, "POST", srv.URL+"/api/models/providers", map[string]any{
		"code": "anthropic", "type": "anthropic_messages", "base_url": "https://api.anthropic.com",
		"display_name": "n", "default_model": "claude", "api_key": "sk-real-secret", "context_window": 200000,
		"supports_vision": true, "enabled": true, "max_tokens": 8192, "reasoning_effort": "high",
	})
	if code != 200 {
		t.Fatalf("status=%d", code)
	}
	if fm.savedProvider == nil {
		t.Fatal("CreateProvider 未被调用")
	}
	if fm.savedProvider.Code != "anthropic" || !fm.savedProvider.SupportsVision || fm.savedProvider.ReasoningEffort != "high" {
		t.Fatalf("参数未透传: %+v", fm.savedProvider)
	}
	if string(fm.savedProvider.EncryptedAPIKey) != "sealed:sk-real-secret" {
		t.Fatalf("api_key 应经加密器处理，不应是明文: %v", fm.savedProvider.EncryptedAPIKey)
	}
}

// TestSaveProvider_FillsLimitDefaults：没填上下文窗口与单次最大输出 → 落成缺省后保存（缺省在
// 入口落定，落库的行恒为正数；响应里带回的就是保存的值）。
func TestSaveProvider_FillsLimitDefaults(t *testing.T) {
	fm := &fakeModel{}
	srv := newTestServer(t, Deps{Models: fm, KeyEncrypter: fakeEncrypter{}})
	defer srv.Close()

	code, body := doJSON(t, "POST", srv.URL+"/api/models/providers", map[string]any{
		"type": "openai_chat_completions", "base_url": "https://x", "display_name": "n", "default_model": "m", "api_key": "k",
	})
	if code != 200 {
		t.Fatalf("status=%d (%v)", code, body)
	}
	if fm.savedProvider.MaxTokens != llmconfig.DefaultMaxTokens || fm.savedProvider.ContextWindow != llmconfig.DefaultContextWindow {
		t.Fatalf("没填的上限应落成缺省，实际 %+v", fm.savedProvider)
	}
	provider, _ := body["provider"].(map[string]any)
	if provider["max_tokens"] != float64(llmconfig.DefaultMaxTokens) || provider["context_window"] != float64(llmconfig.DefaultContextWindow) {
		t.Fatalf("响应应带回落成缺省后的值: %v", provider)
	}
}

// TestSaveProvider_GeneratesCode：POST 不带 code → 服务端生成 UUID 标识符。
func TestSaveProvider_GeneratesCode(t *testing.T) {
	fm := &fakeModel{}
	srv := newTestServer(t, Deps{Models: fm, KeyEncrypter: fakeEncrypter{}})
	defer srv.Close()

	code, _ := doJSON(t, "POST", srv.URL+"/api/models/providers", map[string]any{
		"type": "openai_chat_completions", "base_url": "https://x", "display_name": "n", "default_model": "m",
		"api_key": "k", "context_window": 1,
	})
	if code != 200 {
		t.Fatalf("status=%d", code)
	}
	if fm.savedProvider == nil {
		t.Fatal("CreateProvider 未被调用")
	}
	if len(fm.savedProvider.Code) < 32 {
		t.Fatalf("code 应为服务端生成的 UUID: %q", fm.savedProvider.Code)
	}
}

// TestSaveProvider_EditWithoutAPIKeyKeepsExisting：PUT 不带 api_key → KeepExistingKey，不清空已存密钥。
func TestSaveProvider_EditWithoutAPIKeyKeepsExisting(t *testing.T) {
	fm := &fakeModel{providers: []llmconfig.Provider{{Code: "deepseek", Type: "openai_chat_completions", BaseURL: "https://api.deepseek.com"}}}
	srv := newTestServer(t, Deps{Models: fm, KeyEncrypter: fakeEncrypter{}})
	defer srv.Close()

	code, _ := doJSON(t, "PUT", srv.URL+"/api/models/providers/deepseek", map[string]any{
		"type": "openai_chat_completions", "base_url": "https://api.deepseek.com",
		"display_name": "n", "default_model": "deepseek-chat", "context_window": 64000, "enabled": true,
	})
	if code != 200 {
		t.Fatalf("status=%d", code)
	}
	if fm.savedProvider == nil || !fm.savedProvider.KeepExistingKey || fm.savedProvider.Code != "deepseek" {
		t.Fatalf("未重填 api_key 应设 KeepExistingKey: %+v", fm.savedProvider)
	}
}

// TestSaveProvider_NoEncrypterMeansRouteNotRegistered：缺 KeyEncrypter 时写路径不注册（404），
// fail-closed——不能让前端明文 API Code 落到一个不会加密的路径。
func TestSaveProvider_NoEncrypterMeansRouteNotRegistered(t *testing.T) {
	srv := newTestServer(t, Deps{Models: &fakeModel{}}) // 无 KeyEncrypter
	defer srv.Close()

	code, _ := doJSON(t, "POST", srv.URL+"/api/models/providers", map[string]any{
		"type": "openai_chat_completions", "base_url": "https://x", "display_name": "n", "default_model": "m", "api_key": "k", "context_window": 1,
	})
	if code != 404 {
		t.Fatalf("缺加密器时写路径应不注册（404），got %d", code)
	}
}

// TestDeleteProvider_RestrictConflict：被角色路由 FK 引用 → 409 中文。
func TestDeleteProvider_RestrictConflict(t *testing.T) {
	fm := &fakeModel{fkOn: map[string]bool{"delete_provider": true}}
	srv := newTestServer(t, Deps{Models: fm})
	defer srv.Close()

	code, body := doJSON(t, "DELETE", srv.URL+"/api/models/providers/deepseek", nil)
	if code != 409 {
		t.Fatalf("want 409, got %d (%v)", code, body)
	}
	if _, ok := body["error"].(string); !ok {
		t.Fatalf("缺中文 error 字段: %v", body)
	}
}

// TestListPools_ReturnsEveryRole：GET /models/pools 返回每个角色的池（含空池，界面据此
// 渲染整张表），成员按顺位。
func TestListPools_ReturnsEveryRole(t *testing.T) {
	fm := &fakeModel{
		poolMembers: []llmconfig.PoolMember{
			{Role: "planner", ProviderCode: "deepseek", Tier: 1},
			{Role: "planner", ProviderCode: "glm", Tier: 2},
			{Role: "assistant", ProviderCode: "cheap", Tier: 1},
		},
	}
	srv := newTestServer(t, Deps{Models: fm})
	defer srv.Close()

	code, body := doJSON(t, "GET", srv.URL+"/api/models/pools", nil)
	if code != 200 {
		t.Fatalf("status=%d", code)
	}
	if len(body) != 1 {
		t.Fatalf("响应只含 pools 一个字段: %v", body)
	}
	pools, _ := body["pools"].([]any)
	if len(pools) != len(fwllm.CallRoles)+1 {
		t.Fatalf("应为每个角色 + 缺省池各一项，实际 %d 项", len(pools))
	}
	first, _ := pools[0].(map[string]any)
	if first["role"] != "planner" {
		t.Fatalf("角色次序应按词表（planner 在前），实际 %v", first["role"])
	}
	if got := first["members"].([]any); len(got) != 2 {
		t.Fatalf("planner 应有 2 名成员，实际 %v", got)
	}
}

// TestSavePool_FKConflict：provider_code 不存在撞 FK → 409。
func TestSavePool_FKConflict(t *testing.T) {
	fm := &fakeModel{fkOn: map[string]bool{"set_pool": true}}
	srv := newTestServer(t, Deps{Models: fm})
	defer srv.Close()

	code, _ := doJSON(t, "PUT", srv.URL+"/api/models/pools/planner",
		map[string]any{"members": []map[string]any{{"provider_code": "ghost", "tier": 1}}})
	if code != 409 {
		t.Fatalf("want 409, got %d", code)
	}
}

// TestSavePool_Wires：合法 PUT → SetPool 收到 role(路径) 与整份成员表（顺位原样）。
func TestSavePool_Wires(t *testing.T) {
	fm := &fakeModel{}
	srv := newTestServer(t, Deps{Models: fm})
	defer srv.Close()

	code, _ := doJSON(t, "PUT", srv.URL+"/api/models/pools/planner", map[string]any{
		"members": []map[string]any{
			{"provider_code": "deepseek", "tier": 1},
			{"provider_code": "glm", "tier": 2},
		},
	})
	if code != 200 {
		t.Fatalf("status=%d", code)
	}
	if len(fm.savedPool) != 2 || fm.savedPool[0].Role != "planner" ||
		fm.savedPool[1].ProviderCode != "glm" || fm.savedPool[1].Tier != 2 {
		t.Fatalf("池未透传: %+v", fm.savedPool)
	}
}

// TestSavePool_MissingProviderCode：缺 provider_code → 400。
func TestSavePool_MissingProviderCode(t *testing.T) {
	srv := newTestServer(t, Deps{Models: &fakeModel{}})
	defer srv.Close()

	code, _ := doJSON(t, "PUT", srv.URL+"/api/models/pools/planner", map[string]any{"members": []map[string]any{{"tier": 1}}})
	if code != 400 {
		t.Fatalf("want 400, got %d", code)
	}
}

// TestClearPool_OK：DELETE /models/pools/:role → 200，记录清空。
func TestClearPool_OK(t *testing.T) {
	fm := &fakeModel{}
	srv := newTestServer(t, Deps{Models: fm})
	defer srv.Close()

	code, _ := doJSON(t, "DELETE", srv.URL+"/api/models/pools/planner", nil)
	if code != 200 {
		t.Fatalf("status=%d", code)
	}
	if len(fm.clearedPool) != 1 || fm.clearedPool[0] != "planner" {
		t.Fatalf("未记录清空: %v", fm.clearedPool)
	}
}

// TestProviderWriteSemantics：POST 只新建（重复 code → 409）；PUT 只改路径指向的
// provider（不存在 → 404、请求体 code 与路径不一致 → 400）。
func TestProviderWriteSemantics(t *testing.T) {
	valid := map[string]any{"type": "openai_chat_completions", "base_url": "https://x", "display_name": "n", "default_model": "m", "context_window": 1}
	with := func(extra map[string]any) map[string]any {
		out := map[string]any{}
		for k, v := range valid {
			out[k] = v
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	cases := []struct {
		name   string
		fm     *fakeModel
		method string
		path   string
		body   map[string]any
		want   int
	}{
		{"POST 重复 code", &fakeModel{providers: []llmconfig.Provider{{Code: "dup"}}}, "POST", "/api/models/providers", with(map[string]any{"code": "dup", "api_key": "k"}), 409},
		// 读得到、写的时候那一行已经不在了（读与写之间被删）：写这一步报不存在
		{"PUT 不存在", &fakeModel{updateMissing: true, providers: []llmconfig.Provider{{Code: "ghost", BaseURL: "https://x"}}}, "PUT", "/api/models/providers/ghost", valid, 404},
		{"PUT 体内 code 与路径不一致", &fakeModel{}, "PUT", "/api/models/providers/a", with(map[string]any{"code": "b"}), 400},
		{"PUT 只带路径 code", &fakeModel{providers: []llmconfig.Provider{{Code: "a", BaseURL: "https://x"}}}, "PUT", "/api/models/providers/a", valid, 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newTestServer(t, Deps{Models: tc.fm, KeyEncrypter: fakeEncrypter{}})
			defer srv.Close()
			code, body := doJSON(t, tc.method, srv.URL+tc.path, tc.body)
			if code != tc.want {
				t.Fatalf("want %d, got %d (%v)", tc.want, code, body)
			}
		})
	}
}

// TestProviderNotFound：读/删的「不存在」统一 404 中文；清除密钥的接口已删除（密钥只有前端
// 填写这一种来源，没有可回落的去处）。
func TestProviderNotFound(t *testing.T) {
	cases := []struct {
		name   string
		fm     *fakeModel
		method string
		path   string
		want   int
	}{
		{"GET 不存在", &fakeModel{}, "GET", "/api/models/providers/ghost", 404},
		{"DELETE 不存在", &fakeModel{deleteMissing: true}, "DELETE", "/api/models/providers/ghost", 404},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newTestServer(t, Deps{Models: tc.fm})
			defer srv.Close()
			code, body := doJSON(t, tc.method, srv.URL+tc.path, nil)
			if code != tc.want {
				t.Fatalf("want %d, got %d (%v)", tc.want, code, body)
			}
			if msg, _ := body["error"].(string); msg == "" || strings.Contains(msg, "no rows") {
				t.Fatalf("错误消息应为中文且不外透驱动原文: %v", body)
			}
		})
	}
}

// TestSavePool_InvalidRole：角色不在词表内 → 400（store 校验经 respondErr 收敛）。
func TestSavePool_InvalidRole(t *testing.T) {
	fm := &fakeModel{poolErr: fmt.Errorf("非法角色: %w", llmconfig.ErrInvalid)}
	srv := newTestServer(t, Deps{Models: fm})
	defer srv.Close()

	code, _ := doJSON(t, "PUT", srv.URL+"/api/models/pools/whatever",
		map[string]any{"members": []map[string]any{{"provider_code": "deepseek", "tier": 1}}})
	if code != 400 {
		t.Fatalf("want 400, got %d", code)
	}
}

// TestProviderJSON_KeyPresent：key_present 反映是否已设置密钥；响应不含任何密钥来源以外的
// 字段（不再有 api_key_env）；思考深度随响应返回。
func TestProviderJSON_KeyPresent(t *testing.T) {
	got := providerJSON(llmconfig.Provider{})
	if got["key_present"] != false {
		t.Fatalf("未设置密钥应 key_present=false: %v", got)
	}
	if _, ok := got["api_key_env"]; ok {
		t.Fatalf("响应不应再有 api_key_env: %v", got)
	}
	got = providerJSON(llmconfig.Provider{EncryptedAPIKey: []byte("sealed"), APIKeyLast4: "9f2c", ReasoningEffort: "medium"})
	if got["key_present"] != true || got["key_last4"] != "9f2c" || got["reasoning_effort"] != "medium" {
		t.Fatalf("已设置密钥应 key_present=true 且带尾号与思考深度: %v", got)
	}
}

// 「恢复使用环境变量」接口已删除：路由不存在。
func TestProviderKeyRestoreRouteRemoved(t *testing.T) {
	srv := newTestServer(t, Deps{Models: &fakeModel{}})
	defer srv.Close()
	if code, _ := doJSON(t, "DELETE", srv.URL+"/api/models/providers/a/key", nil); code != 404 {
		t.Fatalf("DELETE /models/providers/:code/key 应不存在（404），got %d", code)
	}
}

// doJSON 发一条带鉴权的请求，返回状态码 + 解码后的 body。
func doJSON(t *testing.T, method, url string, body any) (int, map[string]any) {
	t.Helper()
	var rdr *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req, _ := http.NewRequest(method, url, rdr)
	req.AddCookie(testSessionCookie())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}
