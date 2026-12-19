package httprepro

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/V3teran/liusha/internal/evaluator"
)

// 写入侧与复现门是同一把尺子：归一化通过的配方，复现门一定发得出请求；归一化拒绝的，复现门在
// 发出任何请求之前就判死。此前两边各写各的——写入侧放行「只有说明的断言」，到了复现门才判死，
// 主张连同配方出圈，执行者始终不知道错在哪（dev 库 335 条假设里 15 条这样出圈）。
func TestNormalizeAndReplayAgreeOnWhatTheMachineCanRun(t *testing.T) {
	var sent atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sent.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":1,"owner":"a","status":"ok","db":"up"}`))
	}))
	defer srv.Close()

	request := `{"method":"GET","url":"` + srv.URL + `/items","headers":{},"body":""}`
	cases := []struct {
		name   string
		repro  string
		broken bool
		wants  []string // 归一化的报错里应出现的话（broken 时）
	}{
		// 机器跑得起来的
		{name: "谓词齐全", repro: `{"kind":"http","recipe":{"request":` + request + `},"assert":{"status_code":200,"body_contains":["\"owner\":\"a\""],"header_contains":{"content-type":"application/json"}}}`},
		{name: "说明与谓词并存", repro: `{"kind":"http","recipe":{"request":` + request + `},"assert":{"description":"匿名可读","status_code":200}}`},
		{name: "状态码写成字符串", repro: `{"kind":"http","recipe":{"request":` + request + `},"assert":{"status_code":"200"}}`},
		{name: "响应头谓词是空数组", repro: `{"kind":"http","recipe":{"request":` + request + `},"assert":{"status_code":200,"header_not_contains":[]}}`},
		{name: "响应头谓词只写头名", repro: `{"kind":"http","recipe":{"request":` + request + `},"assert":{"header_not_contains":"set-cookie","header_contains":"Server"}}`},
		{name: "响应头谓词写成一句话", repro: `{"kind":"http","recipe":{"request":` + request + `},"assert":{"header_contains":"Content-Type: application/json"}}`},

		// 机器跑不起来、也猜不出该怎么改的
		{name: "只有说明没有谓词", broken: true,
			repro: `{"kind":"http","recipe":{"request":` + request + `},"assert":{"description":"匿名请求返回 status 200 且 body 含 owner"}}`,
			wants: []string{"没有一条机器谓词", "status_code", "body_contains"}},
		{name: "断言是空对象", broken: true, repro: `{"kind":"http","recipe":{"request":` + request + `},"assert":{}}`,
			wants: []string{"没有一条机器谓词"}},
		{name: "没有 assert 字段", broken: true, repro: `{"kind":"http","recipe":{"request":` + request + `}}`,
			wants: []string{"缺少 assert"}},
		{name: "断言是一段话", broken: true, repro: `{"kind":"http","recipe":{"request":` + request + `},"assert":"匿名请求返回 200 且正文含 owner"}`,
			wants: []string{"没有一条机器谓词"}},
		{name: "响应头谓词只写了值", broken: true, repro: `{"kind":"http","recipe":{"request":` + request + `},"assert":{"status_code":200,"header_contains":["text/plain"]}}`,
			wants: []string{"header_contains", "头名 → 子串"}},
		{name: "响应头谓词数组里有一个认不出", broken: true, repro: `{"kind":"http","recipe":{"request":` + request + `},"assert":{"header_contains":["Server","text/plain"]}}`,
			wants: []string{"header_contains", "头名 → 子串"}},
		{name: "正文谓词不是数组", broken: true, repro: `{"kind":"http","recipe":{"request":` + request + `},"assert":{"body_contains":{"contains":"owner"}}}`,
			wants: []string{"body_contains", "须是子串数组"}},
		{name: "状态码写成小数", broken: true, repro: `{"kind":"http","recipe":{"request":` + request + `},"assert":{"status_code":200.5}}`,
			wants: []string{"status_code", "须是整数"}},
		{name: "验证请求地址不完整", broken: true, repro: `{"kind":"http","recipe":{"request":{"method":"GET","url":"/items","headers":{},"body":""}},"assert":{"status_code":200}}`,
			wants: []string{"request 非法", "完整 URL"}},
		{name: "对照请求地址不完整", broken: true,
			repro: `{"kind":"http","recipe":{"request":` + request + `,"baseline":{"method":"GET","url":"/items","headers":{},"body":""}},"assert":{"status_code":200}}`,
			wants: []string{"baseline 非法", "完整 URL"}},
		{name: "子串过短", broken: true, repro: `{"kind":"http","recipe":{"request":` + request + `},"assert":{"body_contains":["ok"]}}`,
			wants: []string{"断言无鉴别力"}},

		// 几处问题一次报全：退回只有一次，只报一处的话模型改了它、另一处还在
		{name: "请求与鉴别力都有问题", broken: true, repro: `{"kind":"http","recipe":{"request":{"method":"GET","url":"/items","headers":{},"body":""}},"assert":{"body_contains":["ok"]}}`,
			wants: []string{"request 非法", "断言无鉴别力"}},
		{name: "两个谓词字段都写错形状", broken: true, repro: `{"kind":"http","recipe":{"request":` + request + `},"assert":{"header_contains":["text/plain"],"status_code":"abc"}}`,
			wants: []string{"header_contains", "status_code"}},
	}

	r := NewReplayer(srv.Client())
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := sent.Load()
			out, _, err := normalize(mustJSON(t, tc.repro))
			if !tc.broken {
				if err != nil {
					t.Fatalf("归一化应通过: %v", err)
				}
				// 复现门读到的永远是归一化之后落图的信封
				if _, err := r.Replay(context.Background(), out); err != nil {
					t.Fatalf("归一化通过的配方，复现门必须跑得起来: %v", err)
				}
				if sent.Load() == before {
					t.Fatal("复现门应发出请求")
				}
				return
			}
			if err == nil {
				t.Fatalf("归一化应拒绝: %s", out)
			}
			for _, want := range tc.wants {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("报错应说明「%s」，实际：%s", want, err)
				}
			}
			// 归一化拒绝的配方以原始形状落图（收割保留原样），复现门同样判死，且一个请求都不发
			_, gateErr := r.Replay(context.Background(), mustJSON(t, tc.repro))
			if gateErr == nil {
				t.Fatal("归一化拒绝的配方，复现门不应放行")
			}
			if !errors.Is(gateErr, evaluator.ErrInvalidRecipe) && !errors.Is(gateErr, evaluator.ErrAssertNotDiscriminative) {
				t.Errorf("复现门的拒绝应带哨兵错误（配方缺陷或断言无鉴别力），实际: %v", gateErr)
			}
			if got := sent.Load(); got != before {
				t.Errorf("配方跑不起来就不该发请求，发了 %d 个", got-before)
			}
		})
	}
}

