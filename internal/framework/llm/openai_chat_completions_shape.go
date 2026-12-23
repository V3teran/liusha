package llm

import (
	"fmt"
	"strings"

	openai "github.com/sashabaranov/go-openai"
)

// messageShape 把消息序列压成紧凑形状摘要（如 "sys,user,a(2),t,t"），随请求失败的错误输出——
// 远程排障时不用回放就能看出序列形状。
//
// 适配器只做这一件事，不预校验、也不截断历史：消息序列的形状由运行时保证（压缩后首条非 system
// 是 user、工具组不从中间切开，见 runtime 的压缩器测试）。曾经有一段发送前的预校验，校验不过
// 就只留最近 40 条消息重试——触发时任务目标（第一条 user 消息）会从请求里悄悄消失，而它从没抓到过
// 真实的违规。形状真出了错，让上游的 400 带着这里的形状摘要暴露出来。
func messageShape(msgs []openai.ChatCompletionMessage) string {
	parts := make([]string, 0, len(msgs))
	for _, m := range msgs {
		switch m.Role {
		case openai.ChatMessageRoleSystem:
			parts = append(parts, "sys")
		case openai.ChatMessageRoleUser:
			parts = append(parts, "user")
		case openai.ChatMessageRoleAssistant:
			if len(m.ToolCalls) > 0 {
				parts = append(parts, fmt.Sprintf("a(%d)", len(m.ToolCalls)))
			} else {
				parts = append(parts, "a")
			}
		case openai.ChatMessageRoleTool:
			parts = append(parts, "t")
		default:
			parts = append(parts, m.Role)
		}
	}
	const maxParts = 40
	if len(parts) > maxParts {
		parts = append(parts[:maxParts], "…")
	}
	return strings.Join(parts, ",")
}
