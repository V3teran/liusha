package llmtest

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/V3teran/liusha/internal/framework/llm"
)

// 应答的编码：把脚本给的 llm.Response 按协议写成线上的形态。

// 应答里的编号都是定值：同一份脚本每次得到逐字相同的应答。
const (
	chatID        = "chatcmpl-llmtest"
	messageID     = "msg_llmtest"
	responseID    = "resp_llmtest"
	reasoningID   = "rs_llmtest"
	functionID    = "fc_llmtest"
	encryptedText = "llmtest-encrypted-reasoning"
	signature     = "llmtest-signature"
	// 流式应答把正文切成几片发出：聚合方得把多帧拼回原文。
	streamPieces = 3
)

// outcome 是一次应答怎样结束，与协议无关：三种协议各有一套叫法，由这里换算。
type outcome int

const (
	outcomeStop  outcome = iota // 模型自然停下
	outcomeLimit                // 输出达到上限，被截断
	outcomeTool                 // 以工具调用结束
	outcomeOther                // 协议另有说法（如内容被过滤）
)

// outcomeOf 读脚本给的结束原因。脚本按调用方看到的词写（stop / length / tool_calls，另两个协议的
// 叫法 end_turn / max_tokens / tool_use、completed / max_output_tokens 同样认得）：假模型换成当前
// 协议的叫法发出去，适配器再换回来——一来一回对得上，正是对适配器的检验。
func outcomeOf(reason string) outcome {
	switch {
	case reason == "" || reason == "stop" || reason == "end_turn" || reason == "completed":
		return outcomeStop
	case llm.HitOutputLimit(reason):
		return outcomeLimit
	case reason == "tool_calls" || reason == "tool_use" || reason == "function_call":
		return outcomeTool
	}
	return outcomeOther
}

// writeResult 写一次非流式应答。
func writeResult(w http.ResponseWriter, protocol, model string, resp llm.Response) {
	switch protocol {
	case llm.ProviderTypeAnthropicMessages:
		writeJSON(w, http.StatusOK, anthropicMessage(model, resp))
	case llm.ProviderTypeOpenAIResponses:
		writeJSON(w, http.StatusOK, responsesObject(model, resp))
	default:
		writeJSON(w, http.StatusOK, chatCompletion(model, resp))
	}
}

// writeStream 写一次流式应答。cut 为真时写到一半把连接掐断：不给结束原因，调用方看到的
// 是一条没走完的流（网关超时、上游掉线就是这个样子）。
func writeStream(w http.ResponseWriter, protocol, model string, resp llm.Response, cut bool) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	s := sseWriter{w: w, flusher: flusher}

	switch protocol {
	case llm.ProviderTypeAnthropicMessages:
		writeAnthropicStream(s, model, resp, cut)
	case llm.ProviderTypeOpenAIResponses:
		writeResponsesStream(s, model, resp, cut)
	default:
		writeChatStream(s, model, resp, cut)
	}
	if !cut {
		return
	}
	// 已经发出去的帧留在连接上，连接在这里断掉：不带结束分块就关闭，调用方读到的是传输
	// 中断，而不是一条读完了的流。
	if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
		_ = conn.Close()
	}
}

// sseWriter 往一条事件流里写帧，写一帧冲一次：调用方逐帧收到，流式路径上的每一步才走得真实。
type sseWriter struct {
	w       http.ResponseWriter
	flusher http.Flusher
}

// event 写一帧 JSON 载荷。name 为空是不带 event 行的事件流（Chat Completions），否则带上。
func (s sseWriter) event(name string, payload any) {
	data, _ := json.Marshal(payload)
	s.frame(name, string(data))
}

// frame 写一帧原样的载荷：结束标记（data: [DONE]）不是 JSON。写失败的错误不看：连接断了
// 调用方自然会知道。
func (s sseWriter) frame(name, data string) {
	if name == "" {
		_, _ = fmt.Fprintf(s.w, "data: %s\n\n", data)
	} else {
		_, _ = fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", name, data)
	}
	if s.flusher != nil {
		s.flusher.Flush()
	}
}

