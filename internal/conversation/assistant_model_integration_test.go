//go:build integration

package conversation_test

import (
	"testing"

	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/llmconfig"
)

// 给助手选的模型跟着会话走：记下之后读得出来，改回「没另选」存 NULL，不动会话的更新时间；思考深度
// 不在档位表里的存不进去；选的那一行被删除时会话整个回到跟随缺省。
func TestSetAssistantModel(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.NewPgPool(t)
	s := conversation.NewStore(pool)
	models := llmconfig.NewStore(pool)
	for _, code := range []string{"choice-a", "choice-b"} {
		if _, err := models.CreateProvider(ctx, llmconfig.ProviderParams{
			Code: code, DisplayName: code, Type: llmconfig.ProviderTypeOpenAIChatCompletions,
			BaseURL: "https://model.invalid", DefaultModel: "m", MaxTokens: 4096, ContextWindow: 64000,
		}); err != nil {
			t.Fatalf("建一行模型配置: %v", err)
		}
	}
	c, err := s.CreateConversation(ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	choice := func() conversation.AssistantChoice {
		t.Helper()
		got, err := s.GetConversation(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.AssistantChoice
	}
	if got := choice(); got != (conversation.AssistantChoice{}) {
		t.Fatalf("新建的会话应是没另选，实际 %+v", got)
	}

	if _, err := s.SetAssistantModel(ctx, c.ID, conversation.AssistantChoice{ProviderCode: "choice-a", ReasoningEffort: "high"}); err != nil {
		t.Fatal(err)
	}
	if got := choice(); got != (conversation.AssistantChoice{ProviderCode: "choice-a", ReasoningEffort: "high"}) {
		t.Fatalf("应记下所选的模型与思考深度，实际 %+v", got)
	}
	if _, err := s.SetAssistantModel(ctx, c.ID, conversation.AssistantChoice{ProviderCode: "choice-b"}); err != nil {
		t.Fatal(err)
	}
	if got := choice(); got != (conversation.AssistantChoice{ProviderCode: "choice-b"}) {
		t.Fatalf("只选模型不选深度：深度应为空（用那一行的缺省），实际 %+v", got)
	}
	if _, err := s.SetAssistantModel(ctx, c.ID, conversation.AssistantChoice{}); err != nil {
		t.Fatal(err)
	}
	if got := choice(); got != (conversation.AssistantChoice{}) {
		t.Fatalf("改回没另选应存 NULL，实际 %+v", got)
	}

	if _, err := s.SetAssistantModel(ctx, c.ID, conversation.AssistantChoice{ReasoningEffort: "none"}); err == nil {
		t.Fatal("不在档位表里的思考深度应被库约束拦下")
	}
	if _, err := pool.Exec(ctx, `INSERT INTO conversation (title, assistant_model) VALUES ('x', 'no-such-model')`); err == nil {
		t.Fatal("选的模型必须是模型配置里存在的一行")
	}

	if _, err := s.SetAssistantModel(ctx, c.ID, conversation.AssistantChoice{ProviderCode: "choice-b", ReasoningEffort: "low"}); err != nil {
		t.Fatal(err)
	}
	if _, err := models.DeleteProvider(ctx, "choice-b"); err != nil {
		t.Fatalf("删掉所选的那一行: %v", err)
	}
	if got := choice(); got != (conversation.AssistantChoice{}) {
		t.Fatalf("所选的模型被删除后会话应整个回到跟随缺省，实际 %+v", got)
	}
}
