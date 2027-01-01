package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/V3teran/liusha/internal/attachment"
	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/conversation"
)

type fakeAssistantModels struct {
	options conversation.AssistantModelOptions
	change  conversation.AssistantChoiceChange // 服务层比出来的写入前后
	gotID   string
	got     conversation.AssistantChoice
	err     error
}

func (f *fakeAssistantModels) AssistantModelOptions(context.Context) (conversation.AssistantModelOptions, error) {
	return f.options, nil
}

func (f *fakeAssistantModels) SetAssistantModel(_ context.Context, id string, choice conversation.AssistantChoice) (conversation.AssistantChoice, conversation.AssistantChoiceChange, error) {
	f.gotID, f.got = id, choice
	return choice, f.change, f.err
}

// 两条路由与 /conversations/:id 那一族并存：可选的模型挂在集合这一级，静态段不被当成会话编号。
// 改选择：请求体的两个键原样交给服务层，响应是记下的选择；选不了 400、会话不在 404。改了什么落
// 操作审计（前后的值）；内容没变不落。
func TestAssistantModelRoutes(t *testing.T) {
	api := &fakeAssistantModels{options: conversation.AssistantModelOptions{
		Models:   []conversation.AssistantModel{{Code: "a", Name: "模型甲", Model: "m-a", ReasoningEffort: "high"}},
		Defaults: []conversation.AssistantModel{{Code: "a", Name: "模型甲", Model: "m-a", ReasoningEffort: "high"}},
	}}
	aud := &fakeAudit{}
	srv := newTestServer(t, Deps{Conversations: &fakeConversations{}, AssistantModels: api, OpAudit: aud})
	defer srv.Close()

	code, body := doJSON(t, "GET", srv.URL+"/api/conversations/assistant-models", nil)
	if code != http.StatusOK {
		t.Fatalf("列可选的模型应 200，得 %d：%v", code, body)
	}
	models, _ := body["models"].([]any)
	defaults, _ := body["defaults"].([]any)
	if len(models) != 1 || len(defaults) != 1 {
		t.Fatalf("应列出能选的与缺省的各一个，得 %v", body)
	}
	if first, _ := models[0].(map[string]any); first["code"] != "a" || first["name"] != "模型甲" || first["reasoning_effort"] != "high" {
		t.Fatalf("可选的模型应带编号、显示名、模型名与那一行的缺省思考深度，得 %v", first)
	}

	const id = "9f3d1c4a-5b2e-4a71-9c30-1d2e3f4a5b6c" // :id 段要是 UUID
	code, body = doJSON(t, "PUT", srv.URL+"/api/conversations/"+id+"/assistant-model",
		map[string]string{"assistant_model": "a", "assistant_reasoning_effort": "max"})
	if code != http.StatusOK || api.gotID != id || api.got != (conversation.AssistantChoice{ProviderCode: "a", ReasoningEffort: "max"}) {
		t.Fatalf("改选择应原样交给服务层，得 %d %+v / %+v", code, api.gotID, api.got)
	}
	if body["assistant_model"] != "a" || body["assistant_reasoning_effort"] != "max" {
		t.Fatalf("响应应是记下的选择，得 %v", body)
	}

	// 改了：审计记下前后的值（模型写显示名）
	api.change = conversation.AssistantChoiceChange{
		Before: conversation.AssistantChoiceView{ProviderDisplayName: "", ReasoningEffort: ""},
		After:  conversation.AssistantChoiceView{ProviderDisplayName: "模型甲", ReasoningEffort: "max"},
	}
	code, _ = doJSON(t, "PUT", srv.URL+"/api/conversations/"+id+"/assistant-model",
		map[string]string{"assistant_model": "a", "assistant_reasoning_effort": "max"})
	if code != http.StatusOK || len(aud.events) != 1 {
		t.Fatalf("改了选择应 200 并落一条操作审计，得 %d / %d 条", code, len(aud.events))
	}
	event := aud.events[0]
	if event.Action != audit.ActionConversationAssistantModelSet || event.TargetKind != "conversation" || event.TargetID != id {
		t.Fatalf("审计应记成会话上的「给助手选模型」，得 %+v", event)
	}
	var meta struct {
		Changes map[string]audit.Change `json:"changes"`
	}
	if err := json.Unmarshal(event.Metadata, &meta); err != nil {
		t.Fatalf("审计详情不是合法的 JSON：%v", err)
	}
	if len(meta.Changes) != 2 || meta.Changes["assistant_model"].To != "模型甲" || meta.Changes["assistant_reasoning_effort"].To != "max" {
		t.Fatalf("审计应记下模型与思考深度各自改成了什么，得 %s", event.Metadata)
	}
	// 没变：不落
	api.change = conversation.AssistantChoiceChange{
		Before: conversation.AssistantChoiceView{ProviderDisplayName: "模型甲", ReasoningEffort: "max"},
		After:  conversation.AssistantChoiceView{ProviderDisplayName: "模型甲", ReasoningEffort: "max"},
	}
	if code, _ = doJSON(t, "PUT", srv.URL+"/api/conversations/"+id+"/assistant-model",
		map[string]string{"assistant_model": "a", "assistant_reasoning_effort": "max"}); code != http.StatusOK || len(aud.events) != 1 {
		t.Fatalf("内容没变不应落审计，得 %d / %d 条", code, len(aud.events))
	}

	api.err = fmt.Errorf("%w: 模型不存在或已停用", conversation.ErrInvalidChoice)
	if code, body = doJSON(t, "PUT", srv.URL+"/api/conversations/"+id+"/assistant-model", map[string]string{"assistant_model": "gone"}); code != http.StatusBadRequest || !strings.Contains(body["error"].(string), "模型不存在") {
		t.Fatalf("选不了的模型应 400 并说明原因，得 %d %v", code, body)
	}
	api.err = fmt.Errorf("会话 %s: %w", id, pgx.ErrNoRows)
	if code, _ = doJSON(t, "PUT", srv.URL+"/api/conversations/"+id+"/assistant-model", map[string]string{}); code != http.StatusNotFound {
		t.Fatalf("会话不在应 404，得 %d", code)
	}
}

