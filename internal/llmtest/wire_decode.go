package llmtest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/V3teran/liusha/internal/framework/llm"
)

// 请求的解码：把适配器发出的请求体解回 llm.Message 这些内部形态，记在 Call 上。解出来的是
// 「线上的事实」——适配器为协议做的改写（空正文补空格、工具结果里的截图挪到用户消息、
// 不支持视觉时图片换成占位文本）在这里都看得见，测试断言的就是模型真正收到的东西。

// decode 把一次请求解回 Call。路径的第一段是角色名（见 URL），其余是协议的端点路径。
//
// 请求体读到 EOF 为止：读完了服务端才会去留意连接有没有断开，脚本里的 Hang（不应答）靠的
// 正是「调用方放弃、连接关闭」来收尾。
func (m *Model) decode(r *http.Request) (Call, error) {
	// 地址带角色名时路径是 /<角色名>/<端点>（见 url）；不带时整个路径就是端点，角色记为空。
	path := strings.TrimPrefix(r.URL.Path, "/")
	role, endpoint := "", path
	if path != m.endpoint() {
		role, endpoint, _ = strings.Cut(path, "/")
	}
	call := Call{Role: llm.CallRole(role)}
	if endpoint != m.endpoint() {
		return call, fmt.Errorf("llmtest: 不认识的路径 %q（讲 %s 的假模型只接 /角色名/%s）", r.URL.Path, m.protocol, m.endpoint())
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return call, fmt.Errorf("llmtest: 读请求体: %w", err)
	}
	switch m.protocol {
	case llm.ProviderTypeAnthropicMessages:
		// 这个协议的适配器只有流式这一条链路（非流式也走流式再聚合），请求恒为流式。
		call.Stream = true
		err = decodeAnthropic(body, &call)
	case llm.ProviderTypeOpenAIResponses:
		err = decodeResponses(body, &call)
	default:
		err = decodeChat(body, &call)
	}
	return call, err
}

// endpoint 是本协议对话端点的路径（接在角色名之后）。
func (m *Model) endpoint() string {
	switch m.protocol {
	case llm.ProviderTypeAnthropicMessages:
		return "v1/messages"
	case llm.ProviderTypeOpenAIResponses:
		return "responses"
	}
	return "chat/completions"
}

// ─── 共用 ──────────────────────────────────────────────────────────────────────

// part 是一个内容块在线上的形态：三种协议的文本、图片、工具调用与结果、思考块并在一起读，
// 按协议只用到其中几个字段。
type part struct {
	Type string `json:"type"`
	Text string `json:"text"`
	// ImageURL 是图片块的地址：Chat Completions 写成 {"url": "..."}，Responses 直接写字符串。
	ImageURL json.RawMessage `json:"image_url"`
	// Source 是图片块的数据（image 块）。
	Source *struct {
		Type      string `json:"type"`
		MediaType string `json:"media_type"`
		Data      string `json:"data"`
	} `json:"source"`
	// 工具调用（tool_use 块）。
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
	// 工具结果（tool_result 块）：Content 是字符串或内容块数组。
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	// 思考块。
	Thinking  string `json:"thinking"`
	Signature string `json:"signature"`
}

// imageStyle 是各协议放图片的位置。
type imageStyle int

const (
	// imageStyleURI：图片是 image_url / input_image 块，地址是 data:<类型>;base64,<数据>。
	imageStyleURI imageStyle = iota
	// imageStyleSource：图片是 image 块，数据在 source 里。
	imageStyleSource
)

