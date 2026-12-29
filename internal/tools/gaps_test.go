package tools

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/corpus"
	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/search"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/traffic"
)

// 工具目录的自述齐备：每个出厂工具的名字、简述、说明与参数模式都非空、模式是合法 JSON、
// 名字唯一（给模型看的工具目录由它们拼成）。
func TestToolCatalog_SelfDescriptionIsComplete(t *testing.T) {
	deps := Deps{
		Egress:     http.DefaultClient,
		Tasks:      &task.Store{},
		Corpus:     &corpus.Service{},
		ProxyStore: &traffic.ProxyStore{},
		AgentStore: &traffic.AgentStore{},
	}
	all := BuildTools(deps, []string{"*"})
	require.NotEmpty(t, all)

	seen := map[string]bool{}
	for _, tl := range all {
		name := tl.Name()
		require.NotEmpty(t, name)
		require.False(t, seen[name], "工具名唯一：%s", name)
		seen[name] = true
		assert.NotEmpty(t, tl.ShortDesc(), "%s 的简述为空", name)
		assert.NotEmpty(t, tl.Desc(), "%s 的说明为空", name)
		var schema map[string]any
		require.NoError(t, json.Unmarshal(tl.Schema(), &schema), "%s 的参数模式不是合法 JSON", name)
		assert.NotEmpty(t, schema, "%s 的参数模式为空", name)
	}
}

// browser_drive 的参数按子命令拼 argv：坐标、序号、滚动、按键、等待与求值各按约定补缺省，
// 缺必填参数的给出怎么补的说明（引号风格随 shellJoin）。
func TestBrowserDriveArgs_BuildArgParts(t *testing.T) {
	intPtr := func(v int) *int { return &v }
	cases := []struct {
		name string
		args browserCmdArgs
		want string
		err  string
	}{
		{"open 缺 url", browserCmdArgs{Action: "open"}, "", "open 需要 url"},
		{"open 带 url", browserCmdArgs{Action: "open", URL: "http://t/a b"}, `'http://t/a b'`, ""},
		{"state 无参数", browserCmdArgs{Action: "state"}, "", ""},
		{"back 无参数", browserCmdArgs{Action: "back"}, "", ""},
		{"screenshot 无参数", browserCmdArgs{Action: "screenshot"}, "", ""},
		{"click 用坐标", browserCmdArgs{Action: "click", X: intPtr(10), Y: intPtr(20)}, `'10' '20'`, ""},
		{"click 用序号", browserCmdArgs{Action: "click", Index: intPtr(3)}, `'3'`, ""},
		{"click 两者都没有", browserCmdArgs{Action: "click"}, "", "click 需要 index（或 x+y 坐标）"},
		{"input 缺文本", browserCmdArgs{Action: "input", Index: intPtr(1)}, "", "input 需要 index 和 text"},
		{"input 齐全", browserCmdArgs{Action: "input", Index: intPtr(1), Text: "用户名"}, `'1' '用户名'`, ""},
		{"select 同 input", browserCmdArgs{Action: "select", Index: intPtr(2), Text: "选项"}, `'2' '选项'`, ""},
		{"type 缺文本", browserCmdArgs{Action: "type"}, "", "type 需要 text"},
		{"type 齐全", browserCmdArgs{Action: "type", Text: "hello world"}, `'hello world'`, ""},
		{"hover 缺序号", browserCmdArgs{Action: "hover"}, "", "hover 需要 index"},
		{"dblclick 齐全", browserCmdArgs{Action: "dblclick", Index: intPtr(4)}, `'4'`, ""},
		{"rightclick 齐全", browserCmdArgs{Action: "rightclick", Index: intPtr(5)}, `'5'`, ""},
		{"scroll 缺省向下", browserCmdArgs{Action: "scroll"}, `'down'`, ""},
		{"scroll 带方向与格数", browserCmdArgs{Action: "scroll", Direction: "up", Amount: intPtr(3)}, `'up' '3'`, ""},
		{"keys 缺按键", browserCmdArgs{Action: "keys"}, "", "keys 需要 keys（如 Enter）"},
		{"keys 齐全", browserCmdArgs{Action: "keys", Keys: "Enter"}, `'Enter'`, ""},
		{"wait 缺条件", browserCmdArgs{Action: "wait"}, "", "wait 需要 text（selector 或 text 条件值）"},
		{"wait 缺省按文本等 5 秒", browserCmdArgs{Action: "wait", Text: "登录成功"}, `'text' '登录成功' '--timeout-ms' '5000'`, ""},
		{"wait 带 selector 与时限", browserCmdArgs{Action: "wait", By: "selector", Text: "#ok", TimeoutMs: 800}, `'selector' '#ok' '--timeout-ms' '800'`, ""},
		{"eval 缺表达式", browserCmdArgs{Action: "eval"}, "", "eval 需要 js 表达式"},
		{"eval 齐全", browserCmdArgs{Action: "eval", JS: "1+1"}, `'1+1'`, ""},
		{"get 缺省取 html", browserCmdArgs{Action: "get"}, `'html'`, ""},
		{"get 指定 title", browserCmdArgs{Action: "get", Get: "title"}, `'title'`, ""},
		{"未知子命令", browserCmdArgs{Action: "fly"}, "", "未知 action fly"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, errMsg := tc.args.buildArgParts()
			assert.Equal(t, tc.want, got)
			if tc.err == "" {
				assert.Empty(t, errMsg)
			} else {
				assert.Contains(t, errMsg, tc.err)
			}
		})
	}
}

