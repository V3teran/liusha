package planner

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/textx"
)

// plannerCtxKey 是 planner 包内 context 值的类型化键（SA1029：禁止裸 string 键）。
type plannerCtxKey string

const ctxKeyTaskID plannerCtxKey = "task_id"

// WithTaskID 向 ctx 注入 task_id（graph_read/progress_evaluate 经它取归属）。
func WithTaskID(ctx context.Context, taskID string) context.Context {
	return context.WithValue(ctx, ctxKeyTaskID, taskID)
}

// taskIDFromContext 取注入的 task_id；未注入返回空串。
func taskIDFromContext(ctx context.Context) string {
	v, _ := ctx.Value(ctxKeyTaskID).(string)
	return v
}

const (
	graphReadDefaultLimit = 40
	graphReadMaxLimit     = 100
)

type graphReadInput struct {
	NodeID           string `json:"node_id"`
	Kind             string `json:"kind"`
	DirectionID      string `json:"direction_id"`
	IncludeCompleted *bool  `json:"include_completed"`
	Offset           int    `json:"offset"`
	Limit            int    `json:"limit"`
}

func (in graphReadInput) pageLimit() int {
	switch {
	case in.Limit <= 0:
		return graphReadDefaultLimit
	case in.Limit > graphReadMaxLimit:
		return graphReadMaxLimit
	default:
		return in.Limit
	}
}

func (in graphReadInput) pageOffset() int {
	if in.Offset < 0 {
		return 0
	}
	return in.Offset
}

// GraphReadTool 按需深挖探索图：查单个节点的完整内容与相邻关系，或按类/方向分页翻看状态
// 摘要里被折叠的动作、事实、线索、假设与结果。
type GraphReadTool struct {
	registry.BaseTool
	graph *explorationgraph.Store
}

// NewGraphReadTool 构造探索图状态观察工具（规划者规划、监察者核对依据共用；任务编号经 WithTaskID
// 放在 ctx 上）。只读、并发安全。
func NewGraphReadTool(graph *explorationgraph.Store) *GraphReadTool {
	t := &GraphReadTool{graph: graph}
	t.WithTimeout(30 * time.Second)
	return t
}

// Name 实现工具接口。
func (t *GraphReadTool) Name() string { return "graph_read" }

// ShortDesc 实现工具接口。
func (t *GraphReadTool) ShortDesc() string {
	return "按需深挖探索图节点与折叠的历史条目"
}

// Desc 实现工具接口。
func (t *GraphReadTool) Desc() string {
	return "按需查看探索图：传 node_id 查单个节点的完整详情与相邻关系；传 kind/direction_id/offset/limit 分页翻看摘要里被折叠的动作、事实、线索、假设、方向与结果；不传参返回全图概览"
}

