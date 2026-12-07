package tools

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/httprepro"
	"github.com/V3teran/liusha/internal/registry"
)

// 会作用到外部的工具都实现了 registry.Acting，工具目录与它们一一对应。
func TestActingToolsImplementActing(t *testing.T) {
	deps := Deps{StepToolTimeoutSeconds: 60, OutputWindowBytes: 65536}
	acting := []registry.Tool{
		newHTTPRequestTool(deps),
		newCommandRunTool(deps, time.Minute),
		newBrowserDriveTool(deps, time.Minute),
		newWebFetchTool(deps, time.Minute),
	}
	var names []string
	for _, tl := range acting {
		_, ok := tl.(registry.Acting)
		assert.True(t, ok, "%s 是会作用到外部的工具", tl.Name())
		names = append(names, tl.Name())
	}
	var catalog []string
	for _, s := range OperationCatalog() {
		catalog = append(catalog, s.Tool)
	}
	assert.ElementsMatch(t, names, catalog)

	_, ok := any(newSkillReadTool(nil, time.Second)).(registry.Acting)
	assert.False(t, ok, "只读工具不是会作用到外部的工具")
}

// 工具目录列出每个工具计入操作的参数：不改变「做了什么」的参数（超时、标签、分页）与会话材料
// （用哪个身份）不在其中；有固定取值的参数带着取值（规则里「是」只能从中选）。
func TestOperationCatalog(t *testing.T) {
	fields := map[string][]string{}
	specs := map[string]registry.OperationSpec{}
	for _, s := range OperationCatalog() {
		specs[s.Tool] = s
		for _, f := range s.Fields {
			fields[s.Tool] = append(fields[s.Tool], f.Name)
		}
	}
	assert.Equal(t, []string{"body", "headers", "method", "url"}, fields["http_request"])
	assert.Equal(t, []string{"command"}, fields["command_run"])
	assert.Equal(t, []string{"url"}, fields["web_fetch"])
	assert.NotContains(t, fields["browser_drive"], "timeout_ms")
	assert.NotContains(t, fields["browser_drive"], "identity")
	assert.Contains(t, fields["browser_drive"], "action")
	assert.Contains(t, fields["browser_drive"], "js")

	method, ok := specs["http_request"].Field("method")
	require.True(t, ok)
	assert.Equal(t, []string{"GET", "POST", "PUT", "DELETE", "PATCH", "HEAD", "OPTIONS"}, method.Values)
	action, ok := specs["browser_drive"].Field("action")
	require.True(t, ok)
	assert.Contains(t, action.Values, "eval")
	url, ok := specs["http_request"].Field("url")
	require.True(t, ok)
	assert.Empty(t, url.Values, "没有固定取值的参数不带取值")
	assert.NotEmpty(t, url.Description)
}

func TestHTTPRequestOperations(t *testing.T) {
	tool := newHTTPRequestTool(Deps{})
	ops := func(args string) []registry.Operation {
		t.Helper()
		got, err := tool.Operations(json.RawMessage(args))
		require.NoError(t, err)
		return got
	}

	got := ops(`{"url":" http://127.0.0.1/a?q=%2527x ","method":"post","headers":{"Cookie":"sid=1","Authorization":"Bearer x","X-B":" 2 ","Content-Type":"text/plain"},"body":"a=%20b","timeout_seconds":5}`)
	assert.Equal(t, []registry.Operation{{Tool: "http_request", Fields: map[string]string{
		"method":  "POST",
		"url":     "http://127.0.0.1/a?q='x",
		"headers": "content-type: text/plain\nx-b: 2",
		"body":    "a= b",
	}}}, got, "方法大写；网址与正文解开编码；会话头不计；请求头小写排序；超时不计")

	assert.Equal(t, []registry.Operation{{Tool: "http_request", Fields: map[string]string{
		"method": "GET", "url": "http://127.0.0.1/",
	}}}, ops(`{"url":"http://127.0.0.1/"}`), "缺省 GET；空的参数不出现")

	plain := ops(`{"url":"http://127.0.0.1/"}`)[0]
	for _, identity := range []string{`"admin"`, `""`, `null`} {
		assert.True(t, plain.Equal(ops(`{"url":"http://127.0.0.1/","identity":` + identity + `}`)[0]),
			"用哪个身份（%s）是会话材料，不计入操作", identity)
	}

	assert.True(t, ops(`{"url":"http://127.0.0.1/","headers":{"Cookie":"a=1"}}`)[0].Equal(
		ops(`{"url":"http://127.0.0.1/","headers":{"cookie":"a=2"},"timeout_seconds":9}`)[0]),
		"换了会话、换了超时还是同一个操作")

	_, err := tool.Operations(json.RawMessage(`[`))
	assert.Error(t, err)
}

// 执行者用发请求工具发出的请求，与复现配方里的同一个请求是同一个操作：人对其中一个的决定，
// 另一个也作数。执行者指定了身份（这里是匿名）也一样——配方不带身份，实测曾因此让评估者照原样
// 复现时又问了一次人。
func TestHTTPRequestAndRecipeSameOperation(t *testing.T) {
	call, err := newHTTPRequestTool(Deps{}).Operations(json.RawMessage(
		`{"url":"http://127.0.0.1/api/users/1","method":"delete","headers":{"Cookie":"sid=a","X-Csrf":"t"},"body":"confirm=1","identity":""}`))
	require.NoError(t, err)
	recipe, err := httprepro.NewReplayer().Operations(json.RawMessage(`{"kind":"http","recipe":{"request":
		{"method":"DELETE","url":"http://127.0.0.1/api/users/1","headers":{"Cookie":"sid=b","x-csrf":"t"},"body":"confirm=1"}},
		"assert":{"status_code":200}}`))
	require.NoError(t, err)
	require.Len(t, call, 1)
	require.Len(t, recipe, 1)
	assert.True(t, call[0].Equal(recipe[0]), "调用 %v 与配方 %v 应是同一个操作", call[0], recipe[0])
}

func TestParamToolOperations(t *testing.T) {
	deps := Deps{StepToolTimeoutSeconds: 60, OutputWindowBytes: 65536}
	cmd, err := newCommandRunTool(deps, time.Minute).Operations(json.RawMessage(`{"command":"id","timeout_seconds":5,"tag":"t"}`))
	require.NoError(t, err)
	assert.Equal(t, []registry.Operation{{Tool: "command_run", Fields: map[string]string{"command": "id"}}}, cmd)

	br, err := newBrowserDriveTool(deps, time.Minute).Operations(json.RawMessage(`{"action":"click","index":3,"timeout_ms":100}`))
	require.NoError(t, err)
	assert.Equal(t, []registry.Operation{{Tool: "browser_drive", Fields: map[string]string{"action": "click", "index": "3"}}}, br)

	wf, err := newWebFetchTool(deps, time.Minute).Operations(json.RawMessage(`{"url":"https://example.org/","offset":4000}`))
	require.NoError(t, err)
	assert.Equal(t, []registry.Operation{{Tool: "web_fetch", Fields: map[string]string{"url": "https://example.org/"}}}, wf,
		"分段续读是同一个操作")

	_, err = newCommandRunTool(deps, time.Minute).Operations(json.RawMessage(`"id"`))
	assert.Error(t, err, "参数不是对象")
}
