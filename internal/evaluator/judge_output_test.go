package evaluator

import (
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	evaluatorcontract "github.com/V3teran/liusha/internal/evaluator/contract"
)

// 判定终稿的验收就是判定解析器本身：说明文字夹着 JSON、分析里引用了响应片段（片段自己就是
// JSON 对象）也认——模型在 JSON 外写的说明不是不合格。取不出判定、verdict 不是 confirmed /
// refuted、认不出哪个是判定的不认。
func TestVerdictOutputCheck(t *testing.T) {
	for answer, ok := range map[string]bool{
		`{"verdict":"confirmed","confidence":0.9}`: true,
		"复现成功，基线与利用请求差分明显。\n\n```json\n{\"verdict\":\"confirmed\",\"confidence\":0.95}\n```": true,
		"匿名返回 401，正文 `{\"error\":\"login required\"}`；登录后返回 200，正文 {\"items\":[{\"id\":1}]}。\n\n" +
			`{"verdict":"refuted","confidence":0.8,"reasoning":"匿名拿不到数据"}`: true,
		`{"verdict":"refuted","confidence":0.6}`:        true,
		`{"verdict":"confirmed"} {"verdict":"refuted"}`: false,
		`{"confidence":0.9}`:                            false,
		`{"verdict":"judge_unavailable"}`:               false,
		"假设坐实。":                                         false,
		"":                                              false,
	} {
		err := verdictOutputCheck(answer)
		if ok {
			assert.NoError(t, err, answer)
		} else {
			assert.Error(t, err, answer)
		}
	}
}

// 判定契约逐一讲到判定 JSON 的每个字段：契约是评估者填写判定的唯一依据，与解析形状不得漂移。
func TestContractDescribesVerdictFields(t *testing.T) {
	typ := reflect.TypeOf(verdictJSON{})
	for i := range typ.NumField() {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		if !strings.Contains(evaluatorcontract.Text, "`"+name+"`") {
			t.Errorf("判定契约缺少判定字段 %s", name)
		}
	}
}
