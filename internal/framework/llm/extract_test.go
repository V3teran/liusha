package llm

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// verdict 与 output 照着评估者、执行者的输出契约各取最小形状：前者的输出只认一个字段，后者的
// 输出要两个字段都带。
type verdict struct {
	Verdict    string  `json:"verdict"`
	Confidence float64 `json:"confidence"`
}

type output struct {
	Status       string   `json:"status"`
	Summary      string   `json:"summary"`
	Observations []string `json:"observations"`
}

func verdictLegal(v *verdict) error {
	if v.Verdict != "confirmed" && v.Verdict != "refuted" {
		return fmt.Errorf("verdict %q 不是 confirmed / refuted", v.Verdict)
	}
	return nil
}

func TestFindOutput_ProseAroundTheObject(t *testing.T) {
	var v verdict
	require.NoError(t, FindOutput("前后闲聊\n```json\n{\"verdict\": \"confirmed\", \"confidence\": 0.9}\n```\n尾随文本", &v, verdictLegal, "verdict"))
	assert.Equal(t, verdict{Verdict: "confirmed", Confidence: 0.9}, v)
}

// 评估者交回的终稿常是「分析（夹着引用的响应）→ 判定」：响应片段自己就是 JSON 对象，按「首个 {
// 到末个 }」截出来的是片段、分析与判定的并集，解不开——实测留存的 51 份被退回的终稿无一例外。
func TestFindOutput_SnippetsInTheProseDoNotHideTheOutput(t *testing.T) {
	const draft = "取证完成，逐项核对：\n\n" +
		"- 匿名请求返回 401，正文 `{\"error\":\"login required\"}`\n" +
		"- 带会话的请求返回 200，正文 {\"items\":[{\"id\":1},{\"id\":2}]}\n" +
		"- 模板里 `{{user}}` 原样落进页面\n\n" +
		"{\"verdict\":\"confirmed\",\"confidence\":0.95,\"reasoning\":\"匿名与登录后差分明显\"}"
	assert.Len(t, jsonObjects(draft), 3, "两个响应片段与判定各是一个对象")

	var v verdict
	require.NoError(t, FindOutput(draft, &v, verdictLegal, "verdict"))
	assert.Equal(t, verdict{Verdict: "confirmed", Confidence: 0.95}, v)
}

// 正文里引用的响应也带 status（健康检查的 {"status":"ok"}）：它没有 observations，靠第二个字段
// 与输出分得开。只认 status 的话两者都合格，认不出哪个是输出。
func TestFindOutput_LookAlikeInTheProseLosesOnTheFields(t *testing.T) {
	const draft = "健康检查返回 `{\"status\":\"ok\",\"db\":\"up\"}`，接口可用。\n\n" +
		"```json\n{\"status\":\"completed\",\"summary\":\"读到了数据\",\"observations\":[\"列表无需登录\"]}\n```"

	var v output
	require.NoError(t, FindOutput(draft, &v, nil, "status", "observations"))
	assert.Equal(t, output{Status: "completed", Summary: "读到了数据", Observations: []string{"列表无需登录"}}, v)

	before := v
	require.EqualError(t, FindOutput(draft, &v, nil, "status"), "带齐 status 的 JSON 对象有 2 个，认不出哪个是输出")
	assert.Equal(t, before, v, "认不出时不动 v")
}

func TestFindOutput_Errors(t *testing.T) {
	var v verdict
	for answer, want := range map[string]string{
		"":                                "输出里没有 JSON 对象",
		"假设坐实。":                           "输出里没有 JSON 对象",
		`{"confidence":0.9}`:              "输出里没有带齐 verdict 的 JSON 对象",
		`{"verdict":"judge_unavailable"}`: `带齐 verdict 的 JSON 对象不合格：verdict "judge_unavailable" 不是 confirmed / refuted`,
		`{"verdict":5}`:                   "带齐 verdict 的 JSON 对象不合格：json: cannot unmarshal number into Go struct field verdict.verdict of type string",
		`{"verdict":"confirmed"} {"verdict":"refuted"}`: "带齐 verdict 的 JSON 对象有 2 个，认不出哪个是输出",
		// 都不合格时报最后一个的原因：结论通常写在最后
		`{"verdict":"a"} {"verdict":"b"}`: `带齐 verdict 的 JSON 对象有 2 个，都不合格：verdict "b" 不是 confirmed / refuted`,
	} {
		err := FindOutput(answer, &v, verdictLegal, "verdict")
		require.Error(t, err, answer)
		assert.Equal(t, want, err.Error(), answer)
	}

	assert.EqualError(t, FindOutput(`{"verdict":"confirmed"}`, &v, nil), "没给出输出对象须带的字段")
}

// 字段带齐即可，值是 null 也算带：取值是什么意思归 accept 判。
func TestFindOutput_NullValueCountsAsCarried(t *testing.T) {
	var v output
	require.NoError(t, FindOutput(`{"status":"completed","summary":"没有观察","observations":null}`, &v, nil, "status", "observations"))
	assert.Equal(t, output{Status: "completed", Summary: "没有观察"}, v)
}

func TestFindOutput_RawBackslashInString(t *testing.T) {
	// 模型把 Windows 路径原样写进 JSON 字符串：..\evil\.. 是非法转义（\e \w）
	var v struct {
		Cmd string `json:"cmd"`
	}
	require.NoError(t, FindOutput(`{"cmd": "type ..\evil\..\windows\win.ini"}`, &v, nil, "cmd"), "修复后仍解析失败")
	assert.Contains(t, []string{`type ..\\evil\\..windows\\win.ini`, `type ..\evil\..\windows\win.ini`}, v.Cmd)
}

