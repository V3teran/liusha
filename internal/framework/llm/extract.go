package llm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// FindOutput 在模型的自由文本回复里找出输出对象，解进 v。
//
// 输出对象是带齐 fields 的 JSON 对象：这些字段是输出契约规定它必须有的，取值合不合格由 accept
// 按契约判定（nil 即不判）。说明文字里夹着的 JSON 片段——引用的响应原文、请求样例——没有这些
// 字段，落选。按首尾花括号截的话，说明里一出现花括号，截出来的就是几段东西的并集，解不开，一份
// 写得好好的终稿白白被退回重述。带齐字段的也可能不止一个，所以恰好一个通过才解进 v：认不出
// 哪个是输出就报错，猜着交出去是把别的对象当成了结论。
func FindOutput[T any](content string, v *T, accept func(*T) error, fields ...string) error {
	if len(fields) == 0 {
		return errors.New("没给出输出对象须带的字段")
	}
	var (
		objects  int   // 回复里 JSON 对象的个数
		carried  int   // 其中带齐字段的
		passed   int   // 其中合格的
		match    T     // 合格的那一个
		rejected error // 最近一个带齐字段却不合格的原因：结论通常写在最后，它的原因最要紧
	)
	for _, object := range jsonObjects(content) {
		objects++
		var shape map[string]json.RawMessage
		if err := unmarshalLoose([]byte(object), &shape); err != nil || !carriesAll(shape, fields) {
			continue
		}
		carried++
		var candidate T
		err := unmarshalLoose([]byte(object), &candidate)
		if err == nil && accept != nil {
			err = accept(&candidate)
		}
		if err != nil {
			rejected = err
			continue
		}
		passed++
		match = candidate
	}
	name := strings.Join(fields, "、")
	switch {
	case passed > 1:
		return fmt.Errorf("带齐 %s 的 JSON 对象有 %d 个，认不出哪个是输出", name, passed)
	case passed == 1:
		*v = match
		return nil
	case carried > 1:
		return fmt.Errorf("带齐 %s 的 JSON 对象有 %d 个，都不合格：%w", name, carried, rejected)
	case carried == 1:
		return fmt.Errorf("带齐 %s 的 JSON 对象不合格：%w", name, rejected)
	case objects > 0:
		return fmt.Errorf("输出里没有带齐 %s 的 JSON 对象", name)
	}
	return errors.New("输出里没有 JSON 对象")
}

// carriesAll 判断一个 JSON 对象是不是带齐了这些字段。值可以是 null：取值是什么意思归 accept 判。
func carriesAll(shape map[string]json.RawMessage, fields []string) bool {
	for _, field := range fields {
		if _, ok := shape[field]; !ok {
			return false
		}
	}
	return true
}

// jsonObjects 按出现先后列出 text 顶层的 JSON 对象原文：从每个 '{' 起往后扫，它与它在字符串
// 之外配对的 '}' 之间的这一段解得开，就是一个对象，它里面的不再另算；解不开——说明里顺手写的
// 花括号、没写完的输出——只当个字符，包在里面的、排在后面的照样找。
func jsonObjects(text string) []string {
	braces, closes := pairBraces(text)
	var objects []string
	next := 0
	for i, b := range braces {
		end := closes[i]
		if !b.open || end < 0 || b.pos < next {
			continue
		}
		if object := text[b.pos : end+1]; validJSON(object) {
			objects = append(objects, object)
			next = end + 1
		}
	}
	return objects
}

// brace 是文本里的一个花括号：在哪儿、开还是闭、属于哪一类（见 pairBraces）。
type brace struct {
	pos   int
	open  bool
	class int
}

