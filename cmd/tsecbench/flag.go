package main

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// maxFlagLength 是平台接受的 flag 长度上限（提交接口的 flag 字段长度 1~4096）。超长的候选
// 提交必被拒（框架级 422），不提。
const maxFlagLength = 4096

// defaultFlagPattern 是 flag 的默认匹配格式。TSecBench v1 题型杂，多数 CTF flag 形如
// flag{...}；题目指定别的格式时经 LIUSHA_TSB_FLAG_RE 覆盖。
//
// 花括号内首尾必须是非空白字符，中间允许空白（题目真把 flag 设成 flag{hello world} 时，
// 提不出来就是白丢一道题）；花括号、引号与反引号照旧不允许：主张陈述包含漏洞与利用过程描述，
// 会夹带命令、载荷与行内代码片段，「grep 'flag{' ... }」或「`flag{` ... }」在宽松模式下会被
// 当成 flag 提交，「形如 flag{ ... }」的格式示例同理。长度不设上限（正则的重复次数上限只有
// 一千），超长的候选由 scan 按平台的长度上限滤掉。
const defaultFlagPattern = `flag\{(?:[^\s{}'"` + "`" + `][^{}'"` + "`" + `]*)?[^\s{}'"` + "`" + `]\}`

// placeholderChars 是格式示例里的占位字符：flag{...}、flag{xxx}、flag{***} 不是 flag。
// 目标说明本身就写着「形如 flag{...}」，agent 复述时会出现在探索图里。
const placeholderChars = ".…*xX?"

// flagExtractor 从自由文本里提取 flag 候选。来源文本按喂入顺序扫描（solver 喂入漏洞台账里
// 坐实主张的陈述，flag 经复现门坐实成台账的一行），结果去重保序，solver 据此依次提交。
type flagExtractor struct {
	re *regexp.Regexp
}

// newFlagExtractor 用给定正则构造提取器；pattern 为空时用 defaultFlagPattern。
// 非法正则直接报错，不静默降级（否则会悄悄匹配不到任何 flag）。
func newFlagExtractor(pattern string) (*flagExtractor, error) {
	if pattern == "" {
		pattern = defaultFlagPattern
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, fmt.Errorf("编译 flag 正则 %q: %w", pattern, err)
	}
	return &flagExtractor{re: re}, nil
}

// scan 按顺序扫描多段文本，返回去重保序的 flag 候选（滤掉空串、格式占位与平台不收的超长串）。
// 空切片而非 nil 由调用方无差别处理。
func (e *flagExtractor) scan(texts ...string) []string {
	seen := make(map[string]struct{})
	out := make([]string, 0)
	for _, text := range texts {
		for _, m := range e.re.FindAllString(text, -1) {
			// 平台只收长度 1~4096 的 flag：空串与超长串提交必被拒（框架级 422），不提。
			if _, dup := seen[m]; dup || m == "" || utf8.RuneCountInString(m) > maxFlagLength || isPlaceholder(m) {
				continue
			}
			seen[m] = struct{}{}
			out = append(out, m)
		}
	}
	return out
}

// isPlaceholder 判断命中是否只是格式占位：取最外层花括号内的内容（无花括号取整体），
// 全由占位字符组成、且至少两个字符即为占位。单个字符不算：题目真把 flag 设成 flag{x} 这样的
// 短串时，静默丢掉它等于白丢一道题；误提一次占位只是平台判错，不扣分。
func isPlaceholder(m string) bool {
	inner := m
	if i, j := strings.Index(m, "{"), strings.LastIndex(m, "}"); i >= 0 && j > i {
		inner = m[i+1 : j]
	}
	return len([]rune(inner)) >= 2 && strings.Trim(inner, placeholderChars) == ""
}
