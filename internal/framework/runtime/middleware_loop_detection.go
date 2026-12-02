package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
)

// LoopDetectionMiddleware 检测真正的原地打转：工具调用循环与思维循环。
//
// 工具循环按「工具名 + 规范化参数」的指纹判定，不按工具名本身判定：在主力工具只有一两个
// 的执行链路里，连续调用同一工具处理不同对象是深挖的正常形态；只有滑动窗口内反复以完全
// 相同的参数调用同一工具（包括 A → B → A → B 的交替空转），才是死循环。
//
// 思维循环按词元集合的 Jaccard 相似度判定：英文按词、中文按相邻两字，避免中文无空格时
// 相似度退化为零。
type LoopDetectionMiddleware struct {
	// MaxRepeatedCalls 是滑动窗口内同一「工具名 + 参数」允许出现的最大次数（达到即终止）。
	MaxRepeatedCalls int

	// MaxConsecutiveSimilarThoughts 是触发思维循环检测的相似思考次数阈值。
	MaxConsecutiveSimilarThoughts int

	// SimilarityThreshold 是判定两个思考相似的阈值（0-1）。
	SimilarityThreshold float64
}

// NewLoopDetectionMiddleware 创建循环检测中间件。
//
// 参数：
//   - maxRepeatedCalls: 滑动窗口内同一「工具+参数」触发循环检测的重复次数（推荐 4-6）
//   - maxSimilarThoughts: 最近相似思考次数阈值（推荐 5-8）
func NewLoopDetectionMiddleware(maxRepeatedCalls, maxSimilarThoughts int) *LoopDetectionMiddleware {
	if maxRepeatedCalls <= 0 {
		maxRepeatedCalls = 4
	}
	if maxSimilarThoughts <= 0 {
		maxSimilarThoughts = 8
	}
	return &LoopDetectionMiddleware{
		MaxRepeatedCalls:              maxRepeatedCalls,
		MaxConsecutiveSimilarThoughts: maxSimilarThoughts,
		SimilarityThreshold:           0.85,
	}
}

// Name 返回中间件标识（日志/调试用）。
func (m *LoopDetectionMiddleware) Name() string {
	return "loop_detection"
}

// BeforeIteration 是 Middleware 接口的空实现（检测都在 AfterIteration）。
func (m *LoopDetectionMiddleware) BeforeIteration(_ context.Context, _ *IterationState) (*StopSignal, error) {
	return nil, nil
}

// AfterIteration 在每轮结束后检测工具调用/思维内容的重复循环，命中则要求终止。
func (m *LoopDetectionMiddleware) AfterIteration(_ context.Context, state *IterationState) (*StopSignal, error) {
	if signal := m.detectToolLoop(state); signal != nil {
		return signal, nil
	}
	if signal := m.detectThoughtLoop(state); signal != nil {
		return signal, nil
	}
	return nil, nil
}

// detectToolLoop 检测滑动窗口内同一「工具名 + 参数」的重复调用。
// 窗口长度取 max(12, 3*MaxRepeatedCalls)，既捕获连续原样重试（A→A→A→A），也捕获
// 交替空转（A→B→A→B→A→B→A）；同一工具传不同参数不计数。
func (m *LoopDetectionMiddleware) detectToolLoop(state *IterationState) *StopSignal {
	calls := state.RecentToolCalls
	if len(calls) < m.MaxRepeatedCalls {
		return nil
	}
	window := max(12, 3*m.MaxRepeatedCalls)
	if len(calls) > window {
		calls = calls[len(calls)-window:]
	}

	counts := make(map[ToolCallSignature]int, len(calls))
	for _, sig := range calls {
		if sig.Name == "" {
			continue
		}
		counts[sig]++
		if counts[sig] >= m.MaxRepeatedCalls {
			return &StopSignal{
				ShouldStop: true,
				Reason:     StopReasonToolLoop,
				Message: fmt.Sprintf(
					"检测到工具调用循环：最近 %d 次调用中以相同参数重复调用 %s 达 %d 次，疑似陷入死循环",
					len(calls),
					sig.Name,
					counts[sig],
				),
			}
		}
	}
	return nil
}

