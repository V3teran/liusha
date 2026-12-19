package httprepro

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/V3teran/liusha/internal/evaluator"
	"github.com/V3teran/liusha/internal/httpreplay"
)

// http 配方的机器口径：一份配方机器跑不跑得起来，只在这里判定。
//
// 写入侧（Kind.Normalize，执行者交终稿时）与复现门（Replayer.Replay）共用 parseRecipe：归一化
// 通过的配方，机器一定跑得起来；跑不起来的，执行者交终稿时就被退回重写（见执行者的终稿验收），
// 不带着注定判死的配方去占复现门的名额。报错面向写配方的模型，一次说出查到的全部问题——退回
// 只有一次，只报第一个问题的话，模型改了它、另一个还在，照样判死。

// machinePredicates 是 http 断言认得的机器谓词，与把一句说明写成谓词的例子。
const machinePredicates = `机器只认 status_code / body_contains / body_not_contains / header_contains / header_not_contains / min_duration_ms，说明文字（description）不读。把「返回 200 且正文含 X」写成 {"status_code": 200, "body_contains": ["X"]}`

// SelfContainedRequest 是自包含的完整 HTTP 请求（repro.request 的形状）。
// 配方不引用 traffic_id——工具自发的流量（http_request 等）直接以完整请求
// 形态进配方，可移植（可导出为 curl）、无外部状态依赖。
type SelfContainedRequest struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

// toSource 把自包含请求投影成 httpreplay.Source（headers key 统一小写）。请求不完整时返回错误
// （不包装成配方缺陷：由 parseRecipe 说出是验证请求还是对照请求不合法）。
func (r SelfContainedRequest) toSource() (httpreplay.Source, error) {
	method := strings.ToUpper(strings.TrimSpace(r.Method))
	if method == "" {
		method = "GET"
	}
	if !strings.HasPrefix(r.URL, "http://") && !strings.HasPrefix(r.URL, "https://") {
		return httpreplay.Source{}, fmt.Errorf("url 必须是完整 URL（含 http:// 或 https://），当前 %q", r.URL)
	}
	if _, err := url.Parse(r.URL); err != nil {
		return httpreplay.Source{}, fmt.Errorf("url 解析失败: %w", err)
	}
	headers := make(map[string]string, len(r.Headers))
	for k, v := range r.Headers {
		headers[strings.ToLower(k)] = v
	}
	hdrJSON, err := json.Marshal(headers)
	if err != nil {
		return httpreplay.Source{}, fmt.Errorf("marshal headers: %w", err)
	}
	return httpreplay.Source{
		Method:  method,
		URL:     r.URL,
		Headers: hdrJSON,
		Body:    []byte(r.Body),
	}, nil
}

// Assertion 是坐实断言：全部满足才算复现坐实。至少要有一条机器谓词，
// 否则是橡皮图章（空断言"确认"一切）——拒绝坐实。
type Assertion struct {
	StatusCode      *int     `json:"status_code,omitempty"`       // 响应码须等于此值
	BodyContains    []string `json:"body_contains,omitempty"`     // 响应体须含全部子串
	BodyNotContains []string `json:"body_not_contains,omitempty"` // 响应体须不含任一子串
	// 响应头 key→子串：头须存在且含子串（子串为空即只要求头存在）。
	HeaderContains map[string]string `json:"header_contains,omitempty"`
	// 响应头 key→子串：头不存在，或存在但不含子串（子串为空即要求头不存在）——
	// 缺失安全头、Cookie 缺 HttpOnly 这类配置弱点的证据。
	HeaderNotContains map[string]string `json:"header_not_contains,omitempty"`
	MinDurationMs     *int              `json:"min_duration_ms,omitempty"` // 响应耗时至少 N ms
}

func (a Assertion) empty() bool {
	return a.StatusCode == nil && len(a.BodyContains) == 0 && len(a.BodyNotContains) == 0 &&
		len(a.HeaderContains) == 0 && len(a.HeaderNotContains) == 0 && a.MinDurationMs == nil
}

// invalidRecipe 包装确定性配方缺陷（形状不对、缺字段）：重放必然同样失败，复现门据
// evaluator.ErrInvalidRecipe 快速终局出圈。
func invalidRecipe(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{evaluator.ErrInvalidRecipe}, args...)...)
}

// parsedRecipe 是一份机器跑得起来的 http 配方：验证请求与对照请求已投影成重放源，断言至少有
// 一条机器谓词。复现门只拿它重放，重放途中不再有配方层面的出错点。
type parsedRecipe struct {
	Request  httpreplay.Source
	Baseline *httpreplay.Source
	Assert   Assertion
}

