package llm

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/sashabaranov/go-openai"
)

// prepareChatCompletionsRequest 准备 OpenAI 兼容流式请求的消息与工具（输出上限、温度与流式
// 用量由调用方经 requestCompat 写入——字段随兼容结论而定）。
func prepareChatCompletionsRequest(msgs []Message, tools []ToolSchema, model string, supportsVision bool) (openai.ChatCompletionRequest, error) {
	openaiMsgs, err := toChatCompletionsMessages(msgs, supportsVision)
	if err != nil {
		return openai.ChatCompletionRequest{}, fmt.Errorf("convert messages: %w", err)
	}
	openaiTools, err := toChatCompletionsTools(tools)
	if err != nil {
		return openai.ChatCompletionRequest{}, fmt.Errorf("convert tools: %w", err)
	}

	creq := openai.ChatCompletionRequest{
		Model:    model,
		Messages: openaiMsgs,
		Stream:   true,
	}
	if len(openaiTools) > 0 {
		creq.Tools = openaiTools
	}
	return creq, nil
}

// processChatCompletionsStream 处理 OpenAI 兼容流式响应。
//
// 只有见到结束原因（finish_reason）才算这一路输出结束：在它之前读到流尾（连接被中途关闭）
// 已收到的只是半段正文，按截断交还（不发收尾事件，CollectStream 给 ErrStreamTruncated），
// 不当成正常结束的终稿。结束原因之后接着读到流尾：请求了流式用量时，用量在最后一帧
// （choices 为空）里给出。
func processChatCompletionsStream(ctx context.Context, stream *openai.ChatCompletionStream, ch chan StreamEvent) {
	defer close(ch)
	defer func() {
		_ = stream.Close()
	}()

	partial := map[int]*ToolCall{}
	// finish 是协议给出的结束原因（stop / length / tool_calls / content_filter）：非空即这一路
	// 输出已经结束，length 即被输出上限截断。
	finish := ""
	usage := &Usage{}

	emit := func(e StreamEvent) bool {
		select {
		case ch <- e:
			return true
		case <-ctx.Done():
			return false
		}
	}

	for {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if finish != "" {
				break // 结束原因已到，只是没等到用量帧：输出是完整的
			}
			emit(StreamEvent{Kind: StreamError, Err: wrapChatCompletionsErr(err, nil)})
			return
		}
		if chunk.Usage != nil {
			u := fromChatCompletionsUsage(*chunk.Usage)
			usage = &u
		}
		if len(chunk.Choices) == 0 || finish != "" {
			continue
		}

		if !handleChatCompletionsChunk(chunk, partial, emit) {
			return
		}

		if reason := chunk.Choices[0].FinishReason; reason != "" {
			finish = string(reason)
			if !emitPendingToolCalls(partial, emit) {
				return
			}
		}
	}

	if finish == "" {
		return // 流在结束原因之前断开：不发收尾事件
	}
	emit(StreamEvent{Kind: StreamDone, Usage: usage, FinishReason: finish})
}

// handleChatCompletionsChunk 处理单个 OpenAI 兼容 chunk
func handleChatCompletionsChunk(chunk openai.ChatCompletionStreamResponse, partial map[int]*ToolCall, emit func(StreamEvent) bool) bool {
	delta := chunk.Choices[0].Delta

	if delta.Content != "" {
		if !emit(StreamEvent{Kind: StreamText, Content: delta.Content}) {
			return false
		}
	}

	for _, tc := range delta.ToolCalls {
		if tc.Index == nil {
			continue
		}
		i := *tc.Index
		if _, ok := partial[i]; !ok {
			partial[i] = &ToolCall{ID: tc.ID, Name: tc.Function.Name, Arguments: []byte("")}
		} else {
			if tc.ID != "" {
				partial[i].ID = tc.ID
			}
			if tc.Function.Name != "" {
				partial[i].Name = tc.Function.Name
			}
		}
		partial[i].Arguments = append(partial[i].Arguments, []byte(tc.Function.Arguments)...)
	}

	return true
}

// emitPendingToolCalls 发出所有待处理的工具调用
func emitPendingToolCalls(partial map[int]*ToolCall, emit func(StreamEvent) bool) bool {
	for i := 0; i < len(partial); i++ {
		tc, ok := partial[i]
		if !ok {
			continue
		}
		if len(tc.Arguments) == 0 {
			tc.Arguments = []byte("{}")
		}
		if !emit(StreamEvent{Kind: StreamToolCall, Tool: tc}) {
			return false
		}
	}
	return true
}