// ─── OpenAI Chat Completions ───────────────────────────────────────────────────

// chatFinishReason 是协议的结束原因：自然停下、被截断、工具调用之外的说法原样给。
func chatFinishReason(reason string) any {
	switch outcomeOf(reason) {
	case outcomeStop:
		return "stop"
	case outcomeLimit:
		return "length"
	case outcomeTool:
		return "tool_calls"
	}
	return reason
}

func chatUsage(u llm.Usage) map[string]any {
	return map[string]any{
		"prompt_tokens":         u.InTokens,
		"completion_tokens":     u.OutTokens,
		"total_tokens":          u.InTokens + u.OutTokens,
		"prompt_tokens_details": map[string]any{"cached_tokens": u.CachedTokens},
	}
}

func chatToolCalls(calls []llm.ToolCall) []any {
	out := make([]any, len(calls))
	for i, tc := range calls {
		out[i] = map[string]any{
			"id": tc.ID, "type": "function",
			"function": map[string]any{"name": tc.Name, "arguments": string(tc.Arguments)},
		}
	}
	return out
}

// chatCompletion 是一次非流式应答的响应体。
func chatCompletion(model string, resp llm.Response) map[string]any {
	message := map[string]any{"role": "assistant", "content": resp.Content}
	if resp.Thinking != nil {
		message["reasoning_content"] = resp.Thinking.Text
	}
	if len(resp.ToolCalls) > 0 {
		message["tool_calls"] = chatToolCalls(resp.ToolCalls)
	}
	return map[string]any{
		"id": chatID, "object": "chat.completion", "created": now.Unix(), "model": model,
		"choices": []any{map[string]any{"index": 0, "message": message, "finish_reason": chatFinishReason(resp.FinishReason)}},
		"usage":   chatUsage(resp.Usage),
	}
}

// writeChatStream 写事件流：先是思考与正文的增量，再是工具调用（编号与名字一帧、参数分两帧），
// 最后是带结束原因的一帧、带用量的一帧与结束标记。思考增量按兼容服务通行的字段名
// （reasoning_content）给出；适配器读不读由它决定，读不到的测试自然看得到。
func writeChatStream(s sseWriter, model string, resp llm.Response, cut bool) {
	chunk := func(choices []any, usage map[string]any) {
		body := map[string]any{
			"id": chatID, "object": "chat.completion.chunk", "created": now.Unix(), "model": model, "choices": choices,
		}
		if usage != nil {
			body["usage"] = usage
		}
		s.event("", body)
	}
	delta := func(d map[string]any, finish any) {
		chunk([]any{map[string]any{"index": 0, "delta": d, "finish_reason": finish}}, nil)
	}

	delta(map[string]any{"role": "assistant", "content": ""}, nil)
	if resp.Thinking != nil {
		for _, piece := range pieces(resp.Thinking.Text, streamPieces) {
			delta(map[string]any{"reasoning_content": piece}, nil)
		}
	}
	for _, piece := range pieces(resp.Content, streamPieces) {
		delta(map[string]any{"content": piece}, nil)
	}
	for i, tc := range resp.ToolCalls {
		delta(map[string]any{"tool_calls": []any{map[string]any{
			"index": i, "id": tc.ID, "type": "function",
			"function": map[string]any{"name": tc.Name, "arguments": ""},
		}}}, nil)
		for _, piece := range pieces(string(tc.Arguments), 2) {
			delta(map[string]any{"tool_calls": []any{map[string]any{
				"index": i, "function": map[string]any{"arguments": piece},
			}}}, nil)
		}
	}
	if cut {
		return
	}
	delta(map[string]any{}, chatFinishReason(resp.FinishReason))
	chunk([]any{}, chatUsage(resp.Usage))
	s.frame("", "[DONE]")
}

// ─── Anthropic Messages ────────────────────────────────────────────────────────

