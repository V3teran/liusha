package llm

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// TestClassifyDNSTransient 回归：DNS 解析失败是瞬时网络错误，必须可重试。
// e2e 实测：GLM 端点 DNS 抖动 35 次全部被误判为"不可重试错误"——三处分类器
// 词表各自漂移的系统性缺陷，现统一委托 llm.Classify。
// 流未见收尾事件即关闭是传输中断的瞬时故障：Complete 整轮重试安全，调用方阶梯
// （评估者豁免、规划重试）据此视其为可重试。
func TestClassifyStreamTruncatedTransient(t *testing.T) {
	err := fmt.Errorf("LLM 调用失败: %w", ErrStreamTruncated)
	if got := Classify(err); got != ClassNet {
		t.Errorf("ErrStreamTruncated 应归为 ClassNet, got %v", got)
	}
	if !IsTransient(err) {
		t.Error("ErrStreamTruncated 应为瞬时故障")
	}
}

func TestClassifyDNSTransient(t *testing.T) {
	dnsErr := fmt.Errorf(`Post "https://open.bigmodel.cn/api/paas/v4/chat/completions": dial tcp: lookup open.bigmodel.cn: no such host`)
	if Classify(dnsErr) != ClassNet {
		t.Fatalf("DNS 解析失败应判为 ClassNet，got %v", Classify(dnsErr))
	}
	if !IsTransient(dnsErr) {
		t.Fatal("DNS 解析失败应为瞬时错误")
	}

	cases := []struct {
		name string
		err  error
		want ErrorClass
	}{
		{"dial tcp refused", fmt.Errorf(`dial tcp 1.2.3.4:443: connect: connection refused`), ClassNet},
		{"network unreachable", fmt.Errorf(`dial tcp: lookup api.example: no such host`), ClassNet},
		{"ctx deadline", context.DeadlineExceeded, ClassNet},
		{"ctx canceled is its own class", context.Canceled, ClassCanceled},
		{"stream abandoned by caller", fmt.Errorf("stream abandoned: %w", context.Canceled), ClassCanceled},
		{"canceled while queuing for a slot", fmt.Errorf("%w: %w", ErrInflightBusy, context.Canceled), ClassCanceled},
		{"http timeout", fmt.Errorf(`Get "http://x": context deadline exceeded (Client.Timeout exceeded while awaiting headers)`), ClassNet},
		{"rate limit", fmt.Errorf("http 429: Too Many Requests"), Class429},
		{"nil", nil, ClassOther},
		{"auth error permanent", fmt.Errorf("http 401: unauthorized"), ClassOther},
	}
	for _, tc := range cases {
		if got := Classify(tc.err); got != tc.want {
			t.Errorf("%s: Classify=%v want %v", tc.name, got, tc.want)
		}
	}
}

// 配置性错误：鉴权 / 权限 / 模型或端点不存在——重试不会自愈，调用方应止损并上报，
// 而不是在轮询里无限重撞（每次失败调用又会被当作「仍有活动」）。
func TestIsConfigError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"401 鉴权失败", &HTTPError{Code: 401, Inner: errors.New("unauthorized")}, true},
		{"403 无权限", &HTTPError{Code: 403}, true},
		{"404 模型不存在", &HTTPError{Code: 404}, true},
		{"流式包装的 401", fmt.Errorf("stream error: %w", &HTTPError{Code: 401}), true},
		{"provider 未配置（哨兵）", fmt.Errorf("wrap: %w", ErrNotConfigured), true},
		{"400 单次请求非法（如上下文超长）", &HTTPError{Code: 400}, false},
		{"429 限流", &HTTPError{Code: 429}, false},
		{"503 过载", &HTTPError{Code: 503}, false},
		{"网络错误", errors.New("dial tcp: connection refused"), false},
		{"nil", nil, false},
	}
	for _, tc := range cases {
		if got := IsConfigError(tc.err); got != tc.want {
			t.Errorf("%s: IsConfigError=%v want %v", tc.name, got, tc.want)
		}
	}
}
