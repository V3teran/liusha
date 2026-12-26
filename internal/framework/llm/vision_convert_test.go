package llm

import (
	"encoding/json"
	"testing"

	"github.com/sashabaranov/go-openai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 同一段含图的 ContentPart[] 在三个协议里的落法，以及坏 part 的拒绝。支持 vision 的线上
// 链路在 llmtest 的用例里已覆盖；这里直接打转换函数，锁住坏分支与各协议的形状。

var visionParts = []ContentPart{
	{Type: "text", Text: "截图如下"},
	{Type: "image_url", ImageURL: &ImageContent{MediaType: "image/png", Base64Data: "iVBOR"}},
}

func TestContentPartsToOpenAIParts(t *testing.T) {
	parts, err := contentPartsToOpenAIParts(visionParts)
	require.NoError(t, err)
	require.Len(t, parts, 2)
	assert.Equal(t, openai.ChatMessagePartTypeText, parts[0].Type)
	assert.Equal(t, "截图如下", parts[0].Text)
	assert.Equal(t, openai.ChatMessagePartTypeImageURL, parts[1].Type)
	assert.Equal(t, "data:image/png;base64,iVBOR", parts[1].ImageURL.URL, "base64 转 data URL")
}

func TestContentPartsToAnthropicUserBlocks(t *testing.T) {
	blocks, err := contentPartsToAnthropicUserBlocks(visionParts)
	require.NoError(t, err)
	require.Len(t, blocks, 2)
	raw, err := json.Marshal(blocks)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"type":"text"`)
	assert.Contains(t, string(raw), `"type":"image"`)
	assert.Contains(t, string(raw), `"data":"iVBOR"`, "base64 原样进 source")
}

func TestContentPartsToAnthropicToolBlocks(t *testing.T) {
	blocks, err := contentPartsToAnthropicToolBlocks(visionParts)
	require.NoError(t, err)
	require.Len(t, blocks, 2)
	assert.NotNil(t, blocks[0].OfText, "文本进 tool_result 的 text 块")
	assert.NotNil(t, blocks[1].OfImage, "图片进 tool_result 的 image 块")
}

// 坏 part：未知类型、缺 Base64Data 的图片——两个转换器一致拒绝。
func TestContentPartsRejectBadParts(t *testing.T) {
	bad := []ContentPart{{Type: "audio"}}
	_, err := contentPartsToOpenAIParts(bad)
	require.ErrorContains(t, err, "unsupported content part type")
	_, err = contentPartsToAnthropicUserBlocks(bad)
	require.ErrorContains(t, err, "unsupported content part type")
	_, err = contentPartsToAnthropicToolBlocks(bad)
	require.ErrorContains(t, err, "unsupported content part type")

	missing := []ContentPart{{Type: "image_url", ImageURL: &ImageContent{MediaType: "image/png"}}}
	_, err = contentPartsToOpenAIParts(missing)
	require.ErrorContains(t, err, "Base64Data 必填")
	_, err = contentPartsToAnthropicUserBlocks(missing)
	require.ErrorContains(t, err, "Base64Data 必填")
	_, err = contentPartsToAnthropicToolBlocks(missing)
	require.ErrorContains(t, err, "Base64Data 必填")
}

// 输出上限字段的归一：Anthropic 只有 max_tokens；OpenAI Responses 只认 max_output_tokens；
// Chat Completions 保留实测记录的两个字段之一，换协议或留着他协议的值时回 max_tokens。
func TestOutputLimitParamOf(t *testing.T) {
	assert.Equal(t, OutputLimitMaxTokens, OutputLimitParamOf(ProviderTypeAnthropicMessages, OutputLimitMaxOutputTokens))
	assert.Equal(t, OutputLimitMaxOutputTokens, OutputLimitParamOf(ProviderTypeOpenAIResponses, OutputLimitMaxTokens))
	assert.Equal(t, OutputLimitMaxTokens, OutputLimitParamOf(ProviderTypeOpenAIChatCompletions, OutputLimitMaxOutputTokens), "记录的是 Responses 的字段：换协议回 max_tokens")
	assert.Equal(t, OutputLimitMaxCompletionTokens, OutputLimitParamOf(ProviderTypeOpenAIChatCompletions, OutputLimitMaxCompletionTokens), "实测记录 completion 保留")
	assert.Equal(t, OutputLimitMaxTokens, OutputLimitParamOf(ProviderTypeOpenAIChatCompletions, ""), "没记录按多数服务认的")
}

// 角色词表的校验：七个调用者角色与缺省池合法，别的字符串不合法。
func TestCallRoleValid(t *testing.T) {
	for _, role := range CallRoles {
		assert.True(t, role.Valid(), string(role))
	}
	assert.True(t, CallDefault.Valid())
	assert.False(t, CallRole("monitor ").Valid())
	assert.False(t, CallRole("").Valid())
}

// 估算消息 token：文本按字符粗估、图片按张数计，工具调用与结果都计入——估算只用于压缩
// 触发线，宁可多算不少算。
func TestEstimateMessagesTokens(t *testing.T) {
	small := []Message{{Role: RoleUser, Content: "短消息"}}
	large := []Message{{Role: RoleUser, Content: string(make([]byte, 4000))}}
	assert.Less(t, EstimateMessagesTokens(small), EstimateMessagesTokens(large), "更长的文本估更多 token")
	assert.Positive(t, EstimateMessagesTokens(small))
	assert.Equal(t, 0, EstimateMessagesTokens(nil), "空历史估 0")
}

// 用量累加：三个字段各自相加，不改 receiver。
func TestUsageAdd(t *testing.T) {
	a := Usage{InTokens: 10, OutTokens: 5, CachedTokens: 3}
	b := Usage{InTokens: 1, OutTokens: 2, CachedTokens: 4}
	got := a.Add(b)
	assert.Equal(t, Usage{InTokens: 11, OutTokens: 7, CachedTokens: 7}, got)
	assert.Equal(t, Usage{InTokens: 10, OutTokens: 5, CachedTokens: 3}, a, "receiver 不被修改")
}