func TestFindOutput_TrailingCommaAndControlChar(t *testing.T) {
	var v struct {
		Items []string `json:"items"`
		Text  string   `json:"text"`
	}
	require.NoError(t, FindOutput("{\"items\": [\"a\", \"b\",], \"text\": \"行1\n行2\"}", &v, nil, "items"))
	assert.Equal(t, []string{"a", "b"}, v.Items)
	assert.Equal(t, "行1\n行2", v.Text)
}

func TestFindOutput_LegalContentUntouched(t *testing.T) {
	// 合法转义（\n \/ \u4e2d）必须原样保留，修复层不得碰语义
	var v struct {
		P string `json:"p"`
	}
	require.NoError(t, FindOutput(`{"p": "a\nb\/c\u4e2d\\"}`, &v, nil, "p"))
	assert.Equal(t, "a\nb/c中\\", v.P)
}

func TestSanitizeJSON(t *testing.T) {
	legal := []byte(`{"a":1}`)
	if got := SanitizeJSON(legal); string(got) != string(legal) {
		t.Fatalf("合法输入被改写: %s", got)
	}
	// \P 与 \a 是非法转义（合法集只有 "\ / b f n r t u）——模型写 Windows
	// 路径的典型现场
	bad := []byte(`{"path": "C:\Program Files\app", "n": 1}`)
	if json.Valid(bad) {
		t.Fatal("测试前提失效：输入本是合法 JSON")
	}
	sanitized := SanitizeJSON(bad)
	if !json.Valid(sanitized) {
		t.Fatalf("修复后仍非法: %s", sanitized)
	}
	var v struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(sanitized, &v); err != nil || v.Path != `C:\Program Files\app` {
		t.Fatalf("v=%+v err=%v", v, err)
	}
}

func TestJSONObjects(t *testing.T) {
	for text, want := range map[string][]string{
		`{"a":1}`:                         {`{"a":1}`},
		`{"a":{"b":1}}`:                   {`{"a":{"b":1}}`},      // 嵌套的对象是它的一部分，不另算
		`{"a":"}{\"x\":1}"}`:              {`{"a":"}{\"x\":1}"}`}, // 字符串里的花括号不计数
		`参数 {id} 必填。{"a":1}`:              {`{"a":1}`},
		`{"a": {"b": 1}, "c": `:           {`{"b": 1}`}, // 没写完的输出：配不上对的 { 让路
		`{ "请求": GET /x, "响应": {"a":1} }`: {`{"a":1}`},  // 解不开的包裹里照样找
		`{{"a":1}}`:                       {`{"a":1}`},
		`{"a":"C:\www"}`:                  {`{"a":"C:\www"}`}, // 修复之后才合法的也算
		`宽度 { 约 " 一半。{"a":"}}"}`:          {`{"a":"}}"}`},     // 前面落单的引号搅不乱从对象自己起算的扫描
		`没有对象`:                            nil,
	} {
		assert.Equal(t, want, jsonObjects(text), text)
	}
}

// objectsByRescanning 是 jsonObjects 的朴素写法：从每个 '{' 起单独扫一遍。它的正确性一眼看得
// 出来，只在这里当对照。
func objectsByRescanning(text string) []string {
	var objects []string
	for i := 0; i < len(text); {
		if text[i] != '{' {
			i++
			continue
		}
		end, ok := objectEnd(text, i)
		if !ok || !validJSON(text[i:end+1]) {
			i++
			continue
		}
		objects = append(objects, text[i:end+1])
		i = end + 1
	}
	return objects
}

func objectEnd(text string, start int) (end int, ok bool) {
	depth := 1
	inString, escaped := false, false
	for i := start + 1; i < len(text); i++ {
		c := text[i]
		switch {
		case escaped:
			escaped = false
		case inString:
			switch c {
			case '\\':
				escaped = true
			case '"':
				inString = false
			}
		case c == '"':
			inString = true
		case c == '{':
			depth++
		case c == '}':
			if depth--; depth == 0 {
				return i, true
			}
		}
	}
	return 0, false
}

// jsonObjects 的配对一遍扫完，不显然正确：拿它和朴素写法在随机输入上逐一对拍。字符表取的都
// 是搅乱配对的——花括号、引号、反斜杠——并且时不时往里塞一个字符串带花括号的合法对象。
func TestJSONObjects_MatchesRescanning(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	alphabet := []byte(`{}"\x :,1`)
	for n := 0; n < 20000; n++ {
		text := make([]byte, rng.IntN(70))
		for i := range text {
			text[i] = alphabet[rng.IntN(len(alphabet))]
		}
		if rng.IntN(2) == 0 {
			at := rng.IntN(len(text) + 1)
			text = []byte(string(text[:at]) + `{"k":"}"}` + string(text[at:]))
		}
		assert.Equal(t, objectsByRescanning(string(text)), jsonObjects(string(text)), "%q", text)
	}

	// 满篇配不上对的花括号：朴素写法要扫上好几秒（每个 '{' 扫到结尾），一遍扫完的不受影响
	var objects [][]string
	start := time.Now()
	for _, text := range []string{
		strings.Repeat("{", 100_000),
		strings.Repeat("{\"a\":", 12_500),
		strings.Repeat("x { \"", 16_666),
		strings.Repeat("{\"k\":\"\"}", 10_000) + `{"verdict":"confirmed"}`,
	} {
		objects = append(objects, jsonObjects(text))
	}
	assert.Less(t, time.Since(start), 2*time.Second)
	require.Len(t, objects, 4)
	assert.Nil(t, objects[0])
	assert.Nil(t, objects[1])
	assert.Nil(t, objects[2])
	assert.Equal(t, slices.Repeat([]string{`{"k":""}`}, 10_000), objects[3][:10_000])
	assert.Equal(t, []string{`{"verdict":"confirmed"}`}, objects[3][10_000:])
}
