package planner

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// FuzzFitPrompt：提示词预算的硬保证——装得下时原样返回；装不下时只收不涨；结果必是合法 UTF-8
// （条目随图增长，中文长条目是常态；段里带非法字节时先换成替换字符，前两条都以规整后的文本为准）。
func FuzzFitPrompt(f *testing.F) {
	f.Add("目标行\n- 已完成动作甲\n- 已完成动作乙\n- 事实丙\n- 事实丁\n- 线索戊", 200)
	f.Add(strings.Repeat("- 这一条事实描述比较长，描述了很多细节\n", 500), 4096)
	f.Add("- 短\n", 8)
	f.Add("", 100)
	f.Add("\xe6", 200)
	f.Fuzz(func(t *testing.T, items string, budget int) {
		sections := []promptSection{
			{name: "目标", text: "分析目标主机并收敛"},
			{name: "已完成动作", newestFirst: true, text: items},
			{name: "事实", newestFirst: true, text: items},
		}
		// 「原样」与「只收不涨」以规整后的文本为准：非法字节换成替换字符是这条预算自己做的事。
		valid := make([]promptSection, len(sections))
		for i, s := range sections {
			s.text = strings.ToValidUTF8(s.text, "\uFFFD")
			valid[i] = s
		}
		joined := concat(valid)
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