// Schema 实现工具接口。
func (t *GraphReadTool) Schema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"node_id": {
				"type": "string",
				"description": "查看单个节点的完整详情与相邻边（填此项时忽略其余筛选参数）。填节点完整编号，或编号开头至少 8 位"
			},
			"kind": {
				"type": "string",
				"enum": ["objective", "action", "fact", "hypothesis", "lead", "result"],
				"description": "按类分页列出明细；不填时返回全图概览"
			},
			"direction_id": {
				"type": "string",
				"description": "按方向（派生目标）筛选该方向名下的动作与观察。填完整编号，或编号开头至少 8 位"
			},
			"include_completed": {
				"type": "boolean",
				"description": "列出动作时是否包含已完成动作（kind=action 时默认 true，概览时默认 false）"
			},
			"offset": {
				"type": "integer",
				"description": "分页起始下标（从 0 起）"
			},
			"limit": {
				"type": "integer",
				"description": "单次最多返回条数（默认 40，上限 100）"
			}
		}
	}`)
}

// Execute 实现工具接口：按入参路由到单节点详情、按类分页明细或全图概览。
func (t *GraphReadTool) Execute(ctx context.Context, argsJSON json.RawMessage) (registry.ToolResult, error) {
	taskID := taskIDFromContext(ctx)
	if taskID == "" {
		return registry.ToolResult{Error: "task_id not in context"}, nil
	}

	var input graphReadInput
	if len(argsJSON) > 0 {
		if err := json.Unmarshal(argsJSON, &input); err != nil {
			return registry.ToolResult{Error: fmt.Sprintf("parse args: %v", err)}, nil
		}
	}

	if id := strings.TrimSpace(input.NodeID); id != "" {
		return t.readNodeDetail(ctx, taskID, id), nil
	}
	// 方向编号与节点编号同一口径：模型常只写编号的开头，先解析成完整编号再按它筛选
	if dir := strings.TrimSpace(input.DirectionID); dir != "" {
		dirNode, err := t.graph.NodeByRef(ctx, taskID, dir)
		if err != nil {
			return registry.ToolResult{Error: "direction_id：" + explorationgraph.NodeRefMessage(dir, err)}, nil
		}
		input.DirectionID = dirNode.ID
	}
	if kind := strings.ToLower(strings.TrimSpace(input.Kind)); kind != "" {
		return t.readByKind(ctx, taskID, kind, input), nil
	}
	return t.readOverview(ctx, taskID, input), nil
}

// readNodeDetail 读取单个节点的完整详情与其相邻边（所属方向、认领的线索、产出的观察/结果）。
// nodeID 是完整编号或本任务里唯一的编号开头（explorationgraph.NodeByRef）。
func (t *GraphReadTool) readNodeDetail(ctx context.Context, taskID, nodeID string) registry.ToolResult {
	node, err := t.graph.NodeByRef(ctx, taskID, nodeID)
	if err != nil {
		return registry.ToolResult{Error: explorationgraph.NodeRefMessage(nodeID, err)}
	}
	edges, err := t.graph.ListEdgesByTask(ctx, taskID)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("读取边失败: %v", err)}
	}
	allNodes, err := t.graph.ListNodesByTask(ctx, taskID, "")
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("读取节点集失败: %v", err)}
	}
	byID := make(map[string]explorationgraph.Node, len(allNodes))
	for _, n := range allNodes {
		byID[n.ID] = n
	}

	var b strings.Builder
	fmt.Fprintf(&b, "## 节点详情 [%s]\n", node.ID)
	fmt.Fprintf(&b, "- 类型: %s\n", node.Kind)
	if node.State != nil {
		fmt.Fprintf(&b, "- 状态: %s\n", *node.State)
	}
	if node.StateReason != nil && *node.StateReason != "" {
		fmt.Fprintf(&b, "- 状态原因: %s\n", *node.StateReason)
	}
	if node.VerificationStatus != nil {
		fmt.Fprintf(&b, "- 验证状态: %s\n", *node.VerificationStatus)
		if r := node.RefuteReason(); r != "" {
			fmt.Fprintf(&b, "- 反驳原因: %s\n", r)
		}
		if d := node.RefuteDetail(); d != "" {
			fmt.Fprintf(&b, "- 评估说明: %s\n", d)
		}
	}
	if node.Lead != nil {
		fmt.Fprintf(&b, "- 线索: 下一步=%s；弄清=%s；换来=%s\n", node.Lead.Next, node.Lead.Question, node.Lead.Potential)
	}
	if node.LeadClosed != nil {
		fmt.Fprintf(&b, "- 线索关闭: %s（%s）\n", closureLabel(node.LeadClosed.Kind), node.LeadClosed.Reason)
	}
	fmt.Fprintf(&b, "- 内容: %s\n", string(node.Content))

	var incoming, outgoing []string
	for _, e := range edges {
		if e.DstID == node.ID {
			if src, ok := byID[e.SrcID]; ok {
				incoming = append(incoming, fmt.Sprintf("[%s] (%s) %s —[%s]→ 本节点", src.ID, src.Kind, compactNodeText(src), e.Rel))
			}
		}
		if e.SrcID == node.ID {
			if dst, ok := byID[e.DstID]; ok {
				outgoing = append(outgoing, fmt.Sprintf("本节点 —[%s]→ [%s] (%s) %s", e.Rel, dst.ID, dst.Kind, compactNodeText(dst)))
			}
		}
	}
	if len(incoming) > 0 {
		b.WriteString("\n### 上游来路\n")
		for _, line := range incoming {
			b.WriteString("- " + line + "\n")
		}
	}
	if len(outgoing) > 0 {
		b.WriteString("\n### 下游产出与关联\n")
		for _, line := range outgoing {
			b.WriteString("- " + line + "\n")
		}
	}
	return registry.ToolResult{Output: b.String()}
}

// readByKind 按单一类别分页列出明细，兑现摘要折叠时「用 graph_read 深挖」的指引。
func (t *GraphReadTool) readByKind(ctx context.Context, taskID, kind string, in graphReadInput) registry.ToolResult {
	switch kind {
	case "objective":
		return t.readObjectives(ctx, taskID, in)
	case "action":
		return t.readActions(ctx, taskID, in, true)
	case "fact":
		return t.readFacts(ctx, taskID, in)
	case "hypothesis":
		return t.readHypotheses(ctx, taskID, in)
	case "lead":
		return t.readLeads(ctx, taskID, in)
	case "result":
		return t.readResults(ctx, taskID, in)
	default:
		return registry.ToolResult{Error: fmt.Sprintf("未知 kind %q（可选: objective/action/fact/hypothesis/lead/result）", kind)}
	}
}

func (t *GraphReadTool) readObjectives(ctx context.Context, taskID string, in graphReadInput) registry.ToolResult {
	objectives, err := t.graph.ListNodesByKind(ctx, taskID, core.KindObjective)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("load objectives: %v", err)}
	}
	shown, start, total := paginate(objectives, in.pageOffset(), in.pageLimit())
	var b strings.Builder
	fmt.Fprintf(&b, "## 目标与方向（共 %d，显示 %d–%d）\n\n", total, start, start+len(shown))
	for _, obj := range shown {
		role := "方向"
		if !obj.IsDerivedObjective() {
			role = "根目标"
		}
		line := fmt.Sprintf("- [%s] [%s·%s] %s", obj.ID, role, nodeStateText(obj.State), objectiveDescription(obj))
		b.WriteString(line + directionClosureNote(obj) + "\n")
	}
	return registry.ToolResult{Output: b.String()}
}

func (t *GraphReadTool) readActions(ctx context.Context, taskID string, in graphReadInput, defaultIncludeCompleted bool) registry.ToolResult {
	actions, err := t.graph.ListNodesByKind(ctx, taskID, core.KindAction)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("load actions: %v", err)}
	}
	objectives, err := t.graph.ListNodesByKind(ctx, taskID, core.KindObjective)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("load objectives: %v", err)}
	}
	edges, err := t.graph.ListEdgesByTask(ctx, taskID)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("load edges: %v", err)}
	}
	owners := actionOwnerMap(objectives, edges)
	includeCompleted := defaultIncludeCompleted
	if in.IncludeCompleted != nil {
		includeCompleted = *in.IncludeCompleted
	}
	dirFilter := strings.TrimSpace(in.DirectionID)
	filtered := make([]explorationgraph.Node, 0, len(actions))
	for _, a := range actions {
		if !includeCompleted && a.State != nil && *a.State == explorationgraph.StateCompleted {
			continue
		}
		if dirFilter != "" && owners[a.ID] != dirFilter {
			continue
		}
		filtered = append(filtered, a)
	}
	shown, start, total := paginate(filtered, in.pageOffset(), in.pageLimit())
	var b strings.Builder
	fmt.Fprintf(&b, "## 动作明细（共 %d，显示 %d–%d）\n\n", total, start, start+len(shown))
	for _, a := range shown {
		dirTag := ""
		if d := owners[a.ID]; d != "" {
			dirTag = fmt.Sprintf(" [方向:%s]", d)
		}
		line := fmt.Sprintf("- [%s] [%s]%s %s", a.ID, nodeStateText(a.State), dirTag, actionInstruction(a))
		if a.StateReason != nil && *a.StateReason != "" {
			line += "（原因：" + textx.TruncateRunes(*a.StateReason, reasonClampRunes, "…") + "）"
		}
		b.WriteString(line + "\n")
	}
	return registry.ToolResult{Output: b.String()}
}

func (t *GraphReadTool) readFacts(ctx context.Context, taskID string, in graphReadInput) registry.ToolResult {
	observations, err := t.graph.ListNodesByKind(ctx, taskID, core.KindObservation)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("load observations: %v", err)}
	}
	allowedObs, err := t.directionObservationSet(ctx, taskID, in.DirectionID)
	if err != nil {
		return registry.ToolResult{Error: err.Error()}
	}
	var facts []explorationgraph.Node
	for _, obs := range observations {
		if !obs.IsFact() {
			continue
		}
		if allowedObs != nil && !allowedObs[obs.ID] {
			continue
		}
		facts = append(facts, obs)
	}
	shown, start, total := paginate(facts, in.pageOffset(), in.pageLimit())
	var b strings.Builder
	fmt.Fprintf(&b, "## 已确认事实（共 %d，显示 %d–%d）\n\n", total, start, start+len(shown))
	for _, f := range shown {
		leadMark := ""
		if f.IsLead() {
			leadMark = " [线索]"
		}
		fmt.Fprintf(&b, "- [%s] [%s]%s %s\n", f.ID, f.Category(), leadMark, f.Statement())
	}
	return registry.ToolResult{Output: b.String()}
}

func (t *GraphReadTool) readHypotheses(ctx context.Context, taskID string, in graphReadInput) registry.ToolResult {
	observations, err := t.graph.ListNodesByKind(ctx, taskID, core.KindObservation)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("load observations: %v", err)}
	}
	allowedObs, err := t.directionObservationSet(ctx, taskID, in.DirectionID)
	if err != nil {
		return registry.ToolResult{Error: err.Error()}
	}
	var hyps []explorationgraph.Node
	for _, obs := range observations {
		if !obs.IsHypothesis() {
			continue
		}
		if allowedObs != nil && !allowedObs[obs.ID] {
			continue
		}
		hyps = append(hyps, obs)
	}
	shown, start, total := paginate(hyps, in.pageOffset(), in.pageLimit())
	var b strings.Builder
	fmt.Fprintf(&b, "## 假设明细（共 %d，显示 %d–%d）\n\n", total, start, start+len(shown))
	for _, h := range shown {
		var c struct {
			Statement string `json:"statement"`
		}
		_ = json.Unmarshal(h.Content, &c)
		line := fmt.Sprintf("- [%s] [%s] %s", h.ID, *h.VerificationStatus, c.Statement)
		reason, detail := h.RefuteReason(), h.RefuteDetail()
		if h.HasVerificationStatus(explorationgraph.VerificationInconclusive) {
			reason, detail = h.InconclusiveReason(), h.InconclusiveDetail()
		}
		if reason != "" {
			line += "（" + reason
			if detail != "" {
				line += "：" + textx.TruncateRunes(detail, reasonClampRunes, "…")
			}
			line += "）"
		}
		b.WriteString(line + "\n")
	}
	return registry.ToolResult{Output: b.String()}
}

func (t *GraphReadTool) readLeads(ctx context.Context, taskID string, in graphReadInput) registry.ToolResult {
	leads, err := t.graph.Leads(ctx, taskID)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("load leads: %v", err)}
	}
	shown, start, total := paginate(leads, in.pageOffset(), in.pageLimit())
	var b strings.Builder
	fmt.Fprintf(&b, "## 线索明细（共 %d，显示 %d–%d）\n\n", total, start, start+len(shown))
	for _, l := range shown {
		status := "待深挖"
		switch {
		case l.Closed():
			status = "已关闭·" + closureLabel(l.Closure.Kind)
			if l.Closure.Reason != "" {
				status += "：" + l.Closure.Reason
			}
		case l.InFlight:
			status = "跟进中"
		}
		fmt.Fprintf(&b, "- [%s] [%s] %s", l.ID, status, l.Statement())
		if l.Lead != nil && l.Lead.Next != "" {
			fmt.Fprintf(&b, " → 下一步：%s；弄清：%s；换来：%s", l.Lead.Next, l.Lead.Question, l.Lead.Potential)
		}
		b.WriteByte('\n')
	}
	return registry.ToolResult{Output: b.String()}
}

func (t *GraphReadTool) readResults(ctx context.Context, taskID string, in graphReadInput) registry.ToolResult {
	results, err := t.graph.ListNodesByKind(ctx, taskID, core.KindResult)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("load results: %v", err)}
	}
	shown, start, total := paginate(results, in.pageOffset(), in.pageLimit())
	var b strings.Builder
	fmt.Fprintf(&b, "## 已坐实结果（共 %d，显示 %d–%d）\n\n", total, start, start+len(shown))
	b.WriteString(renderFindings(shown))
	return registry.ToolResult{Output: b.String()}
}

// readOverview 是无参数调用时的全图紧凑概览：目标与方向、动作状态统计与在办明细、待深挖线索、
// 待验证假设、已坐实结果与最近事实。
func (t *GraphReadTool) readOverview(ctx context.Context, taskID string, in graphReadInput) registry.ToolResult {
	objectives, err := t.graph.ListNodesByKind(ctx, taskID, core.KindObjective)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("load objectives: %v", err)}
	}
	actions, err := t.graph.ListNodesByKind(ctx, taskID, core.KindAction)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("load actions: %v", err)}
	}
	results, err := t.graph.ListNodesByKind(ctx, taskID, core.KindResult)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("load results: %v", err)}
	}
	observations, err := t.graph.ListNodesByKind(ctx, taskID, core.KindObservation)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("load observations: %v", err)}
	}
	openLeads, err := t.graph.OpenLeads(ctx, taskID)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("load leads: %v", err)}
	}

	includeCompleted := in.IncludeCompleted != nil && *in.IncludeCompleted
	var b strings.Builder
	b.WriteString("## 探索图状态\n\n")

	fmt.Fprintf(&b, "### 目标与方向 (%d)\n", len(objectives))
	for _, obj := range objectives {
		line := fmt.Sprintf("- [%s] [%s] %s", obj.ID, nodeStateText(obj.State), objectiveDescription(obj))
		b.WriteString(line + directionClosureNote(obj) + "\n")
	}
	b.WriteByte('\n')

	stateCounts := make(map[explorationgraph.State]int)
	var listedActions []explorationgraph.Node
	for _, a := range actions {
		if a.State != nil {
			stateCounts[*a.State]++
		}
		if includeCompleted || (a.State != nil && *a.State != explorationgraph.StateCompleted) {
			listedActions = append(listedActions, a)
		}
	}
	fmt.Fprintf(&b, "### 动作 (%d)\n", len(actions))
	for _, st := range []explorationgraph.State{
		explorationgraph.StateOpen, explorationgraph.StateRunning, explorationgraph.StateAwaitingApproval, explorationgraph.StateCompleted,
		explorationgraph.StateExhausted, explorationgraph.StateFailed, explorationgraph.StateRejected, explorationgraph.StateAborted,
	} {
		if n := stateCounts[st]; n > 0 {
			fmt.Fprintf(&b, "- %s: %d\n", st, n)
		}
	}
	shownActions, _, _ := paginate(listedActions, 0, in.pageLimit())
	for _, a := range shownActions {
		fmt.Fprintf(&b, "  - [%s] [%s] %s\n", a.ID, nodeStateText(a.State), actionInstruction(a))
	}
	if len(listedActions) > len(shownActions) {
		fmt.Fprintf(&b, "  - （另有 %d 条动作，传 kind=\"action\" 与 offset/limit 分页查看）\n", len(listedActions)-len(shownActions))
	}
	b.WriteByte('\n')

	if len(openLeads) > 0 {
		fmt.Fprintf(&b, "### 待深挖线索 (%d)\n", len(openLeads))
		for _, l := range openLeads {
			fmt.Fprintf(&b, "- [%s] %s\n", l.ID, l.Statement())
		}
		b.WriteByte('\n')
	}

	var facts, pendingHyps, refutedHyps, inconclusiveHyps []explorationgraph.Node
	for _, obs := range observations {
		switch {
		case obs.IsFact():
			facts = append(facts, obs)
		case obs.HasVerificationStatus(explorationgraph.VerificationPending),
			obs.HasVerificationStatus(explorationgraph.VerificationAwaitingApproval):
			pendingHyps = append(pendingHyps, obs)
		case obs.HasVerificationStatus(explorationgraph.VerificationRefuted):
			refutedHyps = append(refutedHyps, obs)
		case obs.HasVerificationStatus(explorationgraph.VerificationInconclusive):
			inconclusiveHyps = append(inconclusiveHyps, obs)
		}
	}
	if len(pendingHyps)+len(refutedHyps)+len(inconclusiveHyps) > 0 {
		fmt.Fprintf(&b, "### 假设（待验证 %d，已证伪 %d，无定论 %d；传 kind=\"hypothesis\" 查明细）\n\n",
			len(pendingHyps), len(refutedHyps), len(inconclusiveHyps))
	}

	if len(facts) > 0 {
		limit := in.pageLimit()
		shownFacts := facts
		if len(shownFacts) > limit {
			shownFacts = shownFacts[len(shownFacts)-limit:]
		}
		fmt.Fprintf(&b, "### 已确认事实（共 %d，以下列最新 %d 条；传 kind=\"fact\" 分页查看更早条目）\n", len(facts), len(shownFacts))
		b.WriteString(renderStatements(shownFacts))
		b.WriteByte('\n')
	}

	fmt.Fprintf(&b, "### 已坐实结果 (%d)\n", len(results))
	b.WriteString(renderFindings(results))

	return registry.ToolResult{Output: b.String()}
}

func (t *GraphReadTool) directionObservationSet(ctx context.Context, taskID, directionID string) (map[string]bool, error) {
	directionID = strings.TrimSpace(directionID)
	if directionID == "" {
		return nil, nil
	}
	edges, err := t.graph.ListEdgesByTask(ctx, taskID)
	if err != nil {
		return nil, fmt.Errorf("load edges: %w", err)
	}
	actionsUnder := map[string]bool{}
	for _, e := range edges {
		if e.Rel == explorationgraph.RelGenerates && e.SrcID == directionID {
			actionsUnder[e.DstID] = true
		}
	}
	obsSet := map[string]bool{}
	for _, e := range edges {
		if e.Rel == explorationgraph.RelGenerates && actionsUnder[e.SrcID] {
			obsSet[e.DstID] = true
		}
	}
	return obsSet, nil
}

// actionOwnerMap 建立「动作 ID → 所属方向 ID」映射（只记挂在派生目标下的，排除根目标）。
func actionOwnerMap(objectives []explorationgraph.Node, edges []explorationgraph.Edge) map[string]string {
	dirs := map[string]bool{}
	for _, obj := range objectives {
		if obj.IsDerivedObjective() {
			dirs[obj.ID] = true
		}
	}
	owners := map[string]string{}
	for _, e := range edges {
		if e.Rel == explorationgraph.RelGenerates && dirs[e.SrcID] {
			owners[e.DstID] = e.SrcID
		}
	}
	return owners
}

func paginate[T any](items []T, offset, limit int) (shown []T, start, total int) {
	total = len(items)
	if offset >= total {
		return nil, total, total
	}
	end := min(offset+limit, total)
	return items[offset:end], offset, total
}

func nodeStateText(st *explorationgraph.State) string {
	if st == nil {
		return "无状态"
	}
	return string(*st)
}

func compactNodeText(n explorationgraph.Node) string {
	switch {
	case n.Kind == core.KindObjective:
		return textx.TruncateRunes(objectiveDescription(n), 120, "…")
	case n.IsAction():
		return textx.TruncateRunes(actionInstruction(n), 120, "…")
	default:
		var c struct {
			Statement string `json:"statement"`
		}
		_ = json.Unmarshal(n.Content, &c)
		return textx.TruncateRunes(c.Statement, 120, "…")
	}
}

// renderStatements 渲染节点列表的 statement 行——planner 需要的是世界状态
// 陈述，不是观察的全部载荷（repro/trace 对规划是噪音，整包倾倒会撑爆
// graph_read 输出）。缺 statement 的载荷行跳过（解析失败不渲染噪音）。
func renderStatements(nodes []explorationgraph.Node) string {
	var b strings.Builder
	for _, n := range nodes {
		var c struct {
			Statement string `json:"statement"`
		}
		if json.Unmarshal(n.Content, &c) != nil || c.Statement == "" {
			continue
		}
		fmt.Fprintf(&b, "- %s\n", c.Statement)
	}
	return b.String()
}

// renderFindings 渲染 result 节点行：ID + statement（priority 随行）——优先级是
// planner 排后续动作的输入，其余载荷（impact/suggestion/repro）属交付。
func renderFindings(nodes []explorationgraph.Node) string {
	var b strings.Builder
	for _, n := range nodes {
		var c struct {
			Statement string `json:"statement"`
		}
		if json.Unmarshal(n.Content, &c) != nil || c.Statement == "" {
			continue
		}
		fmt.Fprintf(&b, "- [%s] [%s] %s\n", n.ID, n.Priority, c.Statement)
	}
	return b.String()
}

// ProgressEvaluateTool 评估任务进展
type ProgressEvaluateTool struct {
	registry.BaseTool

	graph *explorationgraph.Store
}

// NewProgressEvaluateTool 构造进展评估工具（planner 专属）。
func NewProgressEvaluateTool(graph *explorationgraph.Store) *ProgressEvaluateTool {
	t := &ProgressEvaluateTool{graph: graph}
	t.WithTimeout(30 * time.Second)
	return t
}

// Name 实现工具接口。
func (t *ProgressEvaluateTool) Name() string { return "progress_evaluate" }

// ShortDesc 实现工具接口。
func (t *ProgressEvaluateTool) ShortDesc() string {
	return "评估任务进展"
}

// Desc 实现工具接口。
func (t *ProgressEvaluateTool) Desc() string {
	return "汇总任务进展：动作按状态计数、完成率与已坐实的结果数"
}

// Schema 实现工具接口。
func (t *ProgressEvaluateTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type": "object", "properties": {}}`)
}