// parseRecipe 按复现通道的口径解析一份 http 配方，机器跑不起来即报错，一次报出查到的全部问题
// （以换行分隔）：recipe 解析得开；验证请求与对照请求完整合法；assert 的每个字段是机器谓词
// 要求的形状；至少有一条机器谓词（只写说明文字等于没有断言）；body_contains 的子串有鉴别长度
// （见 assertDiscriminative）。确定性配方缺陷带 evaluator.ErrInvalidRecipe，断言无鉴别力带
// evaluator.ErrAssertNotDiscriminative——两者并存时都报，复现门按后者落成证伪，审计里看得到全文。
func parseRecipe(recipe, assert json.RawMessage) (parsedRecipe, error) {
	var parsed parsedRecipe
	var problems []error
	request, baseline, err := decodeRecipe(recipe)
	if err != nil {
		problems = append(problems, err)
	} else {
		if parsed.Request, err = request.toSource(); err != nil {
			problems = append(problems, invalidRecipe("request 非法——%v", err))
		}
		if baseline != nil {
			if src, bErr := baseline.toSource(); bErr != nil {
				problems = append(problems, invalidRecipe("baseline 非法——%v", bErr))
			} else {
				parsed.Baseline = &src
			}
		}
	}
	// 断言解析得开才谈得上有没有谓词、有没有鉴别力；解析不开的字段，值本来就不可信。
	if parsed.Assert, err = decodeAssert(assert); err != nil {
		problems = append(problems, err)
	} else {
		if parsed.Assert.empty() {
			problems = append(problems, invalidRecipe("assert 没有一条机器谓词。%s", machinePredicates))
		}
		if qErr := assertDiscriminative(parsed.Assert); qErr != nil {
			problems = append(problems, qErr)
		}
	}
	return parsed, errors.Join(problems...)
}

// decodeRecipe 解析 recipe 段：验证请求，与可选的对照请求。
func decodeRecipe(recipe json.RawMessage) (request SelfContainedRequest, baseline *SelfContainedRequest, err error) {
	if len(recipe) == 0 {
		return request, nil, invalidRecipe(`recipe 为空（需 {"request": {...}, "baseline": {...}?}）`)
	}
	var core struct {
		Request  SelfContainedRequest  `json:"request"`
		Baseline *SelfContainedRequest `json:"baseline"`
	}
	if err := json.Unmarshal(recipe, &core); err != nil {
		return request, nil, invalidRecipe("recipe 解析失败（request 与 baseline 须是 {method, url, headers, body} 的对象）: %v", err)
	}
	return core.Request, core.Baseline, nil
}

// decodeAssert 解析 assert：只认机器谓词字段（说明文字等其余字段不读），每个字段须是它要求的
// 形状，写错了就说出该怎么写。
func decodeAssert(assert json.RawMessage) (Assertion, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(assert, &fields); err != nil || fields == nil {
		return Assertion{}, invalidRecipe("assert 没有一条机器谓词，须是逐条写机器谓词的对象。%s", machinePredicates)
	}
	var a Assertion
	shape := []struct {
		name string
		dst  any
		how  string
	}{
		{"status_code", &a.StatusCode, "须是整数，如 200"},
		{"body_contains", &a.BodyContains, `须是子串数组，如 ["login required"]`},
		{"body_not_contains", &a.BodyNotContains, `须是子串数组，如 ["login required"]`},
		{"header_contains", &a.HeaderContains, `须是「头名 → 子串」的对象，如 {"content-type": "application/json"}（只要求该头存在时子串写空串）`},
		{"header_not_contains", &a.HeaderNotContains, `须是「头名 → 子串」的对象，如 {"set-cookie": "HttpOnly"}（只要求该头不存在时子串写空串）`},
		{"min_duration_ms", &a.MinDurationMs, "须是整数（毫秒）"},
	}
	var problems []error
	for _, f := range shape {
		raw, ok := fields[f.name]
		if !ok || string(raw) == "null" {
			continue
		}
		if err := json.Unmarshal(raw, f.dst); err != nil {
			problems = append(problems, invalidRecipe("assert 的 %s %s", f.name, f.how))
		}
	}
	return a, errors.Join(problems...)
}

// assertDiscriminative 是断言鉴别力的机器守卫（假阳性第一道机器防线）：body_contains 的每个子串
// 须有 MinBodyContainsLen 的长度——过短的子串几乎必命中任意页面。常规状态码、页面常态特征等
// 是否有鉴别力不在这里判，由评估者结合对照终判。写入侧与本守卫同一出处（parseRecipe）。
func assertDiscriminative(a Assertion) error {
	var problems []error
	for _, want := range a.BodyContains {
		if len(strings.TrimSpace(want)) < MinBodyContainsLen {
			problems = append(problems, qualityRejection{fmt.Sprintf(
				"断言无鉴别力：body_contains 子串 %q 短于 %d 字符（几乎必命中任意页面）。断言应捕捉验证响应独有的特征：只在主张成立时才出现的完整内容片段",
				want, MinBodyContainsLen)})
		}
	}
	return errors.Join(problems...)
}

// qualityRejection 是断言无鉴别力的质量拒绝：文本面向写配方的模型（随终稿验收交还），经 Unwrap
// 带上哨兵错误，复现门据此把它落成证伪（不是配方缺陷）。
type qualityRejection struct{ text string }

func (e qualityRejection) Error() string { return e.text }

func (e qualityRejection) Unwrap() error { return evaluator.ErrAssertNotDiscriminative }
