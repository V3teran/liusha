package approval

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
)

// 同一次调用：工具名相同，参数按 JSON 的意思相同——键的先后与空白不算差别，数值 7 与 7.0 是
// 同一个值；参数不是合法 JSON 时按原文比。
func TestCall_Equal(t *testing.T) {
	call := func(tool, args string) *Call {
		return &Call{Tool: tool, Arguments: json.RawMessage(args)}
	}
	c := call("http_request", `{"url":"http://127.0.0.1/","method":"POST","n":7,"h":{"a":2,"b":1}}`)
	for name, same := range map[string]*Call{
		"原文相同":      call("http_request", `{"url":"http://127.0.0.1/","method":"POST","n":7,"h":{"a":2,"b":1}}`),
		"键的先后不同":    call("http_request", `{"method":"POST","url":"http://127.0.0.1/","n":7,"h":{"a":2,"b":1}}`),
		"嵌套里键序不同":   call("http_request", `{"h":{"b":1,"a":2},"n":7,"method":"POST","url":"http://127.0.0.1/"}`),
		"空白与数值写法不同": call("http_request", `{ "url" : "http://127.0.0.1/" , "method" : "POST" , "n" : 7.0 , "h" : { "a" : 2 , "b" : 1 } }`),
	} {
		assert.Truef(t, c.Equal(same), "%s：是同一次调用", name)
	}
	for name, diff := range map[string]*Call{
		"工具不同":    call("command_run", `{"url":"http://127.0.0.1/","method":"POST","n":7,"h":{"a":2,"b":1}}`),
		"参数多了一项":  call("http_request", `{"url":"http://127.0.0.1/","method":"POST","n":7,"h":{"a":2,"b":1},"x":1}`),
		"数值不同":    call("http_request", `{"url":"http://127.0.0.1/","method":"POST","n":70,"h":{"a":2,"b":1}}`),
		"嵌套里的值不同": call("http_request", `{"url":"http://127.0.0.1/","method":"POST","n":7,"h":{"a":2,"b":2}}`),
		"其中一个为空":  nil,
	} {
		assert.Falsef(t, c.Equal(diff), "%s：不是同一次调用", name)
	}
	assert.True(t, call("t", `{`).Equal(call("t", `{`)), "参数不是合法 JSON 时按原文比")
	assert.False(t, call("t", `{`).Equal(call("t", `}`)))
}
