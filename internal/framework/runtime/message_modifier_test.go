package runtime

import (
	"context"
	"fmt"
	"io"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/framework/llm"
)

func TestValidateModifier(t *testing.T) {
	modifier := NewValidateModifier(100)

	t.Run("Valid messages", func(t *testing.T) {
		messages := []llm.Message{
			{Role: llm.RoleUser, Content: "短消息"},
			{Role: llm.RoleAssistant, Content: "回复"},
		}

		_, err := modifier.Modify(t.Context(), messages)
		if err != nil {
			t.Errorf("expected no error, got %v", err)
		}
	})

	t.Run("Message too long", func(t *testing.T) {
		longContent := make([]byte, 101)
		for i := range longContent {
			longContent[i] = 'a'
		}

		messages := []llm.Message{
			{Role: llm.RoleUser, Content: string(longContent)},
		}

		_, err := modifier.Modify(t.Context(), messages)
		if err == nil {
			t.Error("expected error for too long message, got nil")
		}
	})

	t.Run("Empty role", func(t *testing.T) {
		messages := []llm.Message{
			{Role: "", Content: "无角色"},
		}

		_, err := modifier.Modify(t.Context(), messages)
		if err == nil {
			t.Error("expected error for empty role, got nil")
		}
	})
}

func TestMessageModifierChain(t *testing.T) {
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "系统提示"},
		{Role: llm.RoleUser, Content: "用户消息1"},
		{Role: llm.RoleAssistant, Content: "助手消息1"},
		{Role: llm.RoleUser, Content: "用户消息2"},
		{Role: llm.RoleAssistant, Content: "助手消息2"},
		{Role: llm.RoleUser, Content: "用户消息3"},
	}

	t.Run("FailFast strategy", func(t *testing.T) {
		chain := NewCompactionChain(8, "test", nil, testTimeouts) // 预算 8 token：朴素保留装不下全量历史

		result, err := chain.Apply(t.Context(), messages)
		if err != nil {
			t.Fatalf("Apply failed: %v", err)
		}

		// 压缩生效：消息数变少，且压缩后首条非 system 是 user（占位/纪要）
		if len(result) >= len(messages) {
			t.Errorf("expected compaction, got %d messages (input %d)", len(result), len(messages))
		}
		if result[1].Role != llm.RoleUser {
			t.Errorf("压缩后首条非 system 应为 user, got %s", result[1].Role)
		}
	})

	t.Run("Skip strategy", func(t *testing.T) {
		// 创建一个会失败的修改器
		failingModifier := &mockFailingModifier{}

		chain := NewMessageModifierChain(
			[]MessageModifier{
				failingModifier,
				NewContextCompactor(8, "test", nil, testDistillTimeout), // 跳过失败者后压缩仍应执行
			},
			ErrorStrategySkip,
			RetryConfig{MaxAttempts: 0},
			10,
		)

		result, err := chain.Apply(t.Context(), messages)
		if err != nil {
			t.Fatalf("Apply failed: %v", err)
		}

		if len(result) >= len(messages) {
			t.Errorf("expected compaction after skipping failed modifier, got %d messages", len(result))
		}
	})
}

// 压缩之后的长度校验哨兵：单条超长消息越线即失败（fail-fast）——压缩解决体量问题，哨兵守住
// 不变量。哨兵是确定性的：当场交还，不重试、不等待。
func TestCompactionChain_ValidationSentinel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		messages := []llm.Message{
			{Role: llm.RoleSystem, Content: "系统提示"},
			{Role: llm.RoleUser, Content: string(make([]byte, 100001))},
		}
		chain := NewCompactionChain(1<<20, "test", nil, testTimeouts)
		started := time.Now()
		_, err := chain.Apply(context.Background(), messages) //nolint:usetesting // 气泡内的上下文必须诞生于气泡内：t.Context() 的取消发生在气泡外
		require.ErrorIs(t, err, ErrMessageTooLong)
		assert.Zero(t, time.Since(started), "确定性失败不重试")
	})
}

// flakyModifier 按给的先后依次失败，用完之后原样放行；数自己被调用了几次。
type flakyModifier struct {
	failures []error
	calls    int
}

