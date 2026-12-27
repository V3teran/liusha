package graphtools

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
)

// gapTask 是本文件用例共用的任务标识。
const gapTask = "t-gap"

// seedGap 落一个节点与同批的边（补任务归属与时间戳），失败即停；边引用的节点须已存在或就是本节点。
func seedGap(t *testing.T, ctx context.Context, store *explorationgraph.Store, n explorationgraph.Node, edges ...explorationgraph.Edge) {
	t.Helper()
	for i := range edges {
		edges[i].TaskID, edges[i].CreatedAt = gapTask, time.Now()
	}
	n.TaskID = gapTask
	require.NoError(t, store.CreateNodeWithEdges(ctx, n, edges))
}

// 事实清单只列事实：假设观察跳过；带线索的事实标「线索」；按方向筛选时只留该方向名下
// 动作产出的观察（摘要折叠的「用 graph_read 深挖」承诺按方向翻看）。
func TestGraphReadTool_FactsListingSkipsHypothesesAndFiltersByDirection(t *testing.T) {
	store := explorationgraph.NewMemoryStore()
	ctx := WithTaskID(t.Context(), gapTask)
	done, open := explorationgraph.StateCompleted, explorationgraph.StateOpen
	pending := explorationgraph.VerificationPending

	seedGap(t, ctx, store, explorationgraph.Node{ID: "d2", Kind: core.KindObjective, State: &open,
		SourceType: explorationgraph.SourcePlanner, Content: []byte(`{"description":"另一条路"}`)})
	seedGap(t, ctx, store, explorationgraph.Node{ID: "a2", Kind: core.KindAction, State: &done,
		SourceType: explorationgraph.SourcePlanner, Content: []byte(`{"instruction":"查接口"}`)},
		explorationgraph.Edge{SrcID: "d2", Rel: explorationgraph.RelGenerates, DstID: "a2"})
	seedGap(t, ctx, store, explorationgraph.Node{ID: "f3", Kind: core.KindObservation,
		SourceType: explorationgraph.SourceExecutor, Content: []byte(`{"category":"access","statement":"事实丁"}`)},
		explorationgraph.Edge{SrcID: "a2", Rel: explorationgraph.RelGenerates, DstID: "f3"})

	seedGap(t, ctx, store, explorationgraph.Node{ID: "d1", Kind: core.KindObjective, State: &open,
		SourceType: explorationgraph.SourcePlanner, Content: []byte(`{"description":"排查权限"}`)})
	seedGap(t, ctx, store, explorationgraph.Node{ID: "a1", Kind: core.KindAction, State: &done,
		SourceType: explorationgraph.SourcePlanner, Content: []byte(`{"instruction":"读配置"}`)},
		explorationgraph.Edge{SrcID: "d1", Rel: explorationgraph.RelGenerates, DstID: "a1"})
	seedGap(t, ctx, store, explorationgraph.Node{ID: "f1", Kind: core.KindObservation,
		SourceType: explorationgraph.SourceExecutor, Content: []byte(`{"category":"access","statement":"事实甲"}`)},
		explorationgraph.Edge{SrcID: "a1", Rel: explorationgraph.RelGenerates, DstID: "f1"})
	seedGap(t, ctx, store, explorationgraph.Node{ID: "f2", Kind: core.KindObservation,
		SourceType: explorationgraph.SourceExecutor, Content: []byte(`{"category":"behavior","statement":"事实乙"}`),
		Lead: &explorationgraph.LeadSpec{Next: "顺着端口摸服务", Question: "有没有别的入口", Potential: "横向落点"}},
		explorationgraph.Edge{SrcID: "a1", Rel: explorationgraph.RelGenerates, DstID: "f2"})
	seedGap(t, ctx, store, explorationgraph.Node{ID: "h1", Kind: core.KindObservation, VerificationStatus: &pending,
		SourceType: explorationgraph.SourceExecutor, Content: []byte(`{"category":"hypothesis","statement":"假设丙"}`)},
		explorationgraph.Edge{SrcID: "a1", Rel: explorationgraph.RelGenerates, DstID: "h1"})

	tool := NewGraphReadTool(store)
	res, err := tool.Execute(ctx, json.RawMessage(`{"kind":"fact"}`))
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.Contains(t, res.Output, "事实甲")
	assert.Contains(t, res.Output, "- [f2] [behavior] [线索] 事实乙")
	assert.NotContains(t, res.Output, "假设丙", "假设观察不是事实，不进事实清单")

	res, err = tool.Execute(ctx, json.RawMessage(`{"kind":"fact","direction_id":"d1"}`))
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.Contains(t, res.Output, "事实甲")
	assert.NotContains(t, res.Output, "事实丁", "按方向筛选只留该方向名下动作的产出")

	res, err = tool.Execute(ctx, json.RawMessage(`{"kind":"hypothesis","direction_id":"d2"}`))
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.NotContains(t, res.Output, "假设丙", "假设清单同样按方向筛选")
}

