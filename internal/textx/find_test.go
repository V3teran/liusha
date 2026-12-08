package textx

import (
	"strings"
	"testing"
)

// 按字面、不分大小写找：位置按字符计，命中的是原文（大小写照原样），前后文各留若干字。
func TestFind(t *testing.T) {
	text := "开头 Affected: 2.5.0 – 2.5.30，中间内容，结尾 AFFECTED."
	hits, more := Find(text, "affected", 10, 3)
	if more || len(hits) != 2 {
		t.Fatalf("应找到 2 处，得 %d（more=%v）", len(hits), more)
	}
	runes := []rune(text)
	for i, want := range []struct {
		match         string
		before, after string
		moreBefore    bool
		moreAfter     bool
	}{
		{"Affected", "开头 ", ": 2", false, true},
		{"AFFECTED", "结尾 ", ".", true, false},
	} {
		h := hits[i]
		if h.Match != want.match || h.Before != want.before || h.After != want.after ||
			h.MoreBefore != want.moreBefore || h.MoreAfter != want.moreAfter {
			t.Errorf("第 %d 处不符： %+v", i, h)
		}
		if got := string(runes[h.Offset : h.Offset+len([]rune(h.Match))]); got != h.Match {
			t.Errorf("第 %d 处的位置不对：按位置取得 %q", i, got)
		}
	}
}

// 词里的正则符号按字面找；命中处多于上限时只列前面几处并说明还有；空词、上限为 0 都没有命中。
func TestFind_LiteralLimitAndEmpty(t *testing.T) {
	if hits, _ := Find("版本 2.5.0 与 2x5y0", "2.5.0", 10, 5); len(hits) != 1 || hits[0].Match != "2.5.0" {
		t.Errorf("应按字面找，得 %+v", hits)
	}
	hits, more := Find(strings.Repeat("ab ", 10), "ab", 3, 1)
	if len(hits) != 3 || !more {
		t.Errorf("上限 3：应列 3 处并说明还有，得 %d 处 more=%v", len(hits), more)
	}
	for _, tc := range []struct {
		query   string
		maxHits int
	}{{"", 10}, {"ab", 0}} {
		if hits, more := Find("ab ab", tc.query, tc.maxHits, 1); hits != nil || more {
			t.Errorf("query=%q maxHits=%d 应没有命中，得 %+v more=%v", tc.query, tc.maxHits, hits, more)
		}
	}
}

// 前后文按字取：落在字符边界上，之前或之后还有没有内容如实报出。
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