// Execute 实现工具接口：汇总当前进展。
func (t *ProgressEvaluateTool) Execute(ctx context.Context, _ json.RawMessage) (registry.ToolResult, error) {
	taskID := taskIDFromContext(ctx)
	if taskID == "" {
		return registry.ToolResult{Error: "task_id not in context"}, nil
	}

	// 查询所有 Action
	actions, err := t.graph.ListNodesByKind(ctx, taskID, core.KindAction)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("load actions: %v", err)}, nil
	}

	// 统计状态
	stateCounts := make(map[explorationgraph.State]int)
	for _, action := range actions {
		if action.State != nil {
			stateCounts[*action.State]++
		}
	}

	// 查询已坐实结果
	results, err := t.graph.ListNodesByKind(ctx, taskID, core.KindResult)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("load results: %v", err)}, nil
	}

	// 评估进展
	totalActions := len(actions)
	doneActions := stateCounts[explorationgraph.StateCompleted]
	openActions := stateCounts[explorationgraph.StateOpen]
	runningActions := stateCounts[explorationgraph.StateRunning]

	completionRate := 0.0
	if totalActions > 0 {
		completionRate = float64(doneActions) / float64(totalActions) * 100
	}

	// 只汇报数据：何时停止、要不要继续生成动作由规划者按章程判断。
	var b strings.Builder
	b.WriteString("## 任务进展\n\n")
	fmt.Fprintf(&b, "- 动作总数: %d\n", totalActions)
	fmt.Fprintf(&b, "- 已完成: %d\n", doneActions)
	fmt.Fprintf(&b, "- 执行中: %d\n", runningActions)
	fmt.Fprintf(&b, "- 待执行: %d\n", openActions)
	fmt.Fprintf(&b, "- 失败: %d\n", stateCounts[explorationgraph.StateFailed])
	fmt.Fprintf(&b, "- 已否决: %d\n", stateCounts[explorationgraph.StateRejected])
	fmt.Fprintf(&b, "- 已中止: %d\n", stateCounts[explorationgraph.StateAborted])
	fmt.Fprintf(&b, "- 完成率: %.1f%%\n", completionRate)
	fmt.Fprintf(&b, "- 已坐实结果: %d\n", len(results))

	return registry.ToolResult{Output: b.String()}, nil
}

// directionClosureNote 是已关闭方向的类别与理由（复核时有过异议的一并写出）；开着的方向与根目标
// 为空。
func directionClosureNote(obj explorationgraph.Node) string {
	c := obj.DirectionClosed
	if c == nil {
		return ""
	}
	note := "（" + directionClosureLabel(c.Kind)
	if c.Reason != "" {
		note += "：" + c.Reason
	}
	if c.Objection != "" {
		note += "；监察者的异议：" + c.Objection
	}
	return note + "）"
}
