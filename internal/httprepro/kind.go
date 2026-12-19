// Package httprepro 是 http 配方形状：配方是一个完整的 HTTP 请求（可带对照请求），判据
// 是状态码、响应体、响应头与耗时谓词。它向中立核心提供两样东西——配方的形状矫正
// （repro.Kind）与机器复现通道（evaluator.Replayer）；两者对「一份配方机器跑不跑得起来」的判定
// 是同一处（recipe.go 的 parseRecipe）。
package httprepro

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Name 是 http 形状在信封里的 kind 取值。
const Name = "http"

// MinBodyContainsLen 是 body_contains 子串的最小鉴别长度：过短的子串（如 "1"/"2"/"3"）
// 几乎必然命中任意页面。写入侧与复现通道共用此阈值。
const MinBodyContainsLen = 4

// Kind 实现 repro.Kind。
type Kind struct{}

// Name 实现 repro.Kind。
func (Kind) Name() string { return Name }

// Recognizes 实现 repro.Kind：recipe 内或顶层（笔误）写了 request。
func (Kind) Recognizes(fields map[string]json.RawMessage) bool {
	if len(fields["request"]) > 0 {
		return true
	}
	var recipe struct {
		Request json.RawMessage `json:"request"`
	}
	return json.Unmarshal(fields["recipe"], &recipe) == nil && len(recipe.Request) > 0
}

// Example 实现 repro.Kind。
func (Kind) Example() string {
	return `{"kind": "http", "recipe": {"request": {"method": "GET", "url": "http://host/path?q=1", "headers": {}, "body": ""}}, "assert": {"body_contains": [...]}}`
}

// RecipeContract 实现 repro.Kind：返回给执行者的 http 配方契约段。
func (Kind) RecipeContract() string {
	return `### kind = "http"：单个自包含 HTTP 请求

仅用于**单次无前置依赖的 HTTP 请求**就能完整表达触发与结论的主张。复现通道原样重发请求，按断言判定；可带一个对照请求。凡依赖前置步骤、多步链条才成立的主张（即使最后一步是单个 HTTP 请求），改用 ` + "`steps`" + ` 配方按顺序写明完整过程。

` + "```json" + `
{
  "kind": "http",
  "recipe": {
    "request":  {"method": "GET", "url": "http://host.local/items/42", "headers": {}, "body": ""},
    "baseline": {"method": "GET", "url": "http://host.local/items/41", "headers": {}, "body": ""}
  },
  "assert": {"body_contains": ["\"owner\":"]}
}
` + "```" + `

- ` + "`recipe.request`" + `：完整的验证请求，四个字段齐全（` + "`headers`" + ` 可为 ` + "`{}`" + `、` + "`body`" + ` 可为 ` + "`\"\"`" + `），` + "`url`" + ` 带 ` + "`http://`" + ` 或 ` + "`https://`" + `
- ` + "`recipe.baseline`" + `（可选）：对照请求。提供后差分自动生效——断言须命中验证响应、且对照响应不命中
- ` + "`assert`" + `：验证响应的**独有特征**，逐条写成下面的机器谓词，至少一条，全部满足才算复现。说明文字机器不读（` + "`description`" + ` 一类字段只是注记），只写它等于没有断言
  - ` + "`status_code`" + `：响应码等于此值
  - ` + "`body_contains`" + ` / ` + "`body_not_contains`" + `：响应体含全部子串 / 不含任一子串（子串至少 4 个字符）
  - ` + "`header_contains`" + `：响应头存在并含子串，写成「头名 → 子串」的对象（子串为空即只要求该头存在）
  - ` + "`header_not_contains`" + `：响应头不存在或不含子串，写成「头名 → 子串」的对象（子串为空即要求该头不存在）
  - ` + "`min_duration_ms`" + `：响应耗时至少 N 毫秒
- 只描述目标自身某种属性、没有触发输入的主张，不带 baseline，断言直接写该属性在响应上的机器特征（状态码、正文片段、响应头）
- 单独的 ` + "`status_code`" + `、页面常态内容（通用标题、导航文字）在任何响应里都会出现，不是独有特征`
}

