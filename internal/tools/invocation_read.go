package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/V3teran/liusha/internal/allowlist"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/textx"
	"github.com/V3teran/liusha/internal/toolinvocation"
)

// ─── invocation_read ───────────────────────────────────────────────────

// InvocationRead 是读工具调用记录的工具的名称。
const InvocationRead = "invocation_read"

// InvocationReader 是工具调用记录的读取面（*toolinvocation.Store 满足）。
type InvocationReader interface {
	// Read 取一次调用的输出的一段；调用不存在或不在 scope 内时返回 toolinvocation.ErrNotFound。
	Read(ctx context.Context, scope toolinvocation.Scope, id int64, offset, limit int) (toolinvocation.OutputSlice, error)
	// Search 在一次调用的完整输出里找一个词。
	Search(ctx context.Context, scope toolinvocation.Scope, id int64, query string, maxHits, around int) (toolinvocation.OutputSearch, error)
	// List 列出 scope 内的调用，最近的在前。
	List(ctx context.Context, scope toolinvocation.Scope, f toolinvocation.ListFilter, limit int) ([]toolinvocation.Summary, error)
}

// GraphReader 是工具层对探索图的读取面（*explorationgraph.Store 满足）。
type GraphReader interface {
	// ProducingAction 返回产出这个节点的动作；节点不是动作产出的返回 nil。ref 可以是完整编号，
	// 也可以是本任务里唯一的编号前缀。
	ProducingAction(ctx context.Context, taskID, ref string) (*explorationgraph.Node, error)
}

var invocationReadSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "id": {"type": "integer", "description": "工具调用的编号。填了就读这一次调用的完整输出；不填则列出调用，用来找编号。"},
    "node_id": {"type": "string", "description": "列出调用时只看这个图节点背后的：节点是动作就是它做过的调用，是观察或结果就是产出它的那个动作做过的调用。填完整编号，或编号开头至少 8 位。"},
    "tool": {"type": "string", "description": "列出调用时只看这个工具的（如 web_fetch）。"},
    "query": {"type": "string", "description": "和 id 一起用：在这一次调用的完整输出里找一个词（按字面、不分大小写），列出每处的位置与前后文。输出长时先用它定位。"},
    "offset": {"type": "integer", "description": "从完整输出的第几个字读起（从 0 起）。"},
    "limit": {"type": "integer", "description": "这一段至多多少个字；不填按默认。"}
  }
}`)

type invocationReadTool struct {
	registry.BaseTool
	deps Deps
	// visible 是读得到哪些工具的调用：读的一方自己能用的工具（nil = 全部）。读记录不扩大一个角色
	// 看得到的东西——它自己调不了的工具（如读写凭据的），别人调用时交回的内容它也读不到。
	visible []string
}

// newInvocationReadTool 构造读调用记录的工具；names 是读的一方的工具名单（agent.function_tools，
// 同 allowlist.Allows 的语义），它能读到的调用记录以此为限。
func newInvocationReadTool(deps Deps, names []string, timeout time.Duration) *invocationReadTool {
	t := &invocationReadTool{deps: deps}
	if !slices.Contains(names, allowlist.Wildcard) {
		t.visible = append([]string{}, names...)
	}
	t.SetTimeout(timeout)
	return t
}

func (t *invocationReadTool) Name() string { return InvocationRead }
func (t *invocationReadTool) ShortDesc() string {
	return "读本任务里某一次工具调用的完整输出"
}
func (t *invocationReadTool) Desc() string {
	return "读本任务里别的动作、别的智能体做过的工具调用的完整输出（命令的完整输出、取回的网页……），不必重做一遍，也不访问外部网络。" +
		"只读得到你自己也能用的工具的调用。" +
		"不填 id 是列出调用来找编号：node_id 填一个图节点，列出它背后的调用（产出它的那个动作做过的）；tool 只看某个工具的。" +
		"填了 id 读那一次的输出：输出长时不带 offset 只给开头的预览，用 query 在全文里找一个词定位，再按 offset、limit 读那一段。"
}
func (t *invocationReadTool) Schema() json.RawMessage { return invocationReadSchema }

func (t *invocationReadTool) Execute(ctx context.Context, args json.RawMessage) (registry.ToolResult, error) {
	var a struct {
		ID     *int64 `json:"id"`
		NodeID string `json:"node_id"`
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
		// 不带编号是列清单；带着要找的词却没说在哪次调用里找，照列清单会让模型以为找过了（实测执行者
		// 这样调过一次，拿回一整张清单）
		if strings.TrimSpace(a.Query) != "" {
			return registry.ToolResult{Error: InvocationRead + ": query 要和 id 一起用——在某一次调用的输出里找；先不带 query 列出调用找到编号"}, nil
		}
		return t.list(ctx, strings.TrimSpace(a.NodeID), strings.TrimSpace(a.Tool))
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
	slice, err := t.deps.Invocations.Read(ctx, t.scope(), *a.ID, a.Offset, limit)
	if err != nil {
		if errors.Is(err, toolinvocation.ErrNotFound) {
			return registry.ToolResult{Error: notReadableNote(*a.ID)}, nil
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

// scope 是这一次读得到的记录：本任务里、读的一方自己也能用的工具的调用。
func (t *invocationReadTool) scope() toolinvocation.Scope {
	return toolinvocation.Scope{TaskID: t.deps.TaskID, Tools: t.visible}
}

// notReadableNote 是读不到一次调用时交还模型的说明：编号不对，或那次调用的工具不在它的工具里。
func notReadableNote(id int64) string {
	return fmt.Sprintf("%s: 本任务里没有你能读的第 %d 次调用（编号不对，或那次调用的工具不在你能用的工具里）", InvocationRead, id)
}

// list 列出本任务的工具调用，用来找编号；给了节点就只列它背后的那个动作做过的。
func (t *invocationReadTool) list(ctx context.Context, nodeID, tool string) (registry.ToolResult, error) {
	filter := toolinvocation.ListFilter{Tool: tool}
	head := "本任务的工具调用"
	if nodeID != "" {
		action, errResult := t.producingAction(ctx, nodeID)
		if action == nil {
			return errResult, nil
		}
		filter.ActionID = action.ID
		head = fmt.Sprintf("动作 [%s]（%s）做过的工具调用", action.ID, actionBrief(*action))
		if action.ID != nodeID {
			head = fmt.Sprintf("节点 %s 由动作 [%s]（%s）产出，这个动作做过的工具调用", nodeID, action.ID, actionBrief(*action))
		}
	}
	calls, err := t.deps.Invocations.List(ctx, t.scope(), filter, invocationListLimit)
	if err != nil {
		return registry.ToolResult{}, fmt.Errorf("列出工具调用: %w", err)
	}
	if len(calls) == 0 {
		what := "调用"
		if tool != "" {
			what = " " + tool + " 调用"
		}
		return registry.ToolResult{Output: fmt.Sprintf("%s：没有你能读的%s。", head, what)}, nil
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s（最近的在前，至多 %d 条，只列你自己也能用的工具的）。每行：编号、工具、调用方、输出共多少字、参数：\n",
		head, invocationListLimit)
	for _, c := range calls {
		fmt.Fprintf(&sb, "- 第 %d 次：%s（%s，%d 字）%s\n", c.ID, c.Tool, c.Role, c.OutputChars, c.ArgsBrief)
	}
	return registry.ToolResult{Output: sb.String()}, nil
}

// producingAction 找到节点背后的动作。找不到时返回 nil 与交还模型的结果（说明为什么没有）。
func (t *invocationReadTool) producingAction(ctx context.Context, nodeID string) (*explorationgraph.Node, registry.ToolResult) {
	if t.deps.Graph == nil {
		return nil, registry.ToolResult{Error: InvocationRead + ": 探索图未装配，不能按节点列出"}
	}
	action, err := t.deps.Graph.ProducingAction(ctx, t.deps.TaskID, nodeID)
	switch {
	case errors.Is(err, explorationgraph.ErrNodeNotInTask):
		return nil, registry.ToolResult{Error: fmt.Sprintf("%s: 本任务里没有节点 %s（填完整编号，或编号开头至少 %d 位）",
			InvocationRead, nodeID, explorationgraph.MinNodeRefLen)}
	case errors.Is(err, explorationgraph.ErrNodeRefAmbiguous):
		return nil, registry.ToolResult{Error: fmt.Sprintf("%s: 本任务里不止一个节点的编号以 %s 开头，写全编号", InvocationRead, nodeID)}
	case err != nil:
		return nil, registry.ToolResult{Error: fmt.Sprintf("%s: 读取节点 %s 失败：%v", InvocationRead, nodeID, err)}
	case action == nil:
		return nil, registry.ToolResult{Output: fmt.Sprintf("节点 %s 不是由动作产出的，名下没有工具调用。", nodeID)}
	}
	return action, registry.ToolResult{}
}

// actionBrief 是清单开头对动作的一句话：指令的开头。
func actionBrief(action explorationgraph.Node) string {
	var c struct {
		Instruction string `json:"instruction"`
	}
	_ = json.Unmarshal(action.Content, &c)
	return textx.TruncateRunes(oneLine(c.Instruction), actionBriefRunes, "…")
}

// search 在一次调用的完整输出里找一个词。
func (t *invocationReadTool) search(ctx context.Context, id int64, query string) (registry.ToolResult, error) {
	if utf8.RuneCountInString(query) > findQueryMaxRunes {
		return registry.ToolResult{Error: fmt.Sprintf("%s: query 至多 %d 个字", InvocationRead, findQueryMaxRunes)}, nil
	}
	found, err := t.deps.Invocations.Search(ctx, t.scope(), id, query, findMaxHits, findAroundRunes)
	if err != nil {
		if errors.Is(err, toolinvocation.ErrNotFound) {
			return registry.ToolResult{Error: notReadableNote(id)}, nil
		}
		return registry.ToolResult{}, fmt.Errorf("在工具调用 %d 的输出里找 %q: %w", id, query, err)
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s的输出共 %d 字", callLabel(id, found.Tool, found.ArgsBrief), found.Total)
	if found.Truncated {
		sb.WriteString("（超出留存上限，末尾一部分没有留下）")
	}
	writeHits(&sb, query, found.Hits, found.More, "或不带 query 先读开头")
	if len(found.Hits) > 0 {
		sb.WriteString("\n要读某一处前后的更多内容：把 offset 设在它的位置附近，limit 设成要读的字数。")
	}
	return registry.ToolResult{Output: sb.String()}, nil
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

// writeHits 接在「全文多长」之后写出搜索结果：找到几处、每处的位置（全文的第几个字）与前后文，一处
// 一行；一处也没有时写明找不到并给出下一步（otherwise）。invocation_read 与 web_fetch 共用。
func writeHits(sb *strings.Builder, query string, hits []textx.Hit, more bool, otherwise string) {
	if len(hits) == 0 {
		fmt.Fprintf(sb, "，其中找不到「%s」——换个词再找，%s。\n", query, otherwise)
		return
	}
	fmt.Fprintf(sb, "，其中「%s」出现在 %d 处", query, len(hits))
	if more {
		fmt.Fprintf(sb, "以上，这里只列出前 %d 处——要更准，换更具体的词", len(hits))
	}
	sb.WriteString("。各处的位置（全文的第几个字）与前后文：\n")
	for _, h := range hits {
		fmt.Fprintf(sb, "- offset %d：", h.Offset)
		if h.MoreBefore {
			sb.WriteString("…")
		}
		sb.WriteString(oneLine(h.Before + h.Match + h.After))
		if h.MoreAfter {
			sb.WriteString("…")
		}
		sb.WriteString("\n")
	}
}

// oneLine 把换行与连续空白并成一个空格：一处命中占一行。
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

const (
	// invocationPreviewChars 是长输出的预览取开头多少个字：够认出这是份什么资料。
	invocationPreviewChars = 2000
	// invocationListLimit 是列清单时至多列出的调用数。
	invocationListLimit = 100
	// actionBriefRunes 是清单开头引用动作指令的至多字数。
	actionBriefRunes = 80

	// 按词找（invocation_read 与 web_fetch 的 query）：至多列出几处、每处前后各留几个字、词至多几个字。
	findMaxHits       = 20
	findAroundRunes   = 80
	findQueryMaxRunes = 200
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
