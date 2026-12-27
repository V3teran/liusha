package llmtest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/V3teran/liusha/internal/framework/llm"
)

// 假模型的进程内形态：应答取自同一份脚本、调用记进同一份记录，只是不经协议与路由。给直接配
// LLMProvider 的调用方用（运行时的测试、不经路由的引擎）。流式照常支持——配上讲述者的调用方
// 因此同样走流式路径。

// errExhausted 是脚本用完之后又来了调用。
var errExhausted = errors.New("llmtest: 脚本已用完，没有下一步应答")

// errNotStreamed 说明脚本这一步是中途断开的流，而调用方没有走流式。
var errNotStreamed = errors.New("llmtest: 脚本这一步是中途断开的流，而这次调用没有走流式（运行时要配了讲述者才走流式）")

// Provider 交出替 role 应答的进程内 Provider。
func (m *Model) Provider(role llm.CallRole) llm.Provider { return provider{m: m, role: role} }

type provider struct {
	m    *Model
	role llm.CallRole
}

func (p provider) ModelID() string    { return modelName }
func (p provider) ProviderID() string { return "llmtest" }

// Complete 按脚本应答一次非流式调用。
func (p provider) Complete(ctx context.Context, req llm.Request) (llm.Response, error) {
	resp, cut, err := p.take(ctx, req, false)
	if cut {
		return llm.Response{}, errNotStreamed
	}
	return resp, err
}

// Stream 按脚本交出一条事件流：思考与正文按片交出、工具调用聚合成整份、收尾帧带用量与结束原因。
func (p provider) Stream(ctx context.Context, req llm.Request) (<-chan llm.StreamEvent, error) {
	resp, cut, err := p.take(ctx, req, true)
	if err != nil {
		return nil, err
	}
	ch := make(chan llm.StreamEvent)
	go func() {
		defer close(ch)
		emit := func(ev llm.StreamEvent) bool {
			select {
			case ch <- ev:
				return true
			case <-ctx.Done():
				return false
			}
		}
		if resp.Thinking != nil {
			for _, piece := range pieces(resp.Thinking.Text, streamPieces) {
				if !emit(llm.StreamEvent{Kind: llm.StreamThinking, Content: piece}) {
					return
				}
			}
		}
		if cut {
			// 写出一部分就把流断掉：没有收尾帧
			first := pieces(resp.Content, streamPieces)
			if len(first) > 0 {
				emit(llm.StreamEvent{Kind: llm.StreamText, Content: first[0]})
			}
			return
		}
		for _, piece := range pieces(resp.Content, streamPieces) {
			if !emit(llm.StreamEvent{Kind: llm.StreamText, Content: piece}) {
				return
			}
		}
		for i := range resp.ToolCalls {
			if !emit(llm.StreamEvent{Kind: llm.StreamToolCall, Tool: &resp.ToolCalls[i]}) {
				return
			}
		}
		var reasoning json.RawMessage
		if resp.Thinking != nil {
			reasoning = resp.Thinking.ReasoningItem
		}
		usage := resp.Usage
		emit(llm.StreamEvent{Kind: llm.StreamDone, Usage: &usage, FinishReason: resp.FinishReason,
			Signature: signature, ReasoningItem: reasoning})
	}()
	return ch, nil
}

// take 记下这次调用并取出脚本里的应答。cut 报告这一步是中途断开的流；故障按调用方看得到的
// 形态交还：限流带着恢复时刻，不应答等到调用方放弃。
func (p provider) take(ctx context.Context, req llm.Request, stream bool) (resp llm.Response, cut bool, err error) {
	call := Call{
		Role: p.role, Model: modelName, Messages: req.Messages, Tools: req.Tools, Stream: stream,
		Temperature: req.Temperature, MaxTokens: req.MaxTokens, ReasoningEffort: req.ReasoningEffort,
	}
	step, ok := p.m.answer(call)
	if !ok {
		return llm.Response{}, false, errExhausted
	}
	resp, err = step(call)
	if err != nil {
		var fault *Fault
		if !errors.As(err, &fault) {
			return llm.Response{}, false, err
		}
		return resp, fault.Cut, fault.asError(ctx)
	}
	normalize(&resp)
	return resp, false, nil
}

// asError 把一次上游故障换成进程内调用看得到的错误。
func (f *Fault) asError(ctx context.Context) error {
	switch {
	case f.Hang:
		// 调用方正常会在自己的超时里放弃；它等得比 hangLimit 还久时按网关超时交还。
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(hangLimit):
			return &llm.HTTPError{Code: http.StatusGatewayTimeout, Inner: f}
		}
	case f.Cut:
		return nil
	}
	he := &llm.HTTPError{Code: f.Status, Inner: f}
	if f.Status == 429 && f.RetryAfter > 0 {
		he.RetryAt = time.Now().Add(f.RetryAfter)
	}
	return he
}
