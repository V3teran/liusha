package textx

import (
	"regexp"
	"unicode/utf8"
)

// Hit 是一段文本里命中的一处。位置按字符计。
type Hit struct {
	Offset     int    // 命中的第一个字在全文里的位置
	Before     string // 命中处之前的内容，至多 around 个字
	Match      string // 命中的原文
	After      string // 命中处之后的内容，至多 around 个字
	MoreBefore bool   // Before 之前还有内容
	MoreAfter  bool   // After 之后还有内容
}

// Find 在 text 里找 query（按字面、不分大小写），至多 maxHits 处，每处带着它的位置与前后各至多
// around 个字的上下文；more 报告命中处是否多于列出的。query 为空时没有命中。
func Find(text, query string, maxHits, around int) (hits []Hit, more bool) {
	if query == "" || maxHits <= 0 {
		return nil, false
	}
	found := regexp.MustCompile(`(?i)`+regexp.QuoteMeta(query)).FindAllStringIndex(text, maxHits+1)
	if len(found) > maxHits {
		found, more = found[:maxHits], true
	}
	// 字节位置换成字符位置：顺着命中处从前往后数，全文只数一遍
	pos, chars := 0, 0
	for _, loc := range found {
		chars += utf8.RuneCountInString(text[pos:loc[0]])
		h := Hit{Offset: chars, Match: text[loc[0]:loc[1]]}
		h.Before, h.MoreBefore = runesBefore(text, loc[0], around)
		h.After, h.MoreAfter = runesAfter(text, loc[1], around)
		hits = append(hits, h)
		chars += utf8.RuneCountInString(h.Match)
		pos = loc[1]
	}
	return hits, more
}

// runesBefore 取 end 之前至多 n 个字（不截出半个字），并说明之前是否还有内容。
func runesBefore(s string, end, n int) (string, bool) {
	i, count := end, 0
	for i > 0 && count < n {
		i--
		if utf8.RuneStart(s[i]) {
			count++
		}
	}
	return s[i:end], i > 0
}

// runesAfter 取 start 起至多 n 个字，并说明之后是否还有内容。
func runesAfter(s string, start, n int) (string, bool) {
	i, count := start, 0
	for i < len(s) && count < n {
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
		count++
	}
	return s[start:i], i < len(s)
}