// corpus_search 的入参护栏与结果渲染：参数不是 JSON、检索词空白都给可改写的报错；
// 三种检索方式（语义、字面、语义故障退回字面）各自如实标注。
func TestCorpusSearch_GuardsAndRenderings(t *testing.T) {
	deps := Deps{Corpus: &corpus.Service{}}
	tool := BuildTools(deps, []string{"corpus_search"})[0]

	res, err := tool.Execute(t.Context(), []byte(`{坏`))
	require.NoError(t, err)
	assert.Contains(t, res.Error, "解析参数失败")

	res, err = tool.Execute(t.Context(), []byte(`{"query":"  "}`))
	require.NoError(t, err)
	assert.Contains(t, res.Error, "query 必填")

	assert.Contains(t, renderSearchResult(corpus.Result{Mode: corpus.ModeSemantic}), "语义相关度")
	assert.Contains(t, renderSearchResult(corpus.Result{Mode: corpus.ModeLexical}), "字面匹配")
	assert.Contains(t, renderSearchResult(corpus.Result{Mode: corpus.ModeLexical, Fallback: "向量服务不可用"}), "语义检索暂不可用")
}

// 浏览器命令的参数校验与输出格式：没有 action 给出全部可选动作；stderr 拼在 stdout 后、
// 超时与退出码如实标注。
func TestBrowserHelpers_ValidationAndFormatting(t *testing.T) {
	tool := &browserDriveTool{}
	_, err := tool.buildBrowserCommand(t.Context(), &browserCmdArgs{Action: "fly"})
	require.ErrorContains(t, err, "未知 action")

	out := formatBrowserOutput(sandbox.ExecResult{Stdout: "主输出", Stderr: "错误输出"}, 30)
	assert.Contains(t, out, "主输出")
	assert.Contains(t, out, "--- stderr ---")
	assert.Contains(t, out, "错误输出")
	assert.Contains(t, out, "[exit_code: 0]")

	out = formatBrowserOutput(sandbox.ExecResult{Stdout: "部分输出", TimedOut: true, ExitCode: 124}, 30)
	assert.Contains(t, out, "[超时: 30s]")
	assert.Contains(t, out, "[exit_code: 124]")
}

// 代码检索工具装配在 deps 带检索服务时才进目录；装配后自述与渲染齐备。
func TestCodeSearch_CataloguedWhenConfigured(t *testing.T) {
	deps := Deps{Egress: http.DefaultClient, Tasks: &task.Store{}, Corpus: &corpus.Service{},
		ProxyStore: &traffic.ProxyStore{}, AgentStore: &traffic.AgentStore{}, CodeSearch: &fakeSearcher{}}
	tool := BuildTools(deps, []string{CodeSearch})
	require.Len(t, tool, 1, "配置了检索服务才有代码检索工具")
	assert.NotEmpty(t, tool[0].ShortDesc())
	assert.Contains(t, tool[0].Desc(), "GitHub")
	require.NoError(t, json.Unmarshal(tool[0].Schema(), &map[string]any{}))
	assert.Contains(t, renderCodeResults(search.Page{}), "没有搜到匹配的代码", "空结果如实说明")
}