// EvidenceContract 实现 repro.Kind：返回给评估者的 http 复现证据判读说明。
func (Kind) EvidenceContract() string {
	return `- **kind = "http"**：复现通道原样重发配方里的请求，返回：
  - ` + "`status_code`" + ` / ` + "`duration_ms`" + ` / ` + "`response_headers`" + ` / ` + "`response_body_len`" + ` / ` + "`response_body_snippet`" + `：验证请求的响应（正文截断）
  - ` + "`has_baseline`" + ` 为真时还有 ` + "`baseline_status_code`" + ` / ` + "`baseline_duration_ms`" + ` / ` + "`baseline_body_len`" + `：对照请求的响应
  - ` + "`assert_passed`" + ` / ` + "`assert_hit`" + ` / ` + "`assert_total`" + ` / ` + "`assert_reasons`" + `：配方断言的机器判定——是否全部通过、命中几条 / 共几条、逐条理由。只是参考，不是结论；断言一条都没命中的主张不到你这里（复现门按证据没拿到直接证伪），到你这里的至少命中了一条，命中的算不算主张成立的证据由你判断
  - ` + "`session_refresh`" + `：会话失效时换用已录入身份重试的记录，用来区分「环境会话失效」与「主张不成立」
  - 指纹 ` + "`target`" + ` 写验证请求的「方法 + 不带查询串的 URL」（如 ` + "`GET http://host.local/items`" + `）`
}

// Normalize 实现 repro.Kind：扁平形状包装 → assert 形状矫正（写得出的笔误在写入侧补全）→ 请求
// 字段的写法约定 → 与复现门同一道解析（parseRecipe）。报错面向写配方的模型，一次说出全部问题。
func (Kind) Normalize(fields map[string]json.RawMessage) (recipe, assert json.RawMessage, err error) {
	switch {
	case len(fields["recipe"]) > 0:
		recipe = fields["recipe"]
	case len(fields["request"]) > 0:
		// 扁平形状（LLM 常见笔误：request/baseline 写在顶层未嵌入 recipe）→ 提进 recipe。
		wrapped := map[string]json.RawMessage{"request": fields["request"]}
		if len(fields["baseline"]) > 0 {
			wrapped["baseline"] = fields["baseline"]
		}
		if recipe, err = json.Marshal(wrapped); err != nil {
			return nil, nil, fmt.Errorf("repro 归一化失败: %w", err)
		}
	default:
		return nil, nil, fmt.Errorf("http 配方缺少 recipe.request。\n\n正确格式：%s", Kind{}.Example())
	}
	assert = fields["assert"]
	if len(assert) == 0 {
		return nil, nil, invalidRecipe("repro 缺少 assert 字段。%s", machinePredicates)
	}
	assert = coerceAssertShape(assert)
	if err := requireRequestFields(recipe); err != nil {
		return nil, nil, err
	}
	// 与复现门同一出处：走到这里的配方机器跑不起来，就是这里报的这些问题。
	if _, err := parseRecipe(recipe, assert); err != nil {
		return nil, nil, err
	}
	return recipe, assert, nil
}

// coerceAssertShape 对 assert 做宽容形状矫正（LLM 输出形状不可靠：写得出的笔误在写入侧补全，
// 机器猜不出的一律不猜，留给 parseRecipe 报出该怎么写）：
//   - body_contains / body_not_contains 传单个字符串时自动包装成单元素数组；
//   - header_contains / header_not_contains 传数组或裸字符串时并成「头名 → 子串」的对象
//     （见 coerceHeaderPredicate；有一个头条件认不出就不猜）；
//   - status_code / min_duration_ms 传数字字符串时转成数字。
func coerceAssertShape(assert json.RawMessage) json.RawMessage {
	var raw map[string]json.RawMessage
	if json.Unmarshal(assert, &raw) != nil {
		return assert
	}
	changed := false

	for _, field := range []string{"body_contains", "body_not_contains"} {
		v, ok := raw[field]
		if !ok || len(v) == 0 {
			continue
		}
		trimmed := strings.TrimSpace(string(v))
		if strings.HasPrefix(trimmed, `"`) && json.Valid(v) {
			raw[field] = json.RawMessage("[" + trimmed + "]")
			changed = true
		}
	}

	// 响应头谓词 → 对象（复现通道要的是「头名 → 子串」；形状放任下去，机器解析不了这份断言）
	for _, field := range []string{"header_contains", "header_not_contains"} {
		v, ok := raw[field]
		if !ok || len(v) == 0 {
			continue
		}
		if m := coerceHeaderPredicate(v); m != nil {
			if b, err := json.Marshal(m); err == nil {
				raw[field] = b
				changed = true
			}
		}
	}

	for _, field := range []string{"status_code", "min_duration_ms"} {
		v, ok := raw[field]
		if !ok || len(v) == 0 {
			continue
		}
		trimmed := strings.TrimSpace(string(v))
		if len(trimmed) > 1 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
			inner := trimmed[1 : len(trimmed)-1]
			if isJSONInt(inner) {
				raw[field] = json.RawMessage(inner)
				changed = true
			}
		}
	}

	if !changed {
		return assert
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return assert
	}
	return b
}