// decodeContent 把一条消息的正文解回来：缺省或字符串是纯文本，数组是内容块（多于一块、或
// 带图片时才用 ContentParts——适配器只在带图时才走内容块）。
func decodeContent(raw json.RawMessage, style imageStyle) (string, []llm.ContentPart, error) {
	if len(raw) == 0 {
		return "", nil, nil
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text, nil, nil
	}
	var parts []part
	if err := json.Unmarshal(raw, &parts); err != nil {
		return "", nil, fmt.Errorf("llmtest: 正文既不是字符串也不是内容块数组: %w", err)
	}
	var out []llm.ContentPart
	for _, p := range parts {
		switch p.Type {
		case "text", "input_text", "output_text":
			out = append(out, llm.ContentPart{Type: "text", Text: p.Text})
		case "image_url", "input_image", "image":
			img, err := decodeImage(p, style)
			if err != nil {
				return "", nil, err
			}
			out = append(out, llm.ContentPart{Type: "image_url", ImageURL: img})
		default:
			return "", nil, fmt.Errorf("llmtest: 不认识的内容块类型 %q", p.Type)
		}
	}
	if len(out) == 1 && out[0].Type == "text" {
		return out[0].Text, nil, nil
	}
	return "", out, nil
}

// decodeImage 把一个图片块解回内联图片。
func decodeImage(p part, style imageStyle) (*llm.ImageContent, error) {
	if style == imageStyleSource {
		if p.Source == nil || p.Source.Type != "base64" {
			return nil, fmt.Errorf("llmtest: 图片块不是内联的 base64 数据")
		}
		return &llm.ImageContent{MediaType: p.Source.MediaType, Base64Data: p.Source.Data}, nil
	}
	var uri string
	if len(p.ImageURL) == 0 {
		return nil, fmt.Errorf("llmtest: 图片块缺地址")
	}
	if json.Unmarshal(p.ImageURL, &uri) != nil {
		var wrapper struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal(p.ImageURL, &wrapper); err != nil {
			return nil, fmt.Errorf("llmtest: 图片块的地址不是字符串也不是带 url 的对象: %w", err)
		}
		uri = wrapper.URL
	}
	rest, ok := strings.CutPrefix(uri, "data:")
	if !ok {
		return nil, fmt.Errorf("llmtest: 图片块不是内联的 data URI")
	}
	mediaType, base64, ok := strings.Cut(rest, ";base64,")
	if !ok {
		return nil, fmt.Errorf("llmtest: 图片块不是 base64 的 data URI")
	}
	return &llm.ImageContent{MediaType: mediaType, Base64Data: base64}, nil
}

// ─── OpenAI Chat Completions ───────────────────────────────────────────────────

type chatToolCall struct {
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type chatTool struct {
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}

// chatCompletionsRequest 是请求体：每个字段都是适配器可能送来的那个。
type chatCompletionsRequest struct {
	Model    string `json:"model"`
	Messages []struct {
		Role       llm.MessageRole `json:"role"`
		Content    json.RawMessage `json:"content"`
		ToolCallID string          `json:"tool_call_id"`
		ToolCalls  []chatToolCall  `json:"tool_calls"`
	} `json:"messages"`
	// 输出上限的字段随兼容结论而定（多数服务认 max_tokens，部分推理模型只认 max_completion_tokens）。
	Tools               []chatTool          `json:"tools"`
	Stream              bool                `json:"stream"`
	Temperature         *float64            `json:"temperature"`
	MaxTokens           int                 `json:"max_tokens"`
	MaxCompletionTokens int                 `json:"max_completion_tokens"`
	ReasoningEffort     llm.ReasoningEffort `json:"reasoning_effort"`
}

func decodeChat(body []byte, call *Call) error {
	var req chatCompletionsRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return fmt.Errorf("llmtest: 请求体不是 Chat Completions 的形状: %w", err)
	}
	call.Model, call.Stream = req.Model, req.Stream
	call.Temperature, call.ReasoningEffort = req.Temperature, req.ReasoningEffort
	call.MaxTokens = max(req.MaxTokens, req.MaxCompletionTokens)
	for _, m := range req.Messages {
		msg := llm.Message{Role: m.Role, ToolCallID: m.ToolCallID}
		content, parts, err := decodeContent(m.Content, imageStyleURI)
		if err != nil {
			return err
		}
		msg.Content, msg.ContentParts = content, parts
		for _, tc := range m.ToolCalls {
			msg.ToolCalls = append(msg.ToolCalls, llm.ToolCall{
				ID: tc.ID, Name: tc.Function.Name, Arguments: json.RawMessage(tc.Function.Arguments),
			})
		}
		call.Messages = append(call.Messages, msg)
	}
	for _, t := range req.Tools {
		call.Tools = append(call.Tools, llm.ToolSchema{
			Name: t.Function.Name, Description: t.Function.Description, Parameters: t.Function.Parameters,
		})
	}
	return nil
}