// anthropicStopReason 是协议的停止原因；协议没有「其它原因」的写法，按自然停下给。
func anthropicStopReason(reason string) string {
	switch outcomeOf(reason) {
	case outcomeLimit:
		return "max_tokens"
	case outcomeTool:
		return "tool_use"
	}
	return "end_turn"
}

// hasText 报告应答有没有一个正文块：正文非空，或者什么都没有时补一个空块（协议的消息至少
// 要有一个内容块）。
func hasText(resp llm.Response) bool {
	return resp.Content != "" || (resp.Thinking == nil && len(resp.ToolCalls) == 0)
}

// anthropicBlocks 是应答的内容块：思考在最前（协议要求它回传时是首个内容块），然后是正文与
// 各个工具调用。
func anthropicBlocks(resp llm.Response) []map[string]any {
	var out []map[string]any
	if resp.Thinking != nil {
		out = append(out, map[string]any{"type": "thinking", "thinking": resp.Thinking.Text, "signature": signature})
	}
	if hasText(resp) {
		out = append(out, map[string]any{"type": "text", "text": resp.Content})
	}
	for _, tc := range resp.ToolCalls {
		out = append(out, map[string]any{"type": "tool_use", "id": tc.ID, "name": tc.Name, "input": tc.Arguments})
	}
	return out
}

func anthropicUsage(u llm.Usage, outputTokens int) map[string]any {
	return map[string]any{
		"input_tokens": u.InTokens, "output_tokens": outputTokens,
		"cache_creation_input_tokens": 0, "cache_read_input_tokens": u.CachedTokens,
	}
}

// anthropicMessage 是一次非流式应答的响应体。
func anthropicMessage(model string, resp llm.Response) map[string]any {
	return map[string]any{
		"id": messageID, "type": "message", "role": "assistant", "model": model,
		"content": anthropicBlocks(resp), "stop_reason": anthropicStopReason(resp.FinishReason),
		"stop_sequence": nil, "usage": anthropicUsage(resp.Usage, resp.Usage.OutTokens),
	}
}

// writeAnthropicStream 写事件流：消息开始，每个内容块各有一组开始、增量、停止事件，最后是带
// 停止原因与用量的收尾事件与结束标记。
func writeAnthropicStream(s sseWriter, model string, resp llm.Response, cut bool) {
	s.event("message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id": messageID, "type": "message", "role": "assistant", "model": model,
			"content": []any{}, "stop_reason": nil, "stop_sequence": nil,
			"usage": anthropicUsage(resp.Usage, 0),
		},
	})
	index := 0
	start := func(block map[string]any) {
		s.event("content_block_start", map[string]any{"type": "content_block_start", "index": index, "content_block": block})
	}
	delta := func(d map[string]any) {
		s.event("content_block_delta", map[string]any{"type": "content_block_delta", "index": index, "delta": d})
	}
	stop := func() {
		s.event("content_block_stop", map[string]any{"type": "content_block_stop", "index": index})
		index++
	}

	if resp.Thinking != nil {
		start(map[string]any{"type": "thinking", "thinking": "", "signature": ""})
		for _, piece := range pieces(resp.Thinking.Text, streamPieces) {
			delta(map[string]any{"type": "thinking_delta", "thinking": piece})
		}
		delta(map[string]any{"type": "signature_delta", "signature": signature})
		stop()
	}
	if hasText(resp) {
		start(map[string]any{"type": "text", "text": ""})
		for _, piece := range pieces(resp.Content, streamPieces) {
			delta(map[string]any{"type": "text_delta", "text": piece})
		}
		stop()
	}
	for _, tc := range resp.ToolCalls {
		start(map[string]any{"type": "tool_use", "id": tc.ID, "name": tc.Name, "input": map[string]any{}})
		for _, piece := range pieces(string(tc.Arguments), 2) {
			delta(map[string]any{"type": "input_json_delta", "partial_json": piece})
		}
		stop()
	}
	if cut {
		return
	}
	s.event("message_delta", map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": anthropicStopReason(resp.FinishReason), "stop_sequence": nil},
		"usage": map[string]any{"output_tokens": resp.Usage.OutTokens},
	})
	s.event("message_stop", map[string]any{"type": "message_stop"})
}