// pairBraces 给 text 里的花括号配对，返回按出现先后排好的花括号，以及每个花括号配上的是哪
// 一个（位置；配不上为 -1）。配对规则与「从 '{' 起往后扫、花括号只在字符串之外计数」相同，
// 但整段只扫一遍——逐个 '{' 各扫一遍的话，配不上的每个都要扫到结尾。
//
// 做法是给每个花括号记一个类：它后面没被转义的引号是偶数个还是奇数个；两类各用各的栈配对。
// 对一个合法的 JSON 对象这正好够用：合法 JSON 里没被转义的引号恰好是字符串的定界符，所以它
// 自己的花括号与它里面结构上的花括号之间隔着成对的定界符，是同一类；它字符串里的花括号隔着
// 自家字符串的开引号，是另一类。同一类的括号依次进栈出栈，对象的开括号配上的一定是它自己的
// 闭括号。说明文字里的引号与花括号配成什么样无所谓：只有解得开的 JSON 对象会被取走。
func pairBraces(text string) (braces []brace, closes []int) {
	// 先记「前面」的引号奇偶，扫完用总奇偶换成「后面」的
	parity, backslashes := 0, 0
	for i := 0; i < len(text); i++ {
		switch c := text[i]; c {
		case '\\':
			backslashes++
			continue
		case '{', '}':
			braces = append(braces, brace{pos: i, open: c == '{', class: parity})
		case '"':
			if backslashes%2 == 0 {
				parity ^= 1
			}
		}
		backslashes = 0
	}
	for i := range braces {
		braces[i].class ^= parity
	}

	var opens [2][]int // 各类里还没配上的开括号在 braces 里的下标
	closes = make([]int, len(braces))
	for i := range closes {
		closes[i] = -1
	}
	for i, b := range braces {
		stack := opens[b.class]
		if b.open {
			stack = append(stack, i)
		} else if len(stack) > 0 {
			start := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			closes[start], closes[i] = b.pos, braces[start].pos
		}
		opens[b.class] = stack
	}
	return braces, closes
}

// validJSON 判断一段文字是不是合法 JSON：不合法时看机械修复之后合不合法（修复见 repairJSON）。
func validJSON(text string) bool {
	data := []byte(text)
	return json.Valid(data) || json.Valid(repairJSON(data))
}

// unmarshalLoose 解析一段 JSON 文本：先按 RFC 8259 严格解析，失败时机械修复一次再重试。修复只
// 处理模型高频失手且可确定性纠正的三类问题——字符串内未转义的反斜杠（如 Windows 路径
// ..\..\x）、字符串内裸控制字符、对象/数组末尾的逗号。修复只作用于已确认非法的输入，合法 JSON
// 永远走严格路径原样解析，不存在误伤面。
//
// 模型把「内容」和「编码」混在一起是结构化输出的固有噪声：解析层对编码容错、对语义（未知字段/
// 枚举越界）保持严格，是两层职责的干净分界。
func unmarshalLoose(data []byte, v any) error {
	if err := json.Unmarshal(data, v); err == nil {
		return nil
	}
	return json.Unmarshal(repairJSON(data), v)
}

// SanitizeJSON 把模型产出的 JSON 参数归一为合法字节：已合法原样返回（零拷贝
// 快路径），非法走机械修复。工具调用参数是模型生成的 JSON，转义噪声（裸反
// 斜杠、裸控制符、尾逗号）在运行时漏斗处一次性洗掉，各工具实现无需各自防御。
func SanitizeJSON(data []byte) []byte {
	if json.Valid(data) {
		return data
	}
	return repairJSON(data)
}

// repairJSON 对解析失败的 JSON 做确定性修复。逐字节扫描并跟踪字符串边界：
// 字符串内的非法转义（\x，x ∉ "\/bfnrtu"）补一个反斜杠变成字面量、裸控制
// 字符转成 \uXXXX、结构性尾逗号剔除；字符串外的字节原样保留。
func repairJSON(data []byte) []byte {
	var out bytes.Buffer
	out.Grow(len(data) + 16)
	inString := false
	escaped := false
	for i := 0; i < len(data); i++ {
		c := data[i]
		if !inString {
			if c == ',' {
				// 结构性尾逗号：跳过空白后遇 } 或 ] 则剔除该逗号
				j := i + 1
				for j < len(data) && (data[j] == ' ' || data[j] == '\t' || data[j] == '\n' || data[j] == '\r') {
					j++
				}
				if j < len(data) && (data[j] == '}' || data[j] == ']') {
					continue
				}
			}
			if c == '"' {
				inString = true
			}
			out.WriteByte(c)
			continue
		}
		// 字符串内
		if escaped {
			escaped = false
			out.WriteByte(c)
			continue
		}
		switch c {
		case '\\':
			if i+1 < len(data) && strings.ContainsRune(`"\/bfnrtu`, rune(data[i+1])) {
				escaped = true
				out.WriteByte(c)
				continue
			}
			// 非法转义：反斜杠翻倍，下一个字节按普通字符输出
			out.WriteString(`\\`)
		case '"':
			inString = false
			out.WriteByte(c)
		default:
			if c < 0x20 {
				_, _ = fmt.Fprintf(&out, `\u%04x`, c)
				continue
			}
			out.WriteByte(c)
		}
	}
	return out.Bytes()
}
