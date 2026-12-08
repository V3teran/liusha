package tools

import (
	"encoding/json"
	"fmt"

	"github.com/V3teran/liusha/internal/httpreplay"
	"github.com/V3teran/liusha/internal/registry"
)

// 工具的一次调用整理成操作：审批规则按它匹配，「是不是同一个操作」按它比。会作用到外部的工具
// （registry.Acting）各自说出操作，超时、标签、分页这类不改变「做了什么」的参数不计入；其余工具
// 的操作是参数原样（审批的门按 registry.ParamOperation 整理）。

// catalogTools 是本包的全部工具（执行者与评估者能调用的工具，审批规则能写的也是这些）：参数
// schema 与不计入操作的参数，按规则页下拉框的先后排（要先问人的几乎都是命令，排第一）。规则页与
// 规则校验据它知道能对哪些工具、哪些参数写规则。用哪个身份（identity）与会话头一样是会话材料、
// 不计入操作：复现配方不带身份（重放按凭证库注入会话），执行者发请求时指定了身份的，照原样复现的
// 那一次也必须是同一个操作（实测执行者以匿名身份登录、评估者照配方复现，因多了一个身份参数被当成
// 另一个操作又问了一次人）。
var catalogTools = []struct {
	name   string
	schema json.RawMessage
	omit   []string
}{
	{"command_run", runCommandSchema, []string{"timeout_seconds", "tag"}},
	{httpreplay.RequestTool, httpRequestSchema, []string{"timeout_seconds", "identity"}},
	{BrowserDrive, browserDriveSchema, []string{"timeout_ms", "timeout_seconds", "identity"}},
	{"web_fetch", webFetchSchema, []string{"offset", "limit", "query"}},
	{"web_search", webSearchSchema, []string{"page"}},
	{CodeSearch, codeSearchSchema, []string{"page"}},
	{"credential_read", readCredentialsSchema, nil},
	{"credential_write", writeCredentialSchema, nil},
	{"traffic_list", listTrafficSchema, nil},
	{"traffic_view", viewTrafficSchema, nil},
	{InvocationRead, invocationReadSchema, []string{"offset", "limit", "query"}},
	{"skill_read", readSkillSchema, nil},
	{"corpus_search", searchCorpusSchema, nil},
}

// OperationCatalog 返回审批规则能写的工具与它们操作的参数。
func OperationCatalog() []registry.OperationSpec {
	out := make([]registry.OperationSpec, 0, len(catalogTools))
	for _, t := range catalogTools {
		spec, err := registry.ParamSpec(t.name, t.schema, t.omit...)
		if err != nil {
			panic(fmt.Sprintf("tools: %v", err)) // schema 是编译进程序的常量，测试保证可解析
		}
		out = append(out, spec)
	}
	return out
}

func omitted(tool string) []string {
	for _, t := range catalogTools {
		if t.name == tool {
			return t.omit
		}
	}
	return nil
}

// Operations 实现 registry.Acting：一次请求是一个操作，按 HTTP 请求的统一写法整理（见
// httpreplay.OperationFields）——与复现配方里同一个请求是同一个操作。
func (t *httpRequestTool) Operations(args json.RawMessage) ([]registry.Operation, error) {
	var a httpRequestArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return nil, fmt.Errorf("http_request: 解析参数失败: %w", err)
	}
	fields := httpreplay.OperationFields(a.Method, a.URL, a.Headers, a.Body)
	return []registry.Operation{{Tool: httpreplay.RequestTool, Fields: fields}}, nil
}

// Operations 实现 registry.Acting：一条命令是一个操作。
func (t *commandRunTool) Operations(args json.RawMessage) ([]registry.Operation, error) {
	return paramOperations(t.Name(), args)
}

// Operations 实现 registry.Acting：一个浏览器动作是一个操作。
func (t *browserDriveTool) Operations(args json.RawMessage) ([]registry.Operation, error) {
	return paramOperations(t.Name(), args)
}

// Operations 实现 registry.Acting：取一个网页是一个操作（分段续读、在页里找词是同一个操作）。
func (t *webFetchTool) Operations(args json.RawMessage) ([]registry.Operation, error) {
	return paramOperations(t.Name(), args)
}

// Operations 实现 registry.Acting：向搜索服务发一次查询是一个操作（翻页是同一个操作）。
func (t *webSearchTool) Operations(args json.RawMessage) ([]registry.Operation, error) {
	return paramOperations(t.Name(), args)
}

// Operations 实现 registry.Acting：向代码托管平台发一次查询是一个操作（翻页是同一个操作）。
func (t *codeSearchTool) Operations(args json.RawMessage) ([]registry.Operation, error) {
	return paramOperations(t.Name(), args)
}

func paramOperations(tool string, args json.RawMessage) ([]registry.Operation, error) {
	op, err := registry.ParamOperation(tool, args, omitted(tool)...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", tool, err)
	}
	return []registry.Operation{op}, nil
}