// coerceHeaderPredicate 把响应头谓词矫正成「头名 → 子串」的对象，认三种写法：
//   - 空数组：没有要约束的响应头（空对象）；
//   - 数组：每个元素是一个头条件（对象、或字符串，见 headerEntry），合并；
//   - 裸字符串：一个头条件。
//
// 有一个头条件认不出就返回 nil（原样透传，由 parseRecipe 报出正确的写法）——认不出不等于没有：
// 把认不出的丢掉、只留下认得出的，这条断言就被悄悄改写了；只有值没有头名的数组若并成空对象，
// 更是整条悄悄丢了。
func coerceHeaderPredicate(v json.RawMessage) map[string]string {
	trimmed := strings.TrimSpace(string(v))
	switch {
	case strings.HasPrefix(trimmed, "["):
		var elems []json.RawMessage
		if json.Unmarshal(v, &elems) != nil {
			return nil
		}
		merged := make(map[string]string, len(elems))
		for _, e := range elems {
			var obj map[string]json.RawMessage
			var str string
			switch {
			case json.Unmarshal(e, &obj) == nil:
				for k, rv := range obj {
					var s string
					if json.Unmarshal(rv, &s) != nil {
						return nil
					}
					merged[strings.ToLower(strings.TrimSpace(k))] = s
				}
			case json.Unmarshal(e, &str) == nil:
				k, val, ok := headerEntry(str)
				if !ok {
					return nil
				}
				merged[strings.ToLower(k)] = val
			default:
				return nil
			}
		}
		return merged
	case strings.HasPrefix(trimmed, `"`):
		var str string
		if json.Unmarshal(v, &str) != nil {
			return nil
		}
		k, val, ok := headerEntry(str)
		if !ok {
			return nil
		}
		return map[string]string{strings.ToLower(k): val}
	}
	return nil
}

// headerEntry 认一个字符串写的头条件：「头名: 子串」「头名=子串」，或只写头名——子串为空，
// header_contains 据此要求该头存在、header_not_contains 要求该头不存在。认不出即不是头条件。
func headerEntry(s string) (key, value string, ok bool) {
	for _, sep := range []string{": ", ":", "="} {
		if idx := strings.Index(s, sep); idx > 0 {
			k, v := strings.TrimSpace(s[:idx]), strings.TrimSpace(s[idx+len(sep):])
			if k != "" && v != "" {
				return k, v, true
			}
		}
	}
	if name := strings.TrimSpace(s); isHeaderName(name) {
		return name, "", true
	}
	return "", "", false
}

// isHeaderName 判断字符串是否是合法的 HTTP 头名（RFC 9110 token）。
func isHeaderName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// isJSONInt 判断字符串是否为纯整数形态（status_code/min_duration_ms 用）。
func isJSONInt(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// requireRequestFields 是请求的写法约定：验证请求的四个字段齐全（headers 可为 {}、body 可为 ""）。
// 这只是约定，只在写入侧要求；请求合不合法由 parseRecipe 判定，与复现门同一出处。
func requireRequestFields(recipe json.RawMessage) error {
	var rc struct {
		Request struct {
			Method  string                 `json:"method"`
			URL     string                 `json:"url"`
			Headers map[string]interface{} `json:"headers"`
			Body    *string                `json:"body"` // 指针区分未提供与空串
		} `json:"request"`
	}
	if err := json.Unmarshal(recipe, &rc); err != nil {
		return fmt.Errorf("http 配方的 recipe 解析失败: %w", err)
	}
	req := rc.Request
	var missing []string
	if req.Method == "" {
		missing = append(missing, "method")
	}
	if req.URL == "" {
		missing = append(missing, "url")
	}
	if req.Headers == nil {
		missing = append(missing, "headers")
	}
	if req.Body == nil {
		missing = append(missing, "body")
	}
	if len(missing) > 0 {
		return fmt.Errorf("recipe.request 缺少必需字段: %v\n\n"+
			"request 必须四字段齐全（headers 可 {}、body 可 \"\"），url 须含 http:// 或 https://", missing)
	}
	return nil
}