func (m *flakyModifier) Modify(_ context.Context, messages []llm.Message) ([]llm.Message, error) {
	m.calls++
	if len(m.failures) == 0 {
		return messages, nil
	}
	err := m.failures[0]
	m.failures = m.failures[1:]
	return nil, err
}

var passable = []llm.Message{{Role: llm.RoleUser, Content: "短消息"}}

// 链只重试瞬时错误（网络、超时、限流），按指数退避、封顶之后不再增长；确定性失败与被取消的
// 那一次当场交还；重试用尽交还最后一次的错误。
func TestMessageModifierChainRetriesOnlyTransientFailures(t *testing.T) {
	t.Run("瞬时失败按指数退避重试到成功", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			m := &flakyModifier{failures: []error{io.ErrUnexpectedEOF, fmt.Errorf("蒸馏: %w", context.DeadlineExceeded)}}
			chain := NewMessageModifierChain([]MessageModifier{m}, ErrorStrategyFailFast, DefaultRetryConfig(), 60)
			started := time.Now()
			_, err := chain.Apply(context.Background(), passable) //nolint:usetesting // 气泡内的上下文必须诞生于气泡内：t.Context() 的取消发生在气泡外
			require.NoError(t, err)
			assert.Equal(t, 3, m.calls)
			assert.Equal(t, 300*time.Millisecond, time.Since(started), "两次退避：100ms、200ms")
		})
	})
	t.Run("退避封顶", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			dropped := fmt.Errorf("dial tcp: %w", io.EOF)
			m := &flakyModifier{failures: []error{dropped, dropped, dropped, dropped, dropped}}
			cfg := RetryConfig{MaxAttempts: 5, InitialBackoff: time.Second, MaxBackoff: 3 * time.Second, ShouldRetry: llm.IsTransient}
			chain := NewMessageModifierChain([]MessageModifier{m}, ErrorStrategyFailFast, cfg, 60)
			started := time.Now()
			_, err := chain.Apply(context.Background(), passable) //nolint:usetesting // 气泡内的上下文必须诞生于气泡内：t.Context() 的取消发生在气泡外
			require.NoError(t, err)
			assert.Equal(t, 6, m.calls)
			assert.Equal(t, 12*time.Second, time.Since(started), "1s、2s、3s、3s、3s")
		})
	})
	t.Run("确定性失败当场交还", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			tooLong := fmt.Errorf("消息 1 超过长度上限: %w", ErrMessageTooLong)
			m := &flakyModifier{failures: []error{tooLong, tooLong, tooLong}}
			chain := NewMessageModifierChain([]MessageModifier{m}, ErrorStrategyFailFast, DefaultRetryConfig(), 60)
			started := time.Now()
			_, err := chain.Apply(context.Background(), passable) //nolint:usetesting // 气泡内的上下文必须诞生于气泡内：t.Context() 的取消发生在气泡外
			require.ErrorIs(t, err, ErrMessageTooLong)
			assert.Equal(t, 1, m.calls, "同一个消息重试多少次都一样")
			assert.Zero(t, time.Since(started))
		})
	})
	t.Run("重试用尽交还最后一次的错误", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			m := &flakyModifier{failures: []error{io.EOF, io.EOF, llm.ErrStreamTruncated}}
			chain := NewMessageModifierChain([]MessageModifier{m}, ErrorStrategyFailFast, DefaultRetryConfig(), 60)
			started := time.Now()
			_, err := chain.Apply(context.Background(), passable) //nolint:usetesting // 气泡内的上下文必须诞生于气泡内：t.Context() 的取消发生在气泡外
			require.ErrorIs(t, err, llm.ErrStreamTruncated)
			assert.Equal(t, 3, m.calls)
			assert.Equal(t, 300*time.Millisecond, time.Since(started))
		})
	})
}

// mockFailingModifier 总是失败的修改器（用于测试）
type mockFailingModifier struct{}

func (m *mockFailingModifier) Modify(_ context.Context, _ []llm.Message) ([]llm.Message, error) {
	return nil, context.Canceled
}
