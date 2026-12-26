package llm

import (
	"encoding/json"
	"testing"
)

// FuzzFindOutput：任意的终稿文本都不 panic；能取出输出对象时它一定解得开且带齐字段。
// 说明里顺手写的花括号、没写完的输出、机械修复（repairJSON）都要走得到。
func FuzzFindOutput(f *testing.F) {
	f.Add(`模型说明。{"status": "completed", "observations": ["a"]} 以上。`)
	f.Add(`{"status":"ok"}`)
	f.Add(`{"status":"completed","observations":["a"]} {"status":"completed","observations":["b"]}`)
	f.Add(`{"status":"completed","observ`)
	f.Add(`{"status": "completed", "observations": ["a"],,,,}`)
	f.Add("不是 JSON")
	f.Add(`{"observations": [1, {"x":2}], "status": null}`)
	f.Fuzz(func(t *testing.T, content string) {
		var out struct {
			Status       string   `json:"status"`
			Observations []string `json:"observations"`
		}
		if err := FindOutput(content, &out, nil, "status", "observations"); err == nil {
			b, marshalErr := json.Marshal(out)
			if marshalErr != nil {
				t.Fatalf("取出的输出对象应能重新序列化: %v", marshalErr)
			}
			var round map[string]json.RawMessage
			if json.Unmarshal(b, &round) != nil {
				t.Fatalf("取出的输出对象应是合法 JSON: %s", b)
			}
		}
	})
}

// FuzzParseResponses：OpenAI Responses 的响应体解析对任意字节都不 panic；成功时结构齐。
func FuzzParseResponses(f *testing.F) {
	f.Add([]byte(`{"id":"r1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"你好"}]}],"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}`))
	f.Add([]byte(`{"id":"r2","status":"in_progress","output":[]}`))
	f.Add([]byte(`{"output":"不是数组"}`))
	f.Add([]byte(``))
	f.Add([]byte(`{`))
	f.Add([]byte(`null`))
	f.Fuzz(func(t *testing.T, body []byte) {
		resp, err := parseResponse(body)
		if err != nil {
			return
		}
		if resp == nil {
			t.Fatal("成功时结构不应为 nil")
		}
	})
}
