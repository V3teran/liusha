package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/V3teran/liusha/internal/corpus"
	"github.com/V3teran/liusha/internal/registry"
)

// ─── corpus_search ───────────────────────────────────────────────────────────

var searchCorpusSchema = json.RawMessage(fmt.Sprintf(`{
  "type": "object",
  "properties": {
    "query": {"type": "string", "description": "用一句话描述当前遇到的情境或要解决的问题（如「某接口返回的数据是编码过的，应该怎么处理」），不要罗列关键词：相关度按句子的语义判定，关键词串会让相关与无关的条目难以区分。"},
    "top_k": {"type": "integer", "description": "最多返回条数，默认 %d，最多 %d。"}
  },
  "required": ["query"]
}`, corpus.DefaultLimit, corpus.MaxLimit))

type corpusSearchTool struct {
	registry.BaseTool
	deps Deps
}

func newCorpusSearchTool(deps Deps, timeout time.Duration) *corpusSearchTool {
	t := &corpusSearchTool{deps: deps}
	t.SetTimeout(timeout)
	return t
}

func (t *corpusSearchTool) Name() string      { return "corpus_search" }
func (t *corpusSearchTool) ShortDesc() string { return "检索跨任务长期知识库" }
func (t *corpusSearchTool) Desc() string {
	return "检索跨任务长期知识库：以往任务沉淀与人工编写的方法、经验与教训，范围是本任务场景下的知识与通用知识。" +
		"结果已按与查询的相关度过滤，至多返回 top_k 条；返回为空表示知识库里没有与查询相关的条目。" +
		"每条带一个永久编号（K…，引用它即可）、来源（任务沉淀或人工编写）、印证过它的任务数，以及被采用过多少次、其中做成与没做成各多少。"
}
func (t *corpusSearchTool) Schema() json.RawMessage { return searchCorpusSchema }

func (t *corpusSearchTool) Execute(ctx context.Context, args json.RawMessage) (registry.ToolResult, error) {
	var a struct {
		Query string `json:"query"`
		TopK  int    `json:"top_k"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return registry.ToolResult{Error: "corpus_search: 解析参数失败: " + err.Error()}, nil
	}
	if strings.TrimSpace(a.Query) == "" {
		return registry.ToolResult{Error: "corpus_search: query 必填"}, nil
	}
	res, err := t.deps.Corpus.Search(ctx, corpus.Query{Text: a.Query, Scope: t.deps.CorpusScope, Limit: a.TopK})
	if err != nil {
		if errors.Is(err, corpus.ErrInvalid) {
			return registry.ToolResult{Error: "corpus_search: " + err.Error()}, nil
		}
		t.deps.Logger.Warn().Err(err).Msg("知识库检索失败")
		return registry.ToolResult{Error: "corpus_search: 知识库检索失败"}, nil
	}
	output := renderSearchResult(res)
	corpus.ReportSearchHits(ctx, res.Hits)
	return registry.ToolResult{Output: output}, nil
}

// renderSearchResult 把检索结果写成交给 LLM 的文本：先写检索方式，再逐条列出。
func renderSearchResult(res corpus.Result) string {
	var sb strings.Builder
	sb.WriteString("检索方式：")
	switch {
	case res.Fallback != "":
		sb.WriteString("字面匹配（语义检索暂不可用）")
	case res.Mode == corpus.ModeSemantic:
		sb.WriteString("语义相关度")
	default:
		sb.WriteString("字面匹配")
	}
	sb.WriteString("\n\n")
	if len(res.Hits) == 0 {
		sb.WriteString("未找到相关知识条目。")
		return sb.String()
	}
	for _, h := range res.Hits {
		fmt.Fprintf(&sb, "## [%s] %s\n%s\n%s\n\n", h.Entry.Code(), h.Entry.Title, provenance(h.Entry), h.Entry.Content)
	}
	return strings.TrimRight(sb.String(), "\n")
}

// provenance 是一条知识的来历行：谁写的、多少任务印证过、被采用过多少次（做成与没做成各多少）。
// 采用的次数只数已了结的——照着它做的动作做没做成，是这条知识有没有用的直接证据。
func provenance(e corpus.Entry) string {
	src := "任务沉淀"
	if e.Source == corpus.SourceExpert {
		src = "人工编写"
	}
	line := "来源：" + src
	if e.Confirmations > 0 {
		line += fmt.Sprintf("，%d 个任务印证", e.Confirmations)
	}
	if n := e.Adoptions.Succeeded + e.Adoptions.Failed; n > 0 {
		line += fmt.Sprintf("；采用 %d 次：做成 %d、没做成 %d", n, e.Adoptions.Succeeded, e.Adoptions.Failed)
	}
	return line
}
