package planner

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// FuzzFitPrompt：提示词预算的硬保证——装得下时原样返回；装不下时只收不涨、切口落在字符边界上
// （条目随图增长，中文长条目是常态）。
func FuzzFitPrompt(f *testing.F) {
	f.Add("目标行\n- 已完成动作甲\n- 已完成动作乙\n- 事实丙\n- 事实丁\n- 线索戊", 200)
	f.Add(strings.Repeat("- 这一条事实描述比较长，描述了很多细节\n", 500), 4096)
	f.Add("- 短\n", 8)
	f.Add("", 100)
	f.Fuzz(func(t *testing.T, items string, budget int) {
		sections := []promptSection{
			{name: "目标", text: "分析目标主机并收敛"},
			{name: "已完成动作", newestFirst: true, text: items},
			{name: "事实", newestFirst: true, text: items},
		}
		joined := concat(sections)
		got := fitPrompt(sections, budget)
		if !utf8.ValidString(got) {
			t.Fatalf("结果应是合法 UTF-8")
		}
		if len(joined) <= budget && got != joined {
			t.Fatalf("装得下时应原样返回")
		}
		if len(got) > len(joined) {
			t.Fatalf("装不下时只收不涨: %d -> %d", len(joined), len(got))
		}
	})
}
