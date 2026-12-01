package qa

import (
	"context"
	"encoding/json"
	"testing"

	llm "github.com/V3teran/liusha/internal/framework/llm"
)

type fakeDeps struct {
	findings  string
	genReply  string
	appended  string
	published bool
	history   []llm.Message // History 返回的上文（nil=空）
	sawBefore int64         // History 收到的截断序号
}

func (f *fakeDeps) FindingsSummary(_ context.Context, _, _ string) (string, error) {
	return f.findings, nil
}

func (f *fakeDeps) History(_ context.Context, _ string, beforeSeq int64) ([]llm.Message, error) {
	f.sawBefore = beforeSeq
	return f.history, nil
}

func (f *fakeDeps) Generate(_ context.Context, _ []llm.Message, _ []llm.ToolSchema) (llm.Result, error) {
	return llm.Result{Content: f.genReply}, nil
}

// GenerateStream 模拟流式：整段回复切成两块逐段回调（覆盖打字机链路）。
func (f *fakeDeps) GenerateStream(_ context.Context, msgs []llm.Message, _ []llm.ToolSchema, onText, _ func(chunk string)) (llm.Result, error) {
	res, err := f.Generate(context.Background(), msgs, nil)
	if err != nil {
		return res, err
	}
	if onText != nil {
		runes := []rune(res.Content)
		half := len(runes) / 2
		if half > 0 {
			onText(string(runes[:half]))
		}
		onText(string(runes[half:]))
	}
	return res, nil
}

func (f *fakeDeps) PublishDelta(_ context.Context, _, _, _ string) error { return nil }

func (f *fakeDeps) AppendAssistant(_ context.Context, _, content, _ string) ([]byte, error) {
	f.appended = content
	return json.Marshal(map[string]string{"content": content})
}

func (f *fakeDeps) Publish(_ context.Context, _ string, _ []byte) error {
	f.published = true
	return nil
}

func TestAnswer(t *testing.T) {
	d := &fakeDeps{
		findings: "1. [high] SQLi at /login",
		genReply: "那个 SQLi 在登录框，参数 user 未过滤。",
	}
	svc := New(d)
	err := svc.Answer(context.Background(), "conv1", "scan1", 12, "解释下那个 SQLi")
	if err != nil {
		t.Fatal(err)
	}
	if d.sawBefore != 12 {
		t.Errorf("上文应截在当前消息（序号 12）之前，得 %d", d.sawBefore)
	}
	if d.appended != "那个 SQLi 在登录框，参数 user 未过滤。" {
		t.Errorf("应落 assistant 回答，得 %q", d.appended)
	}
	if !d.published {
		t.Error("应 publish SSE")
	}
}