// 假设清单认无定论的出圈原因：无定论写「没检验」的原因与说明，与证伪的一对键分开。
func TestGraphReadTool_HypothesisListingShowsInconclusiveMark(t *testing.T) {
	store := explorationgraph.NewMemoryStore()
	ctx := WithTaskID(t.Context(), gapTask)
	inconclusive := explorationgraph.VerificationInconclusive
	seedGap(t, ctx, store, explorationgraph.Node{ID: "h1", Kind: core.KindObservation, VerificationStatus: &inconclusive,
		SourceType: explorationgraph.SourceExecutor,
		Content:    []byte(`{"category":"hypothesis","statement":"疑似越权"}`),
		Metadata:   []byte(`{"inconclusive_reason":"approval_denied","inconclusive_detail":"人驳回复现"}`),
	})

	res, err := NewGraphReadTool(store).Execute(ctx, json.RawMessage(`{"kind":"hypothesis"}`))
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.Contains(t, res.Output, "approval_denied：人驳回复现")
}

// 节点详情把出圈假设的证伪原因、动作的状态原因与线索的规划层关闭都写出来：读的一方核对
// 否决与出圈的依据时不必再翻调用记录；相邻边把动作邻居以指令呈现。
func TestGraphReadTool_NodeDetailShowsRefuteStateReasonAndLeadClosure(t *testing.T) {
	store := explorationgraph.NewMemoryStore()
	ctx := WithTaskID(t.Context(), gapTask)
	refuted := explorationgraph.VerificationRefuted
	open := explorationgraph.StateOpen
	reason := "权重配置口径不对"
	objection := "这个方向只差一步就该走完"

	seedGap(t, ctx, store, explorationgraph.Node{ID: "h1", Kind: core.KindObservation, VerificationStatus: &refuted,
		SourceType: explorationgraph.SourceExecutor,
		Content:    []byte(`{"category":"hypothesis","statement":"疑似越权"}`),
		Metadata:   []byte(`{"refute_reason":"claim_invalid","refute_detail":"对照与验证响应一致"}`)})
	seedGap(t, ctx, store, explorationgraph.Node{ID: "a1", Kind: core.KindAction, State: &open,
		SourceType:  explorationgraph.SourcePlanner,
		Content:     []byte(`{"instruction":"重跑扫描"}`),
		StateReason: &reason})
	seedGap(t, ctx, store, explorationgraph.Node{ID: "f1", Kind: core.KindObservation,
		SourceType: explorationgraph.SourceExecutor,
		Content:    []byte(`{"category":"behavior","statement":"管理入口可匿名访问"}`),
		Lead:       &explorationgraph.LeadSpec{Next: "核对权限"},
		LeadClosed: &explorationgraph.LeadClosure{Kind: explorationgraph.ClosureBlocked, Reason: reason}})

	tool := NewGraphReadTool(store)
	res, err := tool.Execute(ctx, json.RawMessage(`{"node_id":"h1"}`))
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.Contains(t, res.Output, "- 反驳原因: claim_invalid")
	assert.Contains(t, res.Output, "- 评估说明: 对照与验证响应一致")

	res, err = tool.Execute(ctx, json.RawMessage(`{"node_id":"a1"}`))
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.Contains(t, res.Output, "- 状态: open")
	assert.Contains(t, res.Output, "- 状态原因: "+reason)

	res, err = tool.Execute(ctx, json.RawMessage(`{"node_id":"f1"}`))
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.Contains(t, res.Output, "- 线索关闭: 受阻（"+reason+"）")

	// 方向的监察者异议随目标与方向清单呈现（directionClosureNote 的异议分支）。
	seedGap(t, ctx, store, explorationgraph.Node{ID: "d1", Kind: core.KindObjective, State: &open,
		SourceType: explorationgraph.SourcePlanner, Content: []byte(`{"description":"排查权限"}`),
		DirectionClosed: &explorationgraph.DirectionClosure{Kind: explorationgraph.DirectionReached, Reason: "已拿到结论", Objection: objection}},
		explorationgraph.Edge{SrcID: "d1", Rel: explorationgraph.RelGenerates, DstID: "a1"})
	res, err = tool.Execute(ctx, json.RawMessage(`{"node_id":"d1"}`))
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.Contains(t, res.Output, "重跑扫描", "下游动作以指令呈现")

	res, err = tool.Execute(ctx, json.RawMessage(`{"kind":"objective"}`))
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.Contains(t, res.Output, "（达成：已拿到结论；监察者的异议："+objection+"）")
}

