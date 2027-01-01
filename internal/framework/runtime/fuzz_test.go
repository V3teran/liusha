package runtime

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// FuzzWindowToolOutput：单条窗口的两个硬保证——结果不超窗口字节、结果必是合法 UTF-8
// （中文三万多字越线的输入是常态，切出半个字就是非法 UTF-8，进不了上下文；输入自带非法字节时
// 先换成替换字符）。
func FuzzWindowToolOutput(f *testing.F) {
	f.Add(strings.Repeat("扫描结果一行\n", 3000), 65536)
	f.Add(strings.Repeat("a", 100), 50)
	f.Add("中文很短", 10)
	f.Add("边界字", 1)
	f.Add("", 64)
	f.Add("\xff", 10)
	f.Add("\xe8", 1)
	f.Fuzz(func(t *testing.T, out string, window int) {
		got := windowToolOutput(out, window)
		if !utf8.ValidString(got) {
			t.Fatalf("结果应是合法 UTF-8: %q", got)
		}
		if window > 0 && len(out) > window && len(got) > window {
			t.Fatalf("窗口 %d 内结果应不超过窗口，得 %d 字节", window, len(got))
		}
	})
}

// FuzzFitStepOutputs：一步合计不超 stepOutputWindows 个窗口、次序保持、每条都是合法 UTF-8。
func FuzzFitStepOutputs(f *testing.F) {
	f.Add(strings.Repeat("结果一\n", 20000), strings.Repeat("结果二\n", 20000), "短", 1024)
	f.Add("a", "b", "c", 4)
	f.Add("", "", "", 64)
	f.Add("0", "0", "\xfd", 4)
	f.Add("", "\x95", "", 64)
	f.Fuzz(func(t *testing.T, a, b, c string, window int) {
		outputs := []string{a, b, c}
		got := fitStepOutputs(outputs, window)
		if len(got) != len(outputs) {
			t.Fatalf("返回应与入参同序同长: %d vs %d", len(got), len(outputs))
		}
		total := 0
		for i, s := range got {
			if !utf8.ValidString(s) {
				t.Fatalf("第 %d 条应是合法 UTF-8: %q", i, s)
			}
			total += len(s)
		}
		if window > 0 && total > stepOutputWindows*window {
			t.Fatalf("合计应不超过 %d 字节，得 %d", stepOutputWindows*window, total)
		}
	})
}