// 归一化把写得出的笔误补全成机器要的形状：落图的是补全后的断言，不是原样。
func TestNormalize_RepairsHeaderPredicateShapes(t *testing.T) {
	const request = `{"method":"GET","url":"http://h/items","headers":{},"body":""}`
	cases := []struct {
		name   string
		assert string
		want   map[string]any
	}{
		{"空数组即没有要约束的头", `{"status_code":200,"header_not_contains":[]}`, map[string]any{"status_code": float64(200), "header_not_contains": map[string]any{}}},
		{"裸头名即要求该头不存在", `{"header_not_contains":"set-cookie"}`, map[string]any{"header_not_contains": map[string]any{"set-cookie": ""}}},
		{"裸头名即要求该头存在", `{"header_contains":"X-Custom"}`, map[string]any{"header_contains": map[string]any{"x-custom": ""}}},
		{"一句话的头条件", `{"header_contains":"Content-Type: application/json"}`, map[string]any{"header_contains": map[string]any{"content-type": "application/json"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, _, err := normalize(mustJSON(t, `{"kind":"http","recipe":{"request":`+request+`},"assert":`+tc.assert+`}`))
			if err != nil {
				t.Fatalf("归一化应通过: %v", err)
			}
			var env struct {
				Assert map[string]any `json:"assert"`
			}
			if err := json.Unmarshal(out, &env); err != nil {
				t.Fatalf("归一化产物应为信封: %v", err)
			}
			for key, want := range tc.want {
				if got := env.Assert[key]; !assertJSONEqual(got, want) {
					t.Fatalf("assert.%s = %#v，期望 %#v", key, got, want)
				}
			}
		})
	}
}

func assertJSONEqual(got, want any) bool {
	a, _ := json.Marshal(got)
	b, _ := json.Marshal(want)
	return string(a) == string(b)
}

// 断言无鉴别力是带哨兵的质量拒绝：文本面向写配方的模型（没有英文的哨兵原文），复现门据哨兵
// 把它落成证伪。
func TestParseRecipe_QualityRejectionCarriesTheSentinel(t *testing.T) {
	_, err := parseRecipe(
		mustJSON(t, `{"request":{"method":"GET","url":"http://h/items","headers":{},"body":""}}`),
		mustJSON(t, `{"body_contains":["ok","uid"]}`))
	if err == nil {
		t.Fatal("过短的子串应被拒")
	}
	if !errors.Is(err, evaluator.ErrAssertNotDiscriminative) {
		t.Fatalf("应带断言无鉴别力的哨兵: %v", err)
	}
	if errors.Is(err, evaluator.ErrInvalidRecipe) {
		t.Fatalf("断言无鉴别力不是配方缺陷: %v", err)
	}
	for _, want := range []string{"断言无鉴别力", `"ok"`, `"uid"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("报错应说到 %s: %s", want, err)
		}
	}
	if strings.Contains(err.Error(), "assert not discriminative") {
		t.Errorf("给模型看的报错不该带哨兵原文: %s", err)
	}

	// 经复现门原样带出：复现门据它把主张落成证伪（不是配方缺陷），且一个请求都不发。
	_, err = NewReplayer(http.DefaultClient).Replay(context.Background(), mustJSON(t,
		`{"kind":"http","recipe":{"request":{"method":"GET","url":"http://h/items","headers":{},"body":""}},"assert":{"body_contains":["ok","uid"]}}`))
	if !errors.Is(err, evaluator.ErrAssertNotDiscriminative) {
		t.Fatalf("复现门的拒绝应带断言无鉴别力的哨兵: %v", err)
	}
}