// minThoughtRunes 是参与思维循环比对的最小字符数：过滤「继续测试」「下一步」等简短过渡句，
// 防止精简风格的模型配合不同参数的工具调用时被误判成思维循环。
const minThoughtRunes = 20

// detectThoughtLoop 检测思维内容循环。
func (m *LoopDetectionMiddleware) detectThoughtLoop(state *IterationState) *StopSignal {
	recentThoughts := state.RecentThoughts
	if len(recentThoughts) < m.MaxConsecutiveSimilarThoughts {
		return nil
	}
	lastN := recentThoughts[len(recentThoughts)-m.MaxConsecutiveSimilarThoughts:]
	for _, t := range lastN {
		if len([]rune(strings.TrimSpace(t))) < minThoughtRunes {
			return nil
		}
	}

	similarCount := 0
	for i := 0; i < len(lastN)-1; i++ {
		for j := i + 1; j < len(lastN); j++ {
			if m.textSimilarity(lastN[i], lastN[j]) >= m.SimilarityThreshold {
				similarCount++
			}
		}
	}

	totalPairs := (len(lastN) * (len(lastN) - 1)) / 2
	if totalPairs > 0 && float64(similarCount)/float64(totalPairs) > 0.5 {
		return &StopSignal{
			ShouldStop: true,
			Reason:     StopReasonThoughtLoop,
			Message: fmt.Sprintf(
				"检测到思维循环：最近 %d 次思考内容高度重复，疑似陷入死循环",
				m.MaxConsecutiveSimilarThoughts,
			),
		}
	}
	return nil
}

// textSimilarity 计算两段文本的 Jaccard 相似度（0-1）：英文/数字按词、汉字按相邻两字切分。
func (m *LoopDetectionMiddleware) textSimilarity(a, b string) float64 {
	setA := similarityTokens(a)
	setB := similarityTokens(b)
	if len(setA) == 0 || len(setB) == 0 {
		return 0
	}
	intersection := 0
	for tok := range setA {
		if setB[tok] {
			intersection++
		}
	}
	union := len(setA) + len(setB) - intersection
	if union == 0 {
		return 0
	}
	return float64(intersection) / float64(union)
}

// similarityTokens 提取用于相似度比对的词元集合：连续字母/数字作为词（小写），连续汉字按
// 相邻两字切二元组（单字作为单字词元）。
func similarityTokens(text string) map[string]bool {
	tokens := make(map[string]bool)
	runes := []rune(strings.ToLower(text))
	for i := 0; i < len(runes); {
		switch {
		case unicode.Is(unicode.Han, runes[i]):
			j := i
			for j < len(runes) && unicode.Is(unicode.Han, runes[j]) {
				j++
			}
			if j-i == 1 {
				tokens[string(runes[i:j])] = true
			} else {
				for k := i; k+2 <= j; k++ {
					tokens[string(runes[k:k+2])] = true
				}
			}
			i = j
		case unicode.IsLetter(runes[i]) || unicode.IsDigit(runes[i]):
			j := i
			for j < len(runes) && (unicode.IsLetter(runes[j]) || unicode.IsDigit(runes[j]) || runes[j] == '_') {
				j++
			}
			tokens[string(runes[i:j])] = true
			i = j
		default:
			i++
		}
	}
	return tokens
}

// canonicalArgs 把工具调用参数 JSON 规范化为确定字符串：解析后重新序列化，对象键按字典序
// 排列并去掉空白差异；非合法 JSON 时去首尾空白原样返回。
func canonicalArgs(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return "{}"
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return trimmed
	}
	b, err := json.Marshal(v)
	if err != nil {
		return trimmed
	}
	return string(b)
}
