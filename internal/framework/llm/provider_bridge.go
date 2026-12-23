// Package llm 的 Generator→Provider 桥。
//
// 本包每种协议一个适配器（实现 Generator，协议取值见 ProviderTypes），
// Provider 契约由本桥承载：Complete 直转 Generate；Stream 走可选能力接口——
// 适配器实现了就支持，未实现返回明确错误而非静默降级。
package llm

import (
	"context"
	"fmt"
)

// StreamChatGenerator 是 Generator 的流式可选能力（协议适配器实现）。opts 与单次生成是同一份
// 可选参数（采样温度、输出上限、思考深度，见 generateOptionsOf）。
type StreamChatGenerator interface {
	StreamChat(ctx context.Context, messages []Message, tools []ToolSchema, opts GenerateOptions) (<-chan StreamEvent, error)
}

// NewProvider 把 Generator 适配成 Provider。
func NewProvider(g Generator) Provider {
	return &generatorProvider{g: g}
}

type generatorProvider struct {
	g Generator
}

// generateOptionsOf 取 Request 里按调用给的可选参数。流式与非流式都经它：两条路径曾经各写一份，
// 流式那份漏了采样温度，而带讲述者的智能体调用全走流式，调优表里的温度就没发出去过。
func generateOptionsOf(req Request) GenerateOptions {
	return GenerateOptions{
		Temperature: req.Temperature, MaxTokens: req.MaxTokens, ReasoningEffort: req.ReasoningEffort,
	}
}

func (p *generatorProvider) Complete(ctx context.Context, req Request) (Response, error) {
	var res Result
	var err error
	if og, ok := p.g.(OptionsGenerator); ok {
		res, err = og.GenerateWithOptions(ctx, req.Messages, req.Tools, generateOptionsOf(req))
	} else {
		res, err = p.g.Generate(ctx, req.Messages, req.Tools)
	}
	if err != nil {
		return Response{}, err
	}
	return Response{
		Content:      res.Content,
		ToolCalls:    res.ToolCalls,
		Usage:        res.Usage,
		FinishReason: res.FinishReason,
		Thinking:     res.Thinking,
	}, nil
}

func (p *generatorProvider) Stream(ctx context.Context, req Request) (<-chan StreamEvent, error) {
	sg, ok := p.g.(StreamChatGenerator)
	if !ok {
		return nil, fmt.Errorf("%s/%s: %w", p.g.Provider(), p.g.Model(), ErrStreamingUnsupported)
	}
	return sg.StreamChat(ctx, req.Messages, req.Tools, generateOptionsOf(req))
}

// resultOf 把聚合好的 Response 折回 Generator 的 Result（流式链路实现非流式接口时用）。
func resultOf(resp Response, provider, model string) Result {
	return Result{
		Content:      resp.Content,
		ToolCalls:    resp.ToolCalls,
		Usage:        resp.Usage,
		FinishReason: resp.FinishReason,
		Provider:     provider,
		Model:        model,
		Thinking:     resp.Thinking,
	}
}

func (p *generatorProvider) ModelID() string    { return p.g.Model() }
func (p *generatorProvider) ProviderID() string { return p.g.Provider() }