// ─── OpenAI Responses ──────────────────────────────────────────────────────────

func reasoningItem() map[string]any {
	return map[string]any{"type": "reasoning", "id": reasoningID, "summary": []any{}, "encrypted_content": encryptedText, "status": "completed"}
}

func functionCallItem(i int, tc llm.ToolCall) map[string]any {
	return map[string]any{
		"type": "function_call", "id": fmt.Sprintf("%s_%d", functionID, i), "call_id": tc.ID,
		"name": tc.Name, "arguments": string(tc.Arguments), "status": "completed",
	}
}

func outputTextItem(text string) map[string]any {
	return map[string]any{
		"type": "message", "id": messageID, "status": "completed", "role": "assistant",
		"content": []any{map[string]any{"type": "output_text", "text": text, "annotations": []any{}}},
	}
}

// responsesObject 是一次响应的对象：状态与未完成的原因给出结束原因，output 的每一项是推理项、
// 消息项或函数调用项。
func responsesObject(model string, resp llm.Response) map[string]any {
	status, reason := "completed", ""
	switch outcomeOf(resp.FinishReason) {
	case outcomeLimit:
		status, reason = "incomplete", "max_output_tokens"
	case outcomeOther:
		status, reason = "incomplete", resp.FinishReason
	}
	var output []any
	if resp.Thinking != nil {
		output = append(output, reasoningItem())
	}
	if hasText(resp) {
		output = append(output, outputTextItem(resp.Content))
	}
	for i, tc := range resp.ToolCalls {
		output = append(output, functionCallItem(i, tc))
	}
	obj := map[string]any{
		"id": responseID, "object": "response", "created_at": now.Unix(), "status": status, "model": model,
		"output": output,
		"usage": map[string]any{
			"input_tokens": resp.Usage.InTokens, "output_tokens": resp.Usage.OutTokens,
			"input_tokens_details": map[string]any{"cached_tokens": resp.Usage.CachedTokens},
		},
	}
	if reason != "" {
		obj["incomplete_details"] = map[string]any{"reason": reason}
	}
	return obj
}

// writeResponsesStream 写事件流：推理与正文各以增量事件给出，工具调用与推理项各以一个「项已
// 完成」事件给出，收尾事件带着完整的响应对象（用量与结束原因从那里取）。
func writeResponsesStream(s sseWriter, model string, resp llm.Response, cut bool) {
	created := responsesObject(model, resp)
	created["status"], created["output"] = "in_progress", []any{}
	delete(created, "incomplete_details")
	s.event("response.created", map[string]any{"type": "response.created", "response": created})

	position := 0
	if resp.Thinking != nil {
		for _, piece := range pieces(resp.Thinking.Text, streamPieces) {
			s.event("response.reasoning_text.delta", map[string]any{"type": "response.reasoning_text.delta", "item_id": reasoningID, "delta": piece})
		}
		s.event("response.output_item.done", map[string]any{"type": "response.output_item.done", "output_index": position, "item": reasoningItem()})
		position++
	}
	for _, piece := range pieces(resp.Content, streamPieces) {
		s.event("response.output_text.delta", map[string]any{"type": "response.output_text.delta", "item_id": messageID, "delta": piece})
	}
	if hasText(resp) {
		position++
	}
	for i, tc := range resp.ToolCalls {
		s.event("response.output_item.done", map[string]any{"type": "response.output_item.done", "output_index": position, "item": functionCallItem(i, tc)})
		position++
	}
	if cut {
		return
	}
	full := responsesObject(model, resp)
	name := "response.completed"
	if full["status"] == "incomplete" {
		name = "response.incomplete"
	}
	s.event(name, map[string]any{"type": name, "response": full})
}
