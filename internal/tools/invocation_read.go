package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/toolinvocation"
)

// ─── invocation_read ───────────────────────────────────────────────────

// InvocationRead 是读工具调用记录的工具的名称。cognition 在工具结果末尾引用它，两边由测试守住一致。
const InvocationRead = "invocation_read"

// InvocationReader 是工具调用记录的读取面（*toolinvocation.Store 满足）。
type InvocationReader interface {
	// Read 取一次调用的输出的一段；调用不存在或不属于本任务时返回 toolinvocation.ErrNotFound。
	Read(ctx context.Context, taskID string, id int64, offset, limit int) (toolinvocation.OutputSlice, error)
	// Search 在一次调用的完整输出里找一个词。
	Search(ctx context.Context, taskID string, id int64, query string, maxHits int) (toolinvocation.OutputSearch, error)
	// ListByTool 按工具名列出本任务的调用，最近的在前。
	ListByTool(ctx context.Context, taskID, tool string, limit int) ([]toolinvocation.Summary, error)
}

var invocationReadSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "id": {"type": "integer", "description": "工具调用的编号。填了就读这一次调用的完整输出；不填则列出调用，用来找编号。"},
    "tool": {"type": "string", "description": "列出调用时只看这个工具（如 web_fetch）；不填则列全部工具的。"},
    "query": {"type": "string", "description": "在这一次调用的完整输出里找一个词（不分大小写），列出每处的位置与前后文。输出长时先用它定位。"},
    "offset": {"type": "integer", "description": "从完整输出的第几个字读起（从 0 起）。"},
    "limit": {"type": "integer", "description": "这一段至多多少个字；不填按默认。"}
  }
}`)

type invocationReadTool struct {
	registry.BaseTool
	deps Deps
}

func newInvocationReadTool(deps Deps, timeout time.Duration) *invocationReadTool {
	t := &invocationReadTool{deps: deps}
	t.SetTimeout(timeout)
	return t
}

func (t *invocationReadTool) Name() string { return InvocationRead }
func (t *invocationReadTool) ShortDesc() string {
	return "读某一次工具调用的完整输出"
}
func (t *invocationReadTool) Desc() string {
	return "读本任务里某一次工具调用的完整输出——别的智能体已经取回的资料（如一整个网页）在这里读，不必重新去取，也不访问外部网络。" +
		"工具结果末尾写着「是第 N 次调用」时，把 N 填进 id。" +
		"输出长时不带 offset 只给开头的预览：用 query 在全文里找一个词定位，再按 offset、limit 读那一段。" +
		"不知道编号时不填 id，列出本任务的调用来找（tool 填 web_fetch 即本任务取回过哪些网页）；取回一个网页之前可以先这样查。"
}
func (t *invocationReadTool) Schema() json.RawMessage { return invocationReadSchema }

func (t *invocationReadTool) Execute(ctx context.Context, args json.RawMessage) (registry.ToolResult, error) {
	var a struct {
		ID     *int64 `json:"id"`
		Tool   string `json:"tool"`
		Query  string `json:"query"`
		Offset int    `json:"offset"`
		Limit  int    `json:"limit"`
	}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &a); err != nil {
			return registry.ToolResult{Error: InvocationRead + ": 解析参数失败: " + err.Error()}, nil
		}
	}
	if t.deps.Invocations == nil {
		return registry.ToolResult{Error: InvocationRead + ": 工具调用记录未装配"}, nil
	}
	if a.ID == nil {
		return t.list(ctx, a.Tool)
	}
	if a.Offset < 0 || a.Limit < 0 {
		return registry.ToolResult{Error: InvocationRead + ": offset 与 limit 不能为负"}, nil
	}
	if *a.ID <= 0 {
		return registry.ToolResult{Error: InvocationRead + ": id 从 1 起"}, nil
	}
	if query := strings.TrimSpace(a.Query); query != "" {
		return t.search(ctx, *a.ID, query)
	}
	preview := a.Offset == 0 && a.Limit == 0
	// 存储按字符切段。一次读多少按字节算（与 web_fetch 分段同一个口径）：至多取 budget 个字——一个字
	// 至少一个字节，取这么多总够填满字节预算，再按字节截（见下）。
	budget := chunkBudget(t.deps.OutputWindowBytes)
	limit := budget
	if preview {
		limit = invocationPreviewChars
	}
	if a.Limit > 0 && a.Limit < limit {
		limit = a.Limit
	}
	slice, err := t.deps.Invocations.Read(ctx, t.deps.TaskID, *a.ID, a.Offset, limit)
	if err != nil {
		if isInvocationNotFound(err) {
			return registry.ToolResult{Error: fmt.Sprintf("%s: 没有编号为 %d 的工具调用", InvocationRead, *a.ID)}, nil
		}
		return registry.ToolResult{}, fmt.Errorf("读取工具调用 %d: %w", *a.ID, err)
	}
	if slice.Total == 0 {
		return registry.ToolResult{Output: fmt.Sprintf("%s没有留下输出。", callLabel(*a.ID, slice.Tool, slice.ArgsBrief))}, nil
	}
	if a.Offset > 0 && a.Offset >= slice.Total {
		return registry.ToolResult{Error: fmt.Sprintf("%s: offset %d 超出完整输出（共 %d 字）", InvocationRead, a.Offset, slice.Total)}, nil
	}
	text, end := slice.Text, slice.End
	if !preview && len(text) > budget {
		// 英文一个字一个字节、中文三个：按字数限会让英文一段只有中文一段的三分之一。按字节截在字符
		// 边界上，这段的终点改到留下的最后一个字之后。
		text = cutOnRuneBoundary(text, budget)
		end = slice.Offset + utf8.RuneCountInString(text)
	}
	// 从头读到尾就是全文，不分段。
	if slice.Offset == 0 && end >= slice.Total {
		return registry.ToolResult{Output: renderInvocationSlice(*a.ID, slice, text, 0, slice.Total)}, nil
	}
	// 没说从哪读起时只给开头的预览与读法——一上来读一段，多半不是要找的地方。
	if preview {
		return registry.ToolResult{Output: renderInvocationPreview(*a.ID, slice)}, nil
	}
	return registry.ToolResult{Output: renderInvocationSlice(*a.ID, slice, text, slice.Offset, end)}, nil
}

// list 列出本任务的工具调用，用来找编号。
func (t *invocationReadTool) list(ctx context.Context, tool string) (registry.ToolResult, error) {
	tool = strings.TrimSpace(tool)
	calls, err := t.deps.Invocations.ListByTool(ctx, t.deps.TaskID, tool, invocationListLimit)
	if err != nil {
		return registry.ToolResult{}, fmt.Errorf("列出工具调用: %w", err)
	}
	if len(calls) == 0 {
		if tool != "" {
			return registry.ToolResult{Output: "本任务还没有 " + tool + " 的调用。"}, nil
		}
		return registry.ToolResult{Output: "本任务还没有工具调用。"}, nil
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "本任务的工具调用（最近的在前，至多 %d 条）。每行：编号、工具、调用方、输出共多少字、参数：\n", invocationListLimit)
	for _, c := range calls {
		fmt.Fprintf(&sb, "- 第 %d 次：%s（%s，%d 字）%s\n", c.ID, c.Tool, c.Role, c.OutputChars, c.ArgsBrief)
	}
	return registry.ToolResult{Output: sb.String()}, nil
}

// search 在一次调用的完整输出里找一个词。
func (t *invocationReadTool) search(ctx context.Context, id int64, query string) (registry.ToolResult, error) {
	if utf8.RuneCountInString(query) > invocationQueryMaxRunes {
		return registry.ToolResult{Error: fmt.Sprintf("%s: query 至多 %d 个字", InvocationRead, invocationQueryMaxRunes)}, nil
	}
	found, err := t.deps.Invocations.Search(ctx, t.deps.TaskID, id, query, toolinvocation.SearchMaxHits)
	if err != nil {
		if isInvocationNotFound(err) {
			return registry.ToolResult{Error: fmt.Sprintf("%s: 没有编号为 %d 的工具调用", InvocationRead, id)}, nil
		}
		return registry.ToolResult{}, fmt.Errorf("在工具调用 %d 的输出里找 %q: %w", id, query, err)
	}
	return registry.ToolResult{Output: renderInvocationSearch(id, found, query)}, nil
}

// callLabel 写出一次调用的标识：编号、工具、参数摘要——读到内容就知道它出自哪次调用、哪个对象。
func callLabel(id int64, tool, argsBrief string) string {
	if argsBrief == "" {
		return fmt.Sprintf("第 %d 次调用（%s）", id, tool)
	}
	return fmt.Sprintf("第 %d 次调用（%s，%s）", id, tool, argsBrief)
}

// renderInvocationSlice 写出一段输出：它来自哪次调用、全文多长、这是哪一段、怎么续读。
func renderInvocationSlice(id int64, s toolinvocation.OutputSlice, text string, offset, end int) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s的输出，全文 %d 字", callLabel(id, s.Tool, s.ArgsBrief), s.Total)
	if s.Truncated {
		sb.WriteString("（超出留存上限，末尾一部分没有留下）")
	}
	if offset > 0 || end < s.Total {
		fmt.Fprintf(&sb, "，本段 %d–%d", offset, end)
	}
	sb.WriteString("：\n\n")
	sb.WriteString(text)
	if end < s.Total {
		fmt.Fprintf(&sb, "\n\n（未读完：续读传 offset=%d）", end)
	}
	return sb.String()
}

// renderInvocationPreview 是长输出在没说从哪读起时给出的：开头的预览、全文多长、怎么定位与读段。
func renderInvocationPreview(id int64, s toolinvocation.OutputSlice) string {
	head := utf8.RuneCountInString(s.Text)
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s的输出共 %d 字，这是开头的 %d 字：\n\n", callLabel(id, s.Tool, s.ArgsBrief), s.Total, head)
	sb.WriteString(s.Text)
	fmt.Fprintf(&sb, "\n\n（未读完。要在全文里找内容：传 query。要读某一段：传 offset 与 limit；接着开头读传 offset=%d）", head)
	return sb.String()
}

// renderInvocationSearch 写出搜索结果：全文多长、找到几处、每处的位置与前后文、怎么接着读。
func renderInvocationSearch(id int64, q toolinvocation.OutputSearch, query string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s的输出共 %d 字", callLabel(id, q.Tool, q.ArgsBrief), q.Total)
	if q.Truncated {
		sb.WriteString("（超出留存上限，末尾一部分没有留下）")
	}
	if len(q.Hits) == 0 {
		fmt.Fprintf(&sb, "，其中找不到「%s」——换个词再找，或不带 query 先读开头。\n", query)
		return sb.String()
	}
	fmt.Fprintf(&sb, "，其中「%s」出现在 %d 处", query, len(q.Hits))
	if q.More {
		fmt.Fprintf(&sb, "以上，这里只列出前 %d 处——要更准，换更具体的词", len(q.Hits))
	}
	sb.WriteString("。各处的位置（全文的第几个字）与前后文：\n")
	for _, h := range q.Hits {
		fmt.Fprintf(&sb, "- offset %d：", h.Offset)
		if h.MoreBefore {
			sb.WriteString("…")
		}
		sb.WriteString(oneLine(h.Before + h.Match + h.After))
		if h.MoreAfter {
			sb.WriteString("…")
		}
		sb.WriteString("\n")
	}
	sb.WriteString("\n要读某一处前后的更多内容：把 offset 设在它的位置附近，limit 设成要读的字数。")
	return sb.String()
}

// oneLine 把换行与连续空白并成一个空格：一处命中占一行。
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

const (
	// invocationPreviewChars 是长输出的预览取开头多少个字：够认出这是份什么资料。
	invocationPreviewChars = 2000
	// invocationListLimit 是列清单时至多列出的调用数。
	invocationListLimit = 100
	// invocationQueryMaxRunes 是找的词至多多少个字。
	invocationQueryMaxRunes = 200
)

// cutOnRuneBoundary 把 s 截到至多 limit 个字节，退回到字符边界：截在多字节字符中间会留下半个字。
func cutOnRuneBoundary(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	end := max(limit, 0)
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

func isInvocationNotFound(err error) bool { return errors.Is(err, toolinvocation.ErrNotFound) }
