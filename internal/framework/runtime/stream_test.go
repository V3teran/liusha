package runtime

import (
	"context"
	"testing"

	"github.com/V3teran/liusha/internal/framework/llm"
)

// streamingProvider 是流式路径的 LLM 替身：把一段文本按块走 Stream 事件通道，并记下每次
// 流式调用收到的请求。
type streamingProvider struct {
	mockLLMProvider
	chunks   []string
	requests []llm.Request
}

func (p *streamingProvider) Stream(_ context.Context, req llm.Request) (<-chan llm.StreamEvent, error) {
	p.requests = append(p.requests, req)
	ch := make(chan llm.StreamEvent, len(p.chunks)+1)
	for _, c := range p.chunks {
		ch <- llm.StreamEvent{Kind: llm.StreamText, Content: c}
	}
	ch <- llm.StreamEvent{Kind: llm.StreamDone, Usage: &llm.Usage{InTokens: 1, OutTokens: 2}}
	close(ch)
	return ch, nil
}

// TestRun_ThoughtDeltaStreaming 验证：有讲述者时走流式路径，每个正文增量即时交出；
// 聚合结果与非流式同构（终稿是全文）。
func TestRun_ThoughtDeltaStreaming(t *testing.T) {
	provider := &streamingProvider{
		mockLLMProvider: mockLLMProvider{responses: []llm.Response{{Content: `{"ok":true}`}}},
		chunks:          []string{"探测 ", "目标 ", "完成"},
	}
	narrator := &recordingNarrator{}
	rt := NewReActRuntime()
	result, err := rt.Run(t.Context(), &ReActConfig{
		LLMProvider:   provider,
		MaxIterations: 1,
		Narrator:      narrator,
		Objective:     "hi",
	})
	if err != nil {
		t.Fatalf("Run err: %v", err)
	}
	if len(narrator.text) != 3 || narrator.text[0] != "探测 " || narrator.text[2] != "完成" {
		t.Fatalf("正文增量 = %v, want 3 chunks", narrator.text)
	}
	if result.FinalAnswer != "探测 目标 完成" {
		t.Fatalf("终稿 = %q", result.FinalAnswer)
	}
}

// TestRun_ThoughtDeltaFallback 验证：Provider 无流式能力时降级 Complete，
// 不产生增量回调、结果照常返回。
func TestRun_ThoughtDeltaFallback(t *testing.T) {
	provider := &mockLLMProvider{responses: []llm.Response{
		{Content: "整段回答"},
	}}
	narrator := &recordingNarrator{}
	rt := NewReActRuntime()
	result, err := rt.Run(t.Context(), &ReActConfig{
		LLMProvider:   provider,
		MaxIterations: 1,
		Narrator:      narrator,
		Objective:     "hi",
	})
	if err != nil {
		t.Fatalf("Run err: %v", err)
	}
	if len(narrator.text) != 0 {
		t.Fatalf("降级路径不应有增量, got %v", narrator.text)
	}
	if result.FinalAnswer != "整段回答" {
		t.Fatalf("降级后应返回完整回答，实际 %q", result.FinalAnswer)
	}
}

// TestRun_StreamingCarriesTemperature 验证：采样温度跟着每一次模型调用走——带讲述者时每一步
// 推理都走流式路径，它收到的请求与非流式同样带着温度（配了 0 就不带，用模型的缺省值）。
func TestRun_StreamingCarriesTemperature(t *testing.T) {
	cases := []struct {
		name string
		temp float64
		want float64
		set  bool
	}{
		{name: "配了温度", temp: 0.7, want: 0.7, set: true},
		{name: "没配温度", temp: 0, set: false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			provider := &streamingProvider{
				mockLLMProvider: mockLLMProvider{responses: []llm.Response{{Content: "完成"}}},
				chunks:          []string{"完成"},
			}
			_, err := NewReActRuntime().Run(t.Context(), &ReActConfig{
				LLMProvider:   provider,
				MaxIterations: 1,
				Narrator:      &recordingNarrator{},
				Temperature:   c.temp,
				Objective:     "hi",
			})
			if err != nil {
				t.Fatalf("Run err: %v", err)
			}
			if len(provider.requests) != 1 {
				t.Fatalf("应经流式路径调用一次模型，实际 %d 次", len(provider.requests))
			}
			got := provider.requests[0].Temperature
			if c.set && (got == nil || *got != c.want) {
				t.Fatalf("流式请求应带着温度 %v，实际 %v", c.want, got)
			}
			if !c.set && got != nil {
				t.Fatalf("没配温度时流式请求不应带温度，实际 %v", *got)
			}
		})
	}
}