// 没接入能选的模型时（纯存储用法）这两条路由不注册：列模型的那个地址落到「按编号取会话」那条上
// （assistant-models 不是 UUID，被拦下），改选择的地址没有这条路由。
func TestAssistantModelRoutes_NotRegisteredWithoutAPI(t *testing.T) {
	srv := newTestServer(t, Deps{Conversations: &fakeConversations{}})
	defer srv.Close()
	code, body := doJSON(t, "GET", srv.URL+"/api/conversations/assistant-models", nil)
	if _, listed := body["models"]; code == http.StatusOK && listed {
		t.Fatalf("没接入时不应列出可选的模型，得 %d %v", code, body)
	}
	if code, _ = doJSON(t, "PUT", srv.URL+"/api/conversations/9f3d1c4a-5b2e-4a71-9c30-1d2e3f4a5b6c/assistant-model", nil); code != http.StatusNotFound {
		t.Fatalf("改选择的路由不该注册，得 %d", code)
	}
}

// 发起会话时给助手选的模型随请求体交给服务层（新会话随首条消息建立，选择只能跟着它来）。
func TestStartConversationHandler_AssistantChoice(t *testing.T) {
	var got conversation.AssistantChoice
	starter := starterFunc(func(_ context.Context, _ string, _ []attachment.Ref, _ *string, _ bool, _ []string, assistant conversation.AssistantChoice) (string, string, error) {
		got = assistant
		return "conv-abc", "", nil
	})
	r := newTestServer(t, Deps{ConversationStarter: starter})
	defer r.Close()
	code, _ := doJSON(t, "POST", r.URL+"/api/conversations", map[string]any{
		"brief": "问一句", "ask_only": true, "assistant_model": "a", "assistant_reasoning_effort": "low",
	})
	if code != http.StatusOK || got != (conversation.AssistantChoice{ProviderCode: "a", ReasoningEffort: "low"}) {
		t.Fatalf("请求体里给助手选的模型应交到服务层，得 %d %+v", code, got)
	}
}

type starterFunc func(context.Context, string, []attachment.Ref, *string, bool, []string, conversation.AssistantChoice) (string, string, error)

func (f starterFunc) StartConversation(ctx context.Context, brief string, attachments []attachment.Ref, scenario *string, askOnly bool, refs []string, assistant conversation.AssistantChoice) (string, string, error) {
	return f(ctx, brief, attachments, scenario, askOnly, refs, assistant)
}
