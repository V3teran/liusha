package dispatch

// 会话给助手选的模型：对话的输入框里可以给助手另选一个模型与思考深度，选择记在会话上
// （conversation.AssistantChoice）。模型页的模型池仍是所有会话的缺省；这里只管三件事——列出能选的
// 与缺省是谁、核对一个选择并记下、回答时照选择调用。只管助手的回答：判断消息是指令还是提问、起标题、
// 四个工作成员都照旧走各自的模型池。

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/V3teran/liusha/internal/conversation"
	fwllm "github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/llmconfig"
)

func assistantModelOf(p llmconfig.Provider) conversation.AssistantModel {
	return conversation.AssistantModel{Code: p.Code, Name: p.DisplayName, Model: p.DefaultModel, ReasoningEffort: p.ReasoningEffort}
}

// AssistantModelOptions 列出会话里可以给助手选的模型，与没人另选时谁来答。
func (s *Service) AssistantModelOptions(ctx context.Context) (conversation.AssistantModelOptions, error) {
	out := conversation.AssistantModelOptions{Models: []conversation.AssistantModel{}, Defaults: []conversation.AssistantModel{}}
	if s.Models == nil {
		return out, nil
	}
	rows, err := s.Models.ListProviders(ctx, true)
	if err != nil {
		return conversation.AssistantModelOptions{}, fmt.Errorf("读模型配置: %w", err)
	}
	usable := make(map[string]conversation.AssistantModel, len(rows))
	for _, p := range rows {
		if !p.HasKey() {
			continue
		}
		m := assistantModelOf(p)
		usable[p.Code] = m
		out.Models = append(out.Models, m)
	}
	lead, err := s.Router.Router.LeadTier(ctx, fwllm.CallAssistant)
	if err != nil {
		return conversation.AssistantModelOptions{}, fmt.Errorf("读助手的模型池: %w", err)
	}
	for _, m := range lead {
		if p, ok := usable[m.Code]; ok {
			out.Defaults = append(out.Defaults, p)
		}
	}
	return out, nil
}

// SetAssistantModel 记下这份会话给助手选的模型与思考深度：交回记下的选择，与写入前后会话上的选择
// （给人看的写法，接口层据此比出改了什么再落审计）。先落定与核对（见 resolveAssistantChoice）：记下一个
// 用不了的选择，下一次提问只会换来一句失败。
func (s *Service) SetAssistantModel(ctx context.Context, conversationID string, choice conversation.AssistantChoice) (conversation.AssistantChoice, conversation.AssistantChoiceChange, error) {
	var none conversation.AssistantChoiceChange
	choice, err := s.resolveAssistantChoice(ctx, choice)
	if err != nil {
		return conversation.AssistantChoice{}, none, err
	}
	before, err := s.Conversations.GetConversation(ctx, conversationID)
	if err != nil {
		return conversation.AssistantChoice{}, none, err
	}
	if _, err := s.Conversations.SetAssistantModel(ctx, conversationID, choice); err != nil {
		return conversation.AssistantChoice{}, none, err
	}
	names, err := s.modelNames(ctx)
	if err != nil {
		return conversation.AssistantChoice{}, none, err
	}
	return choice, conversation.AssistantChoiceChange{
		Before: assistantChoiceView(before.AssistantChoice, names),
		After:  assistantChoiceView(choice, names),
	}, nil
}

// modelNames 是模型配置里各行的显示名，含停用的——改选择之前选的那一行可能已经停用。
func (s *Service) modelNames(ctx context.Context) (map[string]string, error) {
	names := make(map[string]string)
	if s.Models == nil {
		return names, nil
	}
	rows, err := s.Models.ListProviders(ctx, false)
	if err != nil {
		return nil, fmt.Errorf("读模型配置: %w", err)
	}
	for _, p := range rows {
		names[p.Code] = p.DisplayName
	}
	return names, nil
}

// assistantChoiceView 把一份选择写成给人看的：模型写显示名，那一行已经不在了才退回编号。
func assistantChoiceView(choice conversation.AssistantChoice, names map[string]string) conversation.AssistantChoiceView {
	name, ok := names[choice.ProviderCode]
	if !ok {
		name = choice.ProviderCode
	}
	return conversation.AssistantChoiceView{ProviderDisplayName: name, ReasoningEffort: choice.ReasoningEffort}
}

// resolveAssistantChoice 把入口给助手做的选择落定（与 resolveScenarioCode 对场景做的事同一件）：
// 两头的空白去掉，再核对用得了（见 checkAssistantChoice）。
func (s *Service) resolveAssistantChoice(ctx context.Context, choice conversation.AssistantChoice) (conversation.AssistantChoice, error) {
	choice.ProviderCode = strings.TrimSpace(choice.ProviderCode)
	choice.ReasoningEffort = strings.TrimSpace(choice.ReasoningEffort)
	if err := s.checkAssistantChoice(ctx, choice); err != nil {
		return conversation.AssistantChoice{}, err
	}
	return choice, nil
}