// ─── Anthropic Messages ────────────────────────────────────────────────────────

type anthropicTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

// anthropicRequest 是请求体。system 不在 messages 里，单独一段文本块；工具结果（tool_result 块）
// 是 user 消息的内容。
type anthropicRequest struct {
	Model    string `json:"model"`
	System   []part `json:"system"`
	Messages []struct {
		Role    llm.MessageRole `json:"role"`
		Content []part          `json:"content"`
	} `json:"messages"`
	Tools        []anthropicTool `json:"tools"`
	MaxTokens    int             `json:"max_tokens"`
	Temperature  *float64        `json:"temperature"`
	OutputConfig struct {
		Effort llm.ReasoningEffort `json:"effort"`
	} `json:"output_config"`
}

func decodeAnthropic(body []byte, call *Call) error {
	var req anthropicRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return fmt.Errorf("llmtest: 请求体不是 Anthropic Messages 的形状: %w", err)
	}
	call.Model, call.MaxTokens, call.Temperature = req.Model, req.MaxTokens, req.Temperature
	call.ReasoningEffort = req.OutputConfig.Effort

	var system []string
	for _, p := range req.System {
		system = append(system, p.Text)
	}
	if len(system) > 0 {
		call.Messages = append(call.Messages, llm.Message{Role: llm.RoleSystem, Content: strings.Join(system, "\n")})
	}
	for _, m := range req.Messages {
		if m.Role != llm.RoleUser {
			call.Messages = append(call.Messages, decodeAnthropicTurn(m.Role, m.Content))
			continue
		}
		// user 消息里工具结果与普通内容块可能混在一起：前者一块一条拆成 tool 消息，后者合成
		// 一条 user 消息，先后不变。
		var kept []part
		flushKept := func() error {
			if len(kept) == 0 {
				return nil
			}
			raw, err := json.Marshal(kept)
			if err != nil {
				return err
			}
			content, parts, err := decodeContent(raw, imageStyleSource)
			if err != nil {
				return err
			}
			call.Messages = append(call.Messages, llm.Message{Role: llm.RoleUser, Content: content, ContentParts: parts})
			kept = nil
			return nil
		}
		for _, p := range m.Content {
			if p.Type != "tool_result" {
				kept = append(kept, p)
				continue
			}
			if err := flushKept(); err != nil {
				return err
			}
			content, parts, err := decodeContent(p.Content, imageStyleSource)
			if err != nil {
				return err
			}
			call.Messages = append(call.Messages, llm.Message{
				Role: llm.RoleTool, ToolCallID: p.ToolUseID, Content: content, ContentParts: parts,
			})
		}
		if err := flushKept(); err != nil {
			return err
		}
	}
	for _, t := range req.Tools {
		call.Tools = append(call.Tools, llm.ToolSchema{
			Name: t.Name, Description: t.Description, Parameters: t.InputSchema,
		})
	}
	return nil
}

// decodeAnthropicTurn 把一条 assistant 消息的内容块解回内部形态：思考块、正文块与工具调用块
// 都挂在同一条消息上。
func decodeAnthropicTurn(role llm.MessageRole, blocks []part) llm.Message {
	msg := llm.Message{Role: role}
	for _, p := range blocks {
		switch p.Type {
		case "thinking":
			msg.Thinking = &llm.ThinkingBlock{Text: p.Thinking, Signature: p.Signature}
		case "text":
			msg.Content += p.Text
		case "tool_use":
			msg.ToolCalls = append(msg.ToolCalls, llm.ToolCall{ID: p.ID, Name: p.Name, Arguments: p.Input})
		}
	}
	return msg
}