// 线索明细区分处境：被更正关掉的写「已关闭·类别：理由」，有在办动作跟进的标「跟进中」，
// 其余待深挖。
func TestGraphReadTool_LeadsListingShowsClosureAndPursuit(t *testing.T) {
	store := explorationgraph.NewMemoryStore()
	ctx := WithTaskID(t.Context(), gapTask)
	now := time.Now()
	open := explorationgraph.StateOpen

	seedGap(t, ctx, store, explorationgraph.Node{ID: "fold", Kind: core.KindObservation,
		SourceType:    explorationgraph.SourceExecutor,
		Content:       []byte(`{"category":"access","statement":"admin 可以登录"}`),
		Lead:          &explorationgraph.LeadSpec{Next: "登录后台"},
		FactCorrected: &explorationgraph.FactCorrection{ByObservationID: "fnew", Reason: "账户已被禁用", At: now}})
	seedGap(t, ctx, store, explorationgraph.Node{ID: "fplane", Kind: core.KindObservation,
		SourceType: explorationgraph.SourceExecutor,
		Content:    []byte(`{"category":"behavior","statement":"调试端口开着"}`),
		Lead:       &explorationgraph.LeadSpec{Next: "探测端口服务"}})
	seedGap(t, ctx, store, explorationgraph.Node{ID: "ainflight", Kind: core.KindAction, State: &open,
		SourceType: explorationgraph.SourcePlanner, Content: []byte(`{"instruction":"探测端口"}`)},
		explorationgraph.Edge{SrcID: "ainflight", Rel: explorationgraph.RelPursues, DstID: "fplane"})
	seedGap(t, ctx, store, explorationgraph.Node{ID: "fopen", Kind: core.KindObservation,
		SourceType: explorationgraph.SourceExecutor,
		Content:    []byte(`{"category":"behavior","statement":"内部入口未鉴权"}`),
		Lead:       &explorationgraph.LeadSpec{Next: "核对入口权限"}})

	res, err := NewGraphReadTool(store).Execute(ctx, json.RawMessage(`{"kind":"lead"}`))
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.Contains(t, res.Output, "- [fold] [已关闭·前提已证伪：依据的事实已被更正：账户已被禁用] admin 可以登录")
	assert.Contains(t, res.Output, "- [fplane] [跟进中] 调试端口开着")
	assert.Contains(t, res.Output, "- [fopen] [待深挖] 内部入口未鉴权")
	assert.Contains(t, res.Output, "下一步：核对入口权限")
}

// 概览把在办动作与状态统计列出来：执行中的动作计入统计，未完成的动作逐条列出；翻页参数
// 生效（只列最新的，余下的给出深挖指引）；无定论的假计划入概览统计；事实超出单页时只列
// 最新的几条。
func TestGraphReadTool_OverviewListsOpenActionsAndTrimsLongLists(t *testing.T) {
	store := explorationgraph.NewMemoryStore()
	ctx := WithTaskID(t.Context(), gapTask)
	open, running, completed := explorationgraph.StateOpen, explorationgraph.StateRunning, explorationgraph.StateCompleted
	pending := explorationgraph.VerificationPending
	inconclusive := explorationgraph.VerificationInconclusive

	seedGap(t, ctx, store, explorationgraph.Node{ID: "adone", Kind: core.KindAction, State: &completed,
		SourceType: explorationgraph.SourcePlanner, Content: []byte(`{"instruction":"动作四"}`)})
	seedGap(t, ctx, store, explorationgraph.Node{ID: "aopen1", Kind: core.KindAction, State: &open,
		SourceType: explorationgraph.SourcePlanner, Content: []byte(`{"instruction":"动作一"}`)})
	seedGap(t, ctx, store, explorationgraph.Node{ID: "aopen2", Kind: core.KindAction, State: &open,
		SourceType: explorationgraph.SourcePlanner, Content: []byte(`{"instruction":"动作二"}`)})
	seedGap(t, ctx, store, explorationgraph.Node{ID: "arun", Kind: core.KindAction, State: &running,
		SourceType: explorationgraph.SourcePlanner, Content: []byte(`{"instruction":"动作三"}`)})
	for _, id := range []string{"q1", "q2", "q3"} {
		seedGap(t, ctx, store, explorationgraph.Node{ID: id, Kind: core.KindObservation,
			SourceType: explorationgraph.SourceExecutor,
			Content:    []byte(`{"category":"access","statement":"事实 ` + id + `"}`)})
	}
	seedGap(t, ctx, store, explorationgraph.Node{ID: "h1", Kind: core.KindObservation, VerificationStatus: &pending,
		SourceType: explorationgraph.SourceExecutor,
		Content:    []byte(`{"category":"hypothesis","statement":"假设一"}`)})
	seedGap(t, ctx, store, explorationgraph.Node{ID: "h2", Kind: core.KindObservation, VerificationStatus: &inconclusive,
		SourceType: explorationgraph.SourceExecutor,
		Content:    []byte(`{"category":"hypothesis","statement":"假设二"}`),
		Metadata:   []byte(`{"inconclusive_reason":"approval_denied"}`)})

	res, err := NewGraphReadTool(store).Execute(ctx, json.RawMessage(`{"limit":1}`))
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.Contains(t, res.Output, "- open: 2")
	assert.Contains(t, res.Output, "- running: 1")
	assert.Contains(t, res.Output, "  - [aopen1] [open] 动作一", "未完成的动作逐条列出（从头取单页）")
	assert.Contains(t, res.Output, "（另有 2 条动作，传 kind=\"action\" 与 offset/limit 分页查看）", "翻页提示不含已完成的动作")
	assert.Contains(t, res.Output, "### 假设（待验证 1，已证伪 0，无定论 1")
	assert.Contains(t, res.Output, "### 已确认事实（共 3，以下列最新 1 条；传 kind=\"fact\" 分页查看更早条目）")
	assert.Contains(t, res.Output, "- 事实 q3")
	assert.NotContains(t, res.Output, "- 事实 q1", "超出单页的较早事实折叠")
}