// checkAssistantChoice 核对会话给助手做的选择：思考深度得在档位里；点了名的话，模型得是启用的、有密钥的
// 一行。留空都是合法的（回到跟随缺省）。
func (s *Service) checkAssistantChoice(ctx context.Context, choice conversation.AssistantChoice) error {
	if !fwllm.ReasoningEffort(choice.ReasoningEffort).Valid() {
		return fmt.Errorf("%w: 思考深度 %q 不在档位里（低 / 中 / 高 / 最高）", conversation.ErrInvalidChoice, choice.ReasoningEffort)
	}
	if choice.ProviderCode == "" {
		return nil
	}
	if s.Models == nil {
		return fmt.Errorf("%w: 没有接入模型配置，选不了模型", conversation.ErrInvalidChoice)
	}
	rows, err := s.Models.ListProviders(ctx, true)
	if err != nil {
		return fmt.Errorf("读模型配置: %w", err)
	}
	for _, p := range rows {
		if p.Code != choice.ProviderCode {
			continue
		}
		if !p.HasKey() {
			return fmt.Errorf("%w: 模型「%s」还没有密钥，选了也用不了", conversation.ErrInvalidChoice, p.DisplayName)
		}
		return nil
	}
	return fmt.Errorf("%w: 模型不存在或已停用", conversation.ErrInvalidChoice)
}

// errAssistantModelUnavailable 标记会话点了名的模型现在用不了（那一行被停用、清掉密钥）：回答没能生成
// 是这件事，时间线上照它交代（见 answerFailureNotice），不悄悄换成模型池里的别人。
var errAssistantModelUnavailable = errors.New("给助手选的模型用不了")

// answerFailureNotice 是回答没能生成时落在时间线上的那一句。
func answerFailureNotice(err error) string {
	if errors.Is(err, errAssistantModelUnavailable) {
		return "（助手没有回答：给助手选的模型现在用不了——已停用或没有密钥。换一个模型或改回缺省后再问）"
	}
	return "（回答生成失败，请重试）"
}

// GenerateStream 满足 assistant.Deps：按这份会话给助手选的模型流式生成，正文与扩展思考增量分别回调。
func (s *Service) GenerateStream(ctx context.Context, conversationID string, msgs []fwllm.Message, tools []fwllm.ToolSchema, onText, onThinking func(chunk string)) (fwllm.Result, error) {
	conv, err := s.Conversations.GetConversation(ctx, conversationID)
	if err != nil {
		return fwllm.Result{}, fmt.Errorf("读会话给助手选的模型: %w", err)
	}
	return s.Router.assistantStream(ctx, conv.AssistantChoice, msgs, tools, onText, onThinking)
}

// assistantStream 是助手的一次回答：点了名就用那名成员（不看模型池、不换人），思考深度也照另选的；
// 没点名走助手的模型池。正文与扩展思考增量分别回调（可空；成员不支持流式时退化为无增量的一次性返回）。
func (r *RoleRouter) assistantStream(ctx context.Context, choice conversation.AssistantChoice, msgs []fwllm.Message, tools []fwllm.ToolSchema, onText, onThinking func(chunk string)) (fwllm.Result, error) {
	p, err := r.assistantProvider(ctx, choice)
	if err != nil {
		return fwllm.Result{}, err
	}
	ctx = auditContext(ctx, string(fwllm.CallAssistant))
	req := fwllm.Request{Messages: msgs, Tools: tools, ReasoningEffort: fwllm.ReasoningEffort(choice.ReasoningEffort)}
	ch, err := p.Stream(ctx, req)
	if err != nil {
		if errors.Is(err, fwllm.ErrStreamingUnsupported) {
			resp, cerr := p.Complete(ctx, req)
			if cerr != nil {
				return fwllm.Result{}, cerr
			}
			return providerGen{p: p}.resultOf(resp), nil
		}
		return fwllm.Result{}, err
	}
	resp, err := fwllm.CollectStream(ctx, ch, onText, onThinking)
	if err != nil {
		return fwllm.Result{}, err
	}
	return providerGen{p: p}.resultOf(resp), nil
}

// assistantProvider 交出这次回答用的成员：会话点了名就是它，否则由助手的模型池选。
func (r *RoleRouter) assistantProvider(ctx context.Context, choice conversation.AssistantChoice) (fwllm.Provider, error) {
	if choice.ProviderCode == "" {
		return r.Router.For(ctx, fwllm.CallAssistant)
	}
	p, err := r.Router.ForMember(ctx, fwllm.CallAssistant, choice.ProviderCode)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errAssistantModelUnavailable, err)
	}
	return p, nil
}
