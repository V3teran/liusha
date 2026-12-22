// Package toolinvocation 实现 tool_invocation 表（每次调用一行）与 tool_output 表（调用的输出，
// 同样的内容只存一份）的 model + store。
//
// 业务定位：记录每次工具调用——哪个工具、参数、耗时、交给模型的完整输出、错误。从
// llm_invocation.result jsonb 里分离独立成表，让"sqlmap 跑了几次 / 平均耗时 / 成功率"这类
// 聚合查询直接 SQL 可达，不必扫 jsonb。
//
// 写路径：认知循环的工具调用拦截器（coordinator/telemetry.go 的 toolRecordInterceptor）在每次工具调用后 Append。
// 读路径：智能体列出、按编号读某一次调用的完整输出（invocation_read 工具；能读到的限于读的一方
// 自己也能用的工具的调用，见 Scope）；api 按任务合计用量。
package toolinvocation

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"
)

// argsBriefMaxBytes 是参数摘要的字节上限：够认出是哪一次调用（一个地址、一条命令的开头），
// 不至于把清单撑长。
const argsBriefMaxBytes = 200

// ArgsBrief 把调用的参数（JSON 对象）的值按书写顺序拼成一行：认出是哪一次调用靠的是值（一个地址、
// 一条命令的开头），不是键名。不是 JSON 对象时原样截短。offset、page、limit 这类续读与分页的参数
// 不进摘要：同一份内容的前后几次调用在清单里长得一样，才看得出它们是同一份。
func ArgsBrief(raw []byte) string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return brief(string(raw))
	}
	var parts []string
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			break
		}
		key, _ := keyTok.(string)
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			break
		}
		switch key {
		case "offset", "page", "limit":
			continue
		}
		v := strings.TrimSpace(string(val))
		var s string
		if len(v) >= 2 && v[0] == '"' && json.Unmarshal(val, &s) == nil {
			v = s
		}
		if v != "" && v != "null" {
			parts = append(parts, v)
		}
	}
	return brief(strings.Join(parts, " "))
}

// brief 把文本并成一行并截到 argsBriefMaxBytes 字节，截在字符边界上。
func brief(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= argsBriefMaxBytes {
		return s
	}
	end := argsBriefMaxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + "…"
}

// Invocation 是 tool_invocation 表行的 Go 表示。
//
// Output 是这次调用留下的输出，一律完整：多数工具就是交给模型的那一份；工具只把其中一段交给
// 模型时（registry.ToolResult.Full，长网页只交一段）是不分段时的那一份——留下的是整份，不是模型
// 看到的那一片。OutputSize 是它的字节数。
type Invocation struct {
	ID           int64
	AgentRunID   string          // FK→agent_run.id（本轮认知循环的 run 行）；空 = 不属于任何一轮运行（群里被点名后的回应轮）
	TaskID       string          // 所属 task.id
	Role         string          // 调用方 agent（planner/executor/evaluator/monitor）——跨 agent 行为审计
	ActionID     string          // 做这次调用的动作（执行者执行动作时）；其余角色的调用为空
	ToolName     string          // 'sqlmap' / 'curl' / 'http_request' / ...
	Args         json.RawMessage // 工具调用参数 jsonb
	OutputSize   int             // 字节数
	Output       string          // 这次调用的完整输出（见上）
	DurationMs   int             // Execute 耗时
	ErrorMessage string          // Execute 错误时填；成功为空
	CreatedAt    time.Time
}
