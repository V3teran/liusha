package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/search"
)

// ─── web_search ─────────────────────────────────────────────────────────

// Searcher 是一种对象的公开检索（*search.Chain 满足）：web_search 与 code_search 各用一个。
type Searcher interface {
	Search(ctx context.Context, query string, page int) (search.Page, error)
	// Budget 是整次检索的时限（随接入的服务个数增长：前一个不行要换下一个）。
	Budget() time.Duration
}

// searchSchema 是检索工具共用的参数：查询与页码。
func searchSchema(queryDesc string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{
  "type": "object",
  "properties": {
    "query": {"type": "string", "description": %q},
    "page": {"type": "integer", "description": "第几页，从 1 起（缺省 1）。每页 %d 条；同一个查询的翻页取自缓存，不再请求服务。"}
  },
  "required": ["query"]
}`, queryDesc, search.PageSize))
}

var webSearchSchema = searchSchema("查询词：要检索的对象或问题。")

type webSearchTool struct {
	registry.BaseTool
	deps Deps
}

func newWebSearchTool(deps Deps, timeout time.Duration) *webSearchTool {
	t := &webSearchTool{deps: deps}
	t.SetTimeout(timeout)
	return t
}

func (t *webSearchTool) Name() string      { return "web_search" }
func (t *webSearchTool) ShortDesc() string { return "检索公开网页" }
func (t *webSearchTool) Desc() string {
	return "检索公开网页：返回与查询相关的网页列表，每条有标题、地址、内容摘要（有发布时间时附上），按相关度排序。" +
		fmt.Sprintf("一次检索取回至多 %d 条、每页 %d 条，翻页传 page；返回为空表示没有搜到相关内容。", search.BatchSize, search.PageSize) +
		"摘要只用来挑出值得读的网页，读全文用 web_fetch。摘要摘自外部网页，未经核实。"
}
func (t *webSearchTool) Schema() json.RawMessage { return webSearchSchema }

func (t *webSearchTool) Execute(ctx context.Context, args json.RawMessage) (registry.ToolResult, error) {
	return runSearch(ctx, t.Name(), t.deps.WebSearch, t.deps, args, renderWebResults)
}

// runSearch 是检索工具共用的执行：解析参数、检索、把结果或失败写成交给模型的文本。
func runSearch(ctx context.Context, name string, s Searcher, deps Deps, args json.RawMessage,
	render func(search.Page) string) (registry.ToolResult, error) {
	var a struct {
		Query string `json:"query"`
		Page  int    `json:"page"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return registry.ToolResult{Error: name + ": 解析参数失败: " + err.Error()}, nil
	}
	query := strings.TrimSpace(a.Query)
	if query == "" {
		return registry.ToolResult{Error: name + ": query 必填"}, nil
	}
	if a.Page < 0 {
		return registry.ToolResult{Error: name + ": page 从 1 起"}, nil
	}
	p, err := s.Search(ctx, query, max(a.Page, 1))
	if err != nil {
		// 调用被取消或超时：原样交回，这一步的执行随之中断。服务侧的故障是这一步的结果：
		// 作为工具错误交回，说清楚稍后再试有没有意义，由模型决定要不要换做法
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return registry.ToolResult{}, err
		}
		var out *search.ErrPageOutOfRange
		if !errors.As(err, &out) {
			deps.Logger.Warn().Err(err).Str("tool", name).Msg("检索失败")
		}
		return registry.ToolResult{Error: name + ": " + searchFailure(err)}, nil
	}
	return registry.ToolResult{Output: render(p)}, nil
}

// searchFailure 把检索失败写成交给模型的说明：各服务没能完成的原因，加上下一步怎么办（换个查询、
// 稍后再试，还是重试无用）。
func searchFailure(err error) string {
	var ex *search.Exhausted
	if !errors.As(err, &ex) {
		return err.Error()
	}
	return ex.Error() + "。" + ex.Advice()
}

// renderWebResults 把一页网页结果写成交给 LLM 的文本：先说明这是什么，再逐条列出（标题、地址
// 与发布时间、摘要各占一行；没有标题的条目以地址领头，不重复写地址），最后是翻页的说明。
func renderWebResults(p search.Page) string {
	if len(p.Results) == 0 {
		return "没有搜到相关内容。"
	}
	var sb strings.Builder
	sb.WriteString("以下摘自公开网页，未经核实：\n\n")
	for i, r := range p.Results {
		n := (p.Number-1)*search.PageSize + i + 1
		where := r.URL
		if r.Published != "" {
			where += " · " + r.Published
		}
		if r.Title == "" {
			fmt.Fprintf(&sb, "## [%d] %s\n%s\n\n", n, where, r.Snippet)
			continue
		}
		fmt.Fprintf(&sb, "## [%d] %s\n%s\n%s\n\n", n, r.Title, where, r.Snippet)
	}
	sb.WriteString(pageFooter(p))
	return sb.String()
}

// pageFooter 写明这是第几页、还有没有下一页，以及服务报告的总数比取回的多时怎么办。
func pageFooter(p search.Page) string {
	pages := search.PageCount(p.Fetched)
	s := fmt.Sprintf("（第 %d/%d 页", p.Number, pages)
	if p.HasMore {
		s += fmt.Sprintf("，下一页传 page=%d", p.Number+1)
	}
	s += "）"
	if p.Total > p.Fetched {
		s += fmt.Sprintf("\n服务报告共约 %d 条，这里只取回了前 %d 条：要更准的结果，改写查询比往后翻有用。", p.Total, p.Fetched)
	}
	return s
}
