package httpapi

import (
	"context"
	"strings"
	"testing"

	"github.com/V3teran/liusha/internal/llmconfig"
)

// fakePeers 是 AccountPeers 的固定答案。
type fakePeers struct{ peers []llmconfig.Provider }

func (f fakePeers) SameAccount(context.Context, string) []llmconfig.Provider { return f.peers }

// 同一账号的其它行填了不同的账号并发上限：保存成功，响应里附一条提示——上限按账号合并、取较小
// 者生效，两行填得不一样时哪一行写的数都不会单独生效。
func TestSaveProvider_WarnsOnSameAccountConcurrencyMismatch(t *testing.T) {
	peers := fakePeers{peers: []llmconfig.Provider{
		{Code: "twin", DisplayName: "同账号另一个", Concurrency: 8},
	}}
	srv := newTestServer(t, Deps{Models: &fakeModel{}, KeyEncrypter: fakeEncrypter{}, AccountPeers: peers})
	defer srv.Close()

	code, body := doJSON(t, "POST", srv.URL+"/api/models/providers", map[string]any{
		"type": "openai_chat_completions", "base_url": "https://x", "display_name": "n",
		"default_model": "m", "api_key": "k", "context_window": 1000, "concurrency": 3,
	})
	if code != 200 {
		t.Fatalf("status=%d (%v)", code, body)
	}
	warn, _ := body["concurrency_warning"].(string)
	if warn == "" {
		t.Fatalf("同一账号上限不一致时应附提示，得 %v", body)
	}
	// 提示里要能认出是哪一行、各是多少
	for _, want := range []string{"同账号另一个", "8", "3", "较小"} {
		if !strings.Contains(warn, want) {
			t.Fatalf("提示应写明 %q：%s", want, warn)
		}
	}
}

// 同一个账号上填的是同一个值：不该打扰人。
func TestSaveProvider_NoWarningWhenConcurrencyAgrees(t *testing.T) {
	peers := fakePeers{peers: []llmconfig.Provider{
		{Code: "twin", DisplayName: "同账号另一个", Concurrency: 4},
	}}
	srv := newTestServer(t, Deps{Models: &fakeModel{}, KeyEncrypter: fakeEncrypter{}, AccountPeers: peers})
	defer srv.Close()

	code, body := doJSON(t, "POST", srv.URL+"/api/models/providers", map[string]any{
		"type": "openai_chat_completions", "base_url": "https://x", "display_name": "n",
		"default_model": "m", "api_key": "k", "context_window": 1000, "concurrency": 4,
	})
	if code != 200 {
		t.Fatalf("status=%d (%v)", code, body)
	}
	if _, ok := body["concurrency_warning"]; ok {
		t.Fatalf("上限一致时不该有提示，得 %v", body)
	}
}

// 没注入这个能力（或认不出账号）：保存照常成功，只是没有提示。
func TestSaveProvider_ConcurrencyWarningIsOptional(t *testing.T) {
	srv := newTestServer(t, Deps{Models: &fakeModel{}, KeyEncrypter: fakeEncrypter{}})
	defer srv.Close()

	code, body := doJSON(t, "POST", srv.URL+"/api/models/providers", map[string]any{
		"type": "openai_chat_completions", "base_url": "https://x", "display_name": "n",
		"default_model": "m", "api_key": "k", "context_window": 1000,
	})
	if code != 200 {
		t.Fatalf("status=%d (%v)", code, body)
	}
	if _, ok := body["concurrency_warning"]; ok {
		t.Fatalf("没有这个能力时不该有提示，得 %v", body)
	}
}
