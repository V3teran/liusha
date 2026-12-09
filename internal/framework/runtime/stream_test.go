package runtime

import (
	"context"
	"testing"

	"github.com/V3teran/liusha/internal/framework/llm"
)

// streamingProvider 是流式路径的 LLM 替身：把一段文本按块走 Stream 事件通道。
type streamingProvider struct {
	mockLLMProvider
	chunks []string
}

func (p *streamingProvider) Stream(_ context.Context, _ llm.Request) (<-chan llm.StreamEvent, error) {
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
	result, err := rt.Run(context.Background(), &ReActConfig{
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
	_, err := rt.Run(context.Background(), &ReActConfig{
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
}
