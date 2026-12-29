package workgroup

import (
	"slices"
	"strings"
	"unicode/utf8"
)

// MentionAll 是「@所有人」：它通知全体成员，不落到哪一个成员头上。
const MentionAll = "all"

// MentionAllName 是全体成员在正文里的叫法。成员的显示名由使用方给出（可改），全体这一个说法是固定的。
const MentionAllName = "所有人"

// Addressees 算出一条消息点名了哪些会被唤起处理的成员：展开「所有人」，去掉重复与不在 members
// 里的名字，按首次出现的顺序。members 是本群会被唤起处理消息的成员（不含只负责问答的助手）：
// 提到助手不在其列，提到群外的人也不算。
func Addressees(mentions, members []string) []string {
	out := make([]string, 0, len(members))
	add := func(code string) {
		if code != "" && !slices.Contains(out, code) {
			out = append(out, code)
		}
	}
	for _, m := range mentions {
		if m == MentionAll {
			for _, member := range members {
				add(member)
			}
			continue
		}
		if slices.Contains(members, m) {
			add(m)
		}
	}
	return out
}

// Names 是成员在正文里的叫法：成员代码 → 显示名，另含 MentionAll → 全体的叫法。
type Names map[string]string

// sorted 是显示名按长度从长到短的成员：一个名字是另一个的开头时（「执行者」与「执行者二号」）先认长的。
// 长度相同的按成员代码定序：两个成员的显示名一样长（配置重名时甚至完全相同）时，只按长度排是不稳定的，
// 而遍历 map 的次序每次都不同——同一句「@某名字」会随机点到其中一个，同一条消息识别两次还可能不一样。
func (n Names) sorted() []string {
	codes := make([]string, 0, len(n))
	for code := range n {
		codes = append(codes, code)
	}
	slices.SortFunc(codes, func(a, b string) int {
		if c := len(n[b]) - len(n[a]); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	return codes
}

// match 报告 text 从 at 起（那个字节是「@」）点名了谁：成员代码与标记结束的位置；不是点名时 ok 为假。
// 「@」前面紧挨着字母、数字或邮箱里的字符时不算（a@planner 是邮箱，不是点名）。
func (n Names) match(text string, at int) (code string, end int, ok bool) {
	if at > 0 {
		before, _ := utf8.DecodeLastRuneInString(text[:at])
		if before >= 0 && before < utf8.RuneSelf && isAddressRune(before) {
			return "", 0, false
		}
	}
	for _, code := range n.sorted() {
		name := n[code]
		if name != "" && strings.HasPrefix(text[at+1:], name) {
			return code, at + 1 + len(name), true
		}
	}
	return "", 0, false
}

// isAddressRune 报告 r 是不是邮箱、账号、网址里会出现的字符（ASCII）。
func isAddressRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
		r == '.' || r == '_' || r == '-' || r == '%' || r == '+'
}

// mentions 是正文里每一处点名：标记位置、成员代码与标记结束的位置，按出现先后。
func (n Names) mentions(text string) []struct {
	at, end int
	code    string
} {
	var out []struct {
		at, end int
		code    string
	}
	for at := 0; at < len(text); at++ {
		// 「@」是单字节字符，多字节字符的后续字节都不会与它相同，逐字节找不会切坏中文
		if text[at] != '@' {
			continue
		}
		if code, end, ok := n.match(text, at); ok {
			out = append(out, struct {
				at, end int
				code    string
			}{at, end, code})
			at = end - 1
		}
	}
	return out
}

// ExtractMentions 认出正文里写下的点名（「@显示名」「@所有人」），返回成员代码，按出现的先后、
// 不重复。输入框的提及芯片之外，手敲的点名也作数：芯片记漏了，被点到的人照样被唤起。
func ExtractMentions(text string, names Names) []string {
	var out []string
	for _, m := range names.mentions(text) {
		if !slices.Contains(out, m.code) {
			out = append(out, m.code)
		}
	}
	return out
}

// StripMentions 去掉正文里的点名标记，留下消息本身要说的话：点名是写给谁看的，不是要他们做的
// 内容，不进动作指令，也不进任务目标。标记后面紧跟的空白（分隔用的空格、换行）一并去掉，首尾
// 空白修掉；除此之外正文原样保留（贴进来的请求、命令里的空白不动）。正文只剩点名时返回空串，
// 由使用方按「正文为空」处置。
func StripMentions(text string, names Names) string {
	marks := names.mentions(text)
	if len(marks) == 0 {
		return strings.TrimSpace(text)
	}
	var b strings.Builder
	from := 0
	for _, m := range marks {
		b.WriteString(text[from:m.at])
		from = m.end
		for from < len(text) && isSpace(text[from]) {
			from++
		}
	}
	b.WriteString(text[from:])
	return strings.TrimSpace(b.String())
}

func isSpace(b byte) bool { return b == ' ' || b == '\t' || b == '\n' || b == '\r' }
