package llm_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/llmtest"
)

// 三个成员使用同一地址。前两名共用账号，假模型只应收到第三名的调用。
type accountStore struct{ base string }

func (s accountStore) Pools(context.Context) (map[llm.CallRole][]llm.PoolMember, error) {
	pools := make(map[llm.CallRole][]llm.PoolMember)
	for role, code := range map[llm.CallRole]string{llm.CallPlanner: "a", llm.CallEvaluator: "a2", llm.CallCompaction: "b"} {
		pools[role] = []llm.PoolMember{{Code: code, Tier: 1, Enabled: true, HasKey: true, ContextWindow: 128000}}
	}
	return pools, nil
}

func (s accountStore) GetProviderSpec(_ context.Context, code string) (llm.ProviderSpec, error) {
	key := "shared"
	if code == "b" {
		key = "other"
	}
	return llm.ProviderSpec{
		Code: code, Type: llm.ProviderTypeOpenAIChatCompletions, BaseURL: s.base,
		Model: code, APIKey: key, MaxTokens: 16, ContextWindow: 128000, Concurrency: 1,
	}, nil
}

func TestRouter_ConcurrencyIsEnforcedPerAccount(t *testing.T) {
	model := llmtest.New(llmtest.WithKey("other")).Reply("ok")
	base := model.Server(t).URL
	r := llm.NewRouterWithOpts(accountStore{base}, llm.RetryOptions{})
	quota := llm.NewProcessQuota()
	r.SetQuota(quota)
	release, err := quota.Acquire(t.Context(), llm.AccountID(base, "shared"), 1, false)
	require.NoError(t, err)
	defer release()

	// 只在假时钟里等名额，真实回环请求留在外面。每次请求各有一份预算。
	synctest.Test(t, func(t *testing.T) {
		for _, role := range []llm.CallRole{llm.CallPlanner, llm.CallEvaluator} {
			ctx, cancel := context.WithTimeout(t.Context(), 160*time.Millisecond)
			p, err := r.For(ctx, role)
			require.NoError(t, err)
			start := time.Now()
			_, err = p.Complete(ctx, llm.Request{})
			cancel()
			require.ErrorIs(t, err, llm.ErrInflightBusy, "同账号的 %s 不应拿到名额", role)
			require.Equal(t, 80*time.Millisecond, time.Since(start), "%s 应有独立的排队预算", role)
		}
	})
	require.Empty(t, model.Calls())
	p, err := r.For(t.Context(), llm.CallCompaction)
	require.NoError(t, err)
	resp, err := p.Complete(t.Context(), llm.Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "ping"}}})
	require.NoError(t, err, "另一个账号的调用应照常发出")
	require.Equal(t, "ok", resp.Content)
	require.Len(t, model.Calls(), 1)
}