// 动作明细按 include_completed 收放：只要未完成的时不列已完成的，完成的原因随行呈现；
// 指令不是 JSON 的动作如实写解析失败，不吞掉节点。
func TestGraphReadTool_ActionsListingHidesCompletedAndShowsReasons(t *testing.T) {
	store := explorationgraph.NewMemoryStore()
	ctx := WithTaskID(t.Context(), gapTask)
	completed := explorationgraph.StateCompleted
	reason := "命令超时被止损"

	seedGap(t, ctx, store, explorationgraph.Node{ID: "adone", Kind: core.KindAction, State: &completed,
		SourceType: explorationgraph.SourcePlanner, Content: []byte(`{"instruction":"已完成的动作"}`), StateReason: &reason})
	seedGap(t, ctx, store, explorationgraph.Node{ID: "abad", Kind: core.KindAction,
		SourceType: explorationgraph.SourcePlanner, Content: []byte(`这不是 JSON`)})

	tool := NewGraphReadTool(store)
	res, err := tool.Execute(ctx, json.RawMessage(`{"kind":"action","include_completed":false}`))
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.NotContains(t, res.Output, "已完成的动作", "include_completed=false 不列已完成的动作")

	res, err = tool.Execute(ctx, json.RawMessage(`{"kind":"action"}`))
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.Contains(t, res.Output, "已完成的动作（原因："+reason+"）")
	assert.Contains(t, res.Output, "（解析失败）")
}

// 入参的护栏：缺任务归属、参数不是 JSON、未知的类别都给模型可改写的报错；分页参数收敛到
// 约定区间；方向关闭类别与缺 statement 的渲染齐备。
func TestGraphReadTool_InputGuardsAndPageBounds(t *testing.T) {
	store := explorationgraph.NewMemoryStore()
	tool := NewGraphReadTool(store)

	res, err := tool.Execute(t.Context(), json.RawMessage(`{}`))
	require.NoError(t, err)
	assert.Equal(t, "task_id not in context", res.Error)

	ctx := WithTaskID(t.Context(), "t-gap-guards")
	res, err = tool.Execute(ctx, json.RawMessage(`{"node_id":`))
	require.NoError(t, err)
	assert.Contains(t, res.Error, "parse args")

	res, err = tool.Execute(ctx, json.RawMessage(`{"kind":"note"}`))
	require.NoError(t, err)
	assert.Contains(t, res.Error, "未知 kind")

	assert.Equal(t, 40, graphReadInput{}.pageLimit())
	assert.Equal(t, 100, graphReadInput{Limit: 500}.pageLimit())
	assert.Equal(t, 7, graphReadInput{Limit: 7}.pageLimit())
	assert.Equal(t, 0, graphReadInput{Offset: -3}.pageOffset())
	assert.Equal(t, 5, graphReadInput{Offset: 5}.pageOffset())

	assert.NotEmpty(t, tool.ShortDesc())
	assert.Equal(t, "无状态", nodeStateText(nil), "没有状态的节点（观察、结果）如实写无状态")
	assert.Equal(t, "已无必要", directionClosureLabel(explorationgraph.DirectionMoot))
	assert.Equal(t, "怪类别", directionClosureLabel("怪类别"), "未知方向关闭类别原样透出")

	// 缺 statement 的观察不进渲染（概览的事实清单与结果清单同一口径）。
	assert.Empty(t, renderStatements([]explorationgraph.Node{{Content: []byte(`{"no":1}`)}}))
	assert.Empty(t, renderFindings([]explorationgraph.Node{{Content: []byte(`{"no":1}`)}}))
}