// ─── OpenAI Responses ──────────────────────────────────────────────────────────

// responsesItem 是 input 的一项，按 Type 分：消息、函数调用、函数调用结果或推理项。
type responsesItem struct {
	Type      string          `json:"type"`
	Role      llm.MessageRole `json:"role"`
	Content   json.RawMessage `json:"content"`
	CallID    string          `json:"call_id"`
	Name      string          `json:"name"`
	Arguments string          `json:"arguments"`
	Output    json.RawMessage `json:"output"`
}

type responsesRequest struct {
	Model string            `json:"model"`
	Input []json.RawMessage `json:"input"`
	Tools []struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"tools"`
	MaxOutputTokens int      `json:"max_output_tokens"`
	Temperature     *float64 `json:"temperature"`
	Stream          bool     `json:"stream"`
	Reasoning       *struct {
		Effort llm.ReasoningEffort `json:"effort"`
	} `json:"reasoning"`
}

// decodeResponses 把 input 解回内部消息。同一轮的产出在协议里是平铺的几项（推理项、正文消息、
// 若干函数调用），内部是挂在一条 assistant 消息上：遇到别的项才知道这一轮完了。
func decodeResponses(body []byte, call *Call) error {
	var req responsesRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return fmt.Errorf("llmtest: 请求体不是 Responses 的形状: %w", err)
	}
	call.Model, call.Stream = req.Model, req.Stream
	call.Temperature, call.MaxTokens = req.Temperature, req.MaxOutputTokens
	if req.Reasoning != nil {
		call.ReasoningEffort = req.Reasoning.Effort
	}

	var reasoning json.RawMessage // 推理项的原文：挂到它之后的那一轮产出上
	turn := -1                    // 当前这一轮的 assistant 消息在 Messages 里的下；-1 = 这一轮还没开始
	openTurn := func() *llm.Message {
		if turn < 0 {
			call.Messages = append(call.Messages, llm.Message{Role: llm.RoleAssistant})
			turn = len(call.Messages) - 1
			if len(reasoning) > 0 {
				call.Messages[turn].Thinking = &llm.ThinkingBlock{ReasoningItem: reasoning}
				reasoning = nil
			}
		}
		return &call.Messages[turn]
	}
	for _, raw := range req.Input {
		var it responsesItem
		if err := json.Unmarshal(raw, &it); err != nil {
			return fmt.Errorf("llmtest: input 的一项不是合法 JSON: %w", err)
		}
		switch it.Type {
		case "reasoning":
			reasoning = raw
		case "function_call":
			t := openTurn()
			t.ToolCalls = append(t.ToolCalls, llm.ToolCall{ID: it.CallID, Name: it.Name, Arguments: json.RawMessage(it.Arguments)})
		case "message":
			content, parts, err := decodeContent(it.Content, imageStyleURI)
			if err != nil {
				return err
			}
			if it.Role != llm.RoleAssistant {
				turn = -1
				call.Messages = append(call.Messages, llm.Message{Role: it.Role, Content: content, ContentParts: parts})
				continue
			}
			t := openTurn()
			t.Content, t.ContentParts = content, parts
		case "function_call_output":
			content, parts, err := decodeContent(it.Output, imageStyleURI)
			if err != nil {
				return err
			}
			turn = -1
			call.Messages = append(call.Messages, llm.Message{
				Role: llm.RoleTool, ToolCallID: it.CallID, Content: content, ContentParts: parts,
			})
		default:
			return fmt.Errorf("llmtest: 不认识的 input 项类型 %q", it.Type)
		}
	}
	for _, t := range req.Tools {
		call.Tools = append(call.Tools, llm.ToolSchema{
			Name: t.Name, Description: t.Description, Parameters: t.Parameters,
		})
	}
	return nil
}
