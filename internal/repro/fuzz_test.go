package repro

import (
	"encoding/json"
	"testing"
)

// FuzzNormalize：配方信封归一对任意输入都不 panic；错误与非空结果互斥（要么报明确原因，
// 要么给出可用的配方与认定的形状）。
func FuzzNormalize(f *testing.F) {
	f.Add(`{"steps":[{"action":"GET https://t.example.com/"}],"assert":"状态码 200"}`)
	f.Add(`{"http":{"request":{"method":"GET","url":"https://t.example.com/"}},"assert":"200"}`)
	f.Add(`{"recipe":"不是对象"}`)
	f.Add(`{`)
	f.Add(`[]`)
	f.Add(`null`)
	f.Add(`"字符串"`)
	f.Fuzz(func(t *testing.T, raw string) {
		reg := NewRegistry()
		got, _, err := reg.Normalize(json.RawMessage(raw))
		if err != nil {
			if got != nil {
				t.Fatalf("报错时不应给出结果，得 %s", got)
			}
			return
		}
		if len(got) == 0 {
			t.Fatal("成功时应给出归一后的配方")
		}
		if !json.Valid(got) {
			t.Fatalf("归一结果应是合法 JSON: %s", got)
		}
		var env struct {
			Kind string `json:"kind"`
		}
		if json.Unmarshal(got, &env) != nil || env.Kind == "" {
			t.Fatalf("归一结果应是带形状的信封: %s", got)
		}
	})
}
