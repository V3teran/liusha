package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/search"
)

// ─── code_search ────────────────────────────────────────────────────────

// CodeSearch 是代码检索工具的名称：可用性取决于有没有接入代码检索的服务。
const CodeSearch = "code_search"

var codeSearchSchema = searchSchema("代码里会出现的内容：标识符、函数调用、字符串（如 getRuntime().exec），" +
	"可加限定 language:java、filename:pom.xml、extension:py、repo:owner/name、path:src。只写项目或产品名会命中大量无关文件。")

type codeSearchTool struct {
	registry.BaseTool
	deps Deps
}

func newCodeSearchTool(deps Deps, timeout time.Duration) *codeSearchTool {
	t := &codeSearchTool{deps: deps}
	t.SetTimeout(timeout)
	return t
}

func (t *codeSearchTool) Name() string      { return CodeSearch }
func (t *codeSearchTool) ShortDesc() string { return "检索代码托管平台上的公开代码" }
func (t *codeSearchTool) Desc() string {
	return "检索代码托管平台（GitHub）上的公开代码：按文件内容匹配，返回仓库、文件路径、命中的代码片段与文件的原文地址。" +
		fmt.Sprintf("一次检索取回至多 %d 个文件、每页 %d 个，翻页传 page。", search.BatchSize, search.PageSize) +
		"要找的是某种写法、某个调用在哪些代码里出现时用它；找项目、文章、文档用 web_search。" +
		"读文件全文把原文地址交给 web_fetch。代码摘自公开仓库，未经核实。"
}
func (t *codeSearchTool) Schema() json.RawMessage { return codeSearchSchema }

func (t *codeSearchTool) Execute(ctx context.Context, args json.RawMessage) (registry.ToolResult, error) {
	return runSearch(ctx, t.Name(), t.deps.CodeSearch, t.deps, args, renderCodeResults)
}

// renderCodeResults 把一页代码检索结果写成交给 LLM 的文本：每个文件一节——「仓库 · 路径」、平台上
// 的页面与原文地址、命中的片段（代码块里，保留换行）。
func renderCodeResults(p search.Page) string {
	if len(p.Results) == 0 {
		return "没有搜到匹配的代码。"
	}
	var sb strings.Builder
	sb.WriteString("以下摘自公开代码仓库，未经核实：\n\n")
	for i, r := range p.Results {
		n := (p.Number-1)*search.PageSize + i + 1
		fmt.Fprintf(&sb, "## [%d] %s\n页面：%s\n", n, r.Title, r.URL)
		if r.Raw != "" {
			fmt.Fprintf(&sb, "原文：%s\n", r.Raw)
		}
		if r.Snippet != "" {
			fence := "```"
			for strings.Contains(r.Snippet, fence) {
				fence += "`"
			}
			fmt.Fprintf(&sb, "%s\n%s\n%s\n", fence, r.Snippet, fence)
		}
		sb.WriteString("\n")
	}
	sb.WriteString(pageFooter(p))
	return sb.String()
}
