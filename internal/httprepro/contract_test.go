package httprepro

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// http 配方形状的自描述契约逐一讲到断言的每个谓词与最小子串长度：契约是 LLM 写配方的唯一
// 依据，与归一化、复现通道的形状不得漂移。
func TestKindContractDescribesHTTPRecipe(t *testing.T) {
	text := Kind{}.RecipeContract()
	typ := reflect.TypeOf(Assertion{})
	for i := range typ.NumField() {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		if !strings.Contains(text, "`"+name+"`") {
			t.Errorf("http 配方契约缺少断言谓词 %s", name)
		}
	}
	if want := fmt.Sprintf("至少 %d 个字符", MinBodyContainsLen); !strings.Contains(text, want) {
		t.Errorf("http 配方契约应写明 body_contains 最小长度：%s", want)
	}
	if !strings.Contains(text, `"kind": "`+Name+`"`) {
		t.Errorf("http 配方契约应以 kind=%s 说明配方形状", Name)
	}
}

// http 配方形状的证据判读契约逐一讲到复现证据的每个字段（method/url 是请求本身，不必解释）：
// 证据怎么读只有这一处说明，与复现通道的证据形状不得漂移。
func TestKindContractDescribesHTTPEvidence(t *testing.T) {
	text := Kind{}.EvidenceContract()
	typ := reflect.TypeOf(replayEvidence{})
	for i := range typ.NumField() {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		if name == "method" || name == "url" {
			continue
		}
		if !strings.Contains(text, "`"+name+"`") {
			t.Errorf("http 证据契约缺少证据字段 %s", name)
		}
	}
}
