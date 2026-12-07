package toolinvocation

import "testing"

// 命中处的前后文按字取：落在字符边界上，之前或之后还有没有内容如实报出。
func TestRunesContext_StopsOnRuneBoundary(t *testing.T) {
	s := "一二三四五" // 每个字 3 字节；「四」从第 9 个字节起
	before := []struct {
		name           string
		end, n         int
		want           string
		wantMoreBefore bool
	}{
		{"全文的末尾往前两个字：之前还有", len(s), 2, "四五", true},
		{"要的比有的多：有几个字给几个", len(s), 10, "一二三四五", false},
		{"从中间往前两个字", len("一二三"), 2, "二三", true},
		{"从开头往前取应为空", 0, 2, "", false},
	}
	for _, tc := range before {
		got, more := runesBefore(s, tc.end, tc.n)
		if got != tc.want || more != tc.wantMoreBefore {
			t.Errorf("往前取 · %s：得 %q more=%v，期望 %q more=%v", tc.name, got, more, tc.want, tc.wantMoreBefore)
		}
	}

	after := []struct {
		name          string
		start, n      int
		want          string
		wantMoreAfter bool
	}{
		{"从开头往后两个字", 0, 2, "一二", true},
		{"从中间往后两个字", len("一二三"), 2, "四五", false},
		{"从末尾往后取应为空", len(s), 2, "", false},
		{"要的比有的多：有几个字给几个", len("一"), 10, "二三四五", false},
	}
	for _, tc := range after {
		got, more := runesAfter(s, tc.start, tc.n)
		if got != tc.want || more != tc.wantMoreAfter {
			t.Errorf("往后取 · %s：得 %q more=%v，期望 %q more=%v", tc.name, got, more, tc.want, tc.wantMoreAfter)
		}
	}
}
