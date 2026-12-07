package tools

import (
	"encoding/json"
	"fmt"

	"github.com/V3teran/liusha/internal/httpreplay"
	"github.com/V3teran/liusha/internal/registry"
)

// 会作用到外部的工具（registry.Acting）各自说出一次调用要做的操作：审批规则按它匹配，「是不是
// 同一个操作」按它比。超时、标签、分页这类不改变「做了什么」的参数不计入操作。

// actingTools 是会作用到外部的工具：参数 schema 与不计入操作的参数。规则页与规则校验据它知道
// 能对哪些工具、哪些参数写规则。用哪个身份（identity）与会话头一样是会话材料、不计入操作：复现
// 配方不带身份（重放按凭证库注入会话），执行者发请求时指定了身份的，照原样复现的那一次也必须是
// 同一个操作（实测执行者以匿名身份登录、评估者照配方复现，因多了一个身份参数被当成另一个操作又问了一次人）。
var actingTools = []struct {
	name   string
	schema json.RawMessage
	omit   []string
}{
	{httpreplay.RequestTool, httpRequestSchema, []string{"timeout_seconds", "identity"}},
	{"command_run", runCommandSchema, []string{"timeout_seconds", "tag"}},
	{"browser_drive", browserDriveSchema, []string{"timeout_ms", "timeout_seconds", "identity"}},
	{"web_fetch", webFetchSchema, []string{"offset"}},
}

// OperationCatalog 返回会作用到外部的工具与它们操作的参数（审批规则只能写这些）。
func OperationCatalog() []registry.OperationSpec {
	out := make([]registry.OperationSpec, 0, len(actingTools))
	for _, t := range actingTools {
		spec, err := registry.ParamSpec(t.name, t.schema, t.omit...)
		if err != nil {
			panic(fmt.Sprintf("tools: %v", err)) // schema 是编译进程序的常量，测试保证可解析
		}
		out = append(out, spec)
	}
	return out
}

func omitted(tool string) []string {
	for _, t := range actingTools {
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

// Operations 实现 registry.Acting：取一个网页是一个操作（分段续读是同一个操作）。
func (t *webFetchTool) Operations(args json.RawMessage) ([]registry.Operation, error) {
	return paramOperations(t.Name(), args)
}

func paramOperations(tool string, args json.RawMessage) ([]registry.Operation, error) {
	op, err := registry.ParamOperation(tool, args, omitted(tool)...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", tool, err)
	}
	return []registry.Operation{op}, nil
}
