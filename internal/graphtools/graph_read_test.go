package graphtools

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
)

// graph_read 里被更正的事实仍列在事实清单里（旧值不删），但写明它已被更正、被谁更正，不再标线索；
// 执行者报告与前提不符的照样标出；概览不再把它列进「已确认事实」，只报条数。规划者与监察者读的是
// 同一份，此前事实的更正要在两份实现里各改一遍。
func TestGraphReadTool_MarksCorrectedFacts(t *testing.T) {
	store := explorationgraph.NewMemoryStore()
	ctx := WithTaskID(t.Context(), "t-corrected")
	seed := func(n explorationgraph.Node) {
		t.Helper()
		n.TaskID = "t-corrected"
		_, err := store.CreateNode(ctx, n)
		require.NoError(t, err)
	}
	old := explorationgraph.Node{ID: "f-old", Kind: core.KindObservation, SourceType: explorationgraph.SourceExecutor,
		Content:       []byte(`{"category":"access","statement":"admin 可以登录"}`),
		Lead:          &explorationgraph.LeadSpec{Next: "登录后台", Question: "有哪些模块", Potential: "一条主张"},
		FactCorrected: &explorationgraph.FactCorrection{ByObservationID: "f-new", Reason: "账户已被禁用", At: time.Now()},
	}
	seed(old)
	seed(explorationgraph.Node{ID: "f-new", Kind: core.KindObservation, SourceType: explorationgraph.SourceExecutor,
		Content: []byte(`{"category":"access","statement":"带原会话请求返回 401","premise_overturned":"管理员会话可以一直用"}`)})

	tool := NewGraphReadTool(store)
	res, err := tool.Execute(ctx, json.RawMessage(`{"kind":"fact"}`))
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.Contains(t, res.Output, "- [f-old] [access] [已被更正：账户已被禁用；更正者 [f-new]] admin 可以登录\n")
	assert.NotContains(t, res.Output, "[线索]", "被更正的事实上的线索已随更正关闭，不再标线索")
	assert.Contains(t, res.Output, "- [f-new] [access] 带原会话请求返回 401（执行者报告：与前提「管理员会话可以一直用」不符）\n")

	res, err = tool.Execute(ctx, json.RawMessage(`{"node_id":"f-old"}`))
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.Contains(t, res.Output, "- 已被更正：账户已被禁用；更正者 [f-new]\n")
	res, err = tool.Execute(ctx, json.RawMessage(`{"node_id":"f-new"}`))
	require.NoError(t, err)
	assert.Contains(t, res.Output, "- 执行者报告：与前提「管理员会话可以一直用」不符\n")

	res, err = tool.Execute(ctx, json.RawMessage(`{}`))
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.Contains(t, res.Output, "### 已被更正的事实（1 条，不再作依据；传 kind=\"fact\" 查看明细）")
	assert.Contains(t, res.Output, "带原会话请求返回 401")
	assert.NotContains(t, res.Output, "- admin 可以登录", "概览的已确认事实不列被更正的")
}

// 观察图状态的「已坐实结果」一节按结果的陈述（statement，与假设同名）渲染，优先级取节点层。
func TestRenderFindings_ShowsResultStatement(t *testing.T) {
	out := renderFindings([]explorationgraph.Node{{
		ID: "r1", Kind: core.KindResult, Priority: explorationgraph.PriorityHigh,
		Content: []byte(`{"statement":"接口 A 存在未鉴权读取"}`),
	}})
	if !strings.Contains(out, "[r1] [high] 接口 A 存在未鉴权读取") {
		t.Fatalf("应渲染坐实的结果:\n%s", out)
	}
}

// 概览里「待验证」的假设数把验证中的也算进去：评估者正在判定的那一条还没结论，漏掉它读者会
// 以为图上没有在验的主张、转身去重取。
func TestGraphReadTool_OverviewCountsVerifyingAsPending(t *testing.T) {
	store := explorationgraph.NewMemoryStore()
	ctx := WithTaskID(t.Context(), "t-verifying")
	for id, status := range map[string]explorationgraph.VerificationStatus{
		"h1": explorationgraph.VerificationPending,
		"h2": explorationgraph.VerificationVerifying,
		"h3": explorationgraph.VerificationConfirmed,
	} {
		n := explorationgraph.Node{ID: id, TaskID: "t-verifying", Kind: core.KindObservation,
			SourceType: explorationgraph.SourceExecutor, VerificationStatus: &status,
			Content: []byte(`{"category":"hypothesis","statement":"主张 ` + id + `"}`)}
		_, err := store.CreateNode(ctx, n)
		require.NoError(t, err)
	}

	res, err := NewGraphReadTool(store).Execute(ctx, json.RawMessage(`{}`))
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.Contains(t, res.Output, "### 假设（待验证 2，已证伪 0，无定论 0")
}

// graph_read 真正兑现摘要折叠时「用 graph_read 深挖」的指引：支持按类分页翻看已完成动作与
// 较早事实、按方向筛选、查单节点详情与上下游边、查看线索与假设证伪说明。
func TestGraphReadTool_OnDemandDeepInspection(t *testing.T) {
	store := explorationgraph.NewMemoryStore()
	ctx := WithTaskID(t.Context(), "t-read")
	open, done := explorationgraph.StateOpen, explorationgraph.StateCompleted
	refuted := explorationgraph.VerificationRefuted
	now := time.Now()

	seed := func(n explorationgraph.Node, edges ...explorationgraph.Edge) {
		t.Helper()
		n.TaskID = "t-read"
		for i := range edges {
			edges[i].TaskID, edges[i].CreatedAt = "t-read", now
		}
		require.NoError(t, store.CreateNodeWithEdges(ctx, n, edges))
	}
	seed(explorationgraph.Node{ID: "root", Kind: core.KindObjective, State: &open, SourceType: explorationgraph.SourceUser, Content: []byte(`{"description":"核查目标系统"}`)})
	seed(explorationgraph.Node{ID: "d1", Kind: core.KindObjective, State: &open, SourceType: explorationgraph.SourcePlanner, Content: []byte(`{"description":"排查权限边界"}`)})
	seed(explorationgraph.Node{ID: "a1", Kind: core.KindAction, State: &done, SourceType: explorationgraph.SourcePlanner, Content: []byte(`{"instruction":"步骤一：读配置"}`)},
		explorationgraph.Edge{SrcID: "d1", Rel: explorationgraph.RelGenerates, DstID: "a1"})
	seed(explorationgraph.Node{ID: "a2", Kind: core.KindAction, State: &done, SourceType: explorationgraph.SourcePlanner, Content: []byte(`{"instruction":"步骤二：查接口"}`)},
		explorationgraph.Edge{SrcID: "root", Rel: explorationgraph.RelGenerates, DstID: "a2"})
	seed(explorationgraph.Node{ID: "f1", Kind: core.KindObservation, SourceType: explorationgraph.SourceExecutor,
		Content: []byte(`{"category":"behavior","statement":"发现未文档化的内部入口"}`),
		Lead:    &explorationgraph.LeadSpec{Next: "核对入口权限", Question: "是否可匿名访问", Potential: "高价值暴露面"}},
		explorationgraph.Edge{SrcID: "a1", Rel: explorationgraph.RelGenerates, DstID: "f1"})
	seed(explorationgraph.Node{ID: "h1", Kind: core.KindObservation, SourceType: explorationgraph.SourceExecutor,
		VerificationStatus: &refuted, Content: []byte(`{"category":"hypothesis","statement":"疑似越权"}`),
		Metadata: []byte(`{"refute_reason":"claim_invalid","refute_detail":"对照与验证响应一致"}`)},
		explorationgraph.Edge{SrcID: "a1", Rel: explorationgraph.RelGenerates, DstID: "h1"})

	tool := NewGraphReadTool(store)

	// 1. 按类分页查看已完成动作（含指令原文与所属方向；挂在根目标下的动作不误标为方向）
	res, err := tool.Execute(ctx, json.RawMessage(`{"kind":"action","offset":0,"limit":10}`))
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.Contains(t, res.Output, "步骤一：读配置")
	assert.Contains(t, res.Output, "[方向:d1]")
	assert.Contains(t, res.Output, "步骤二：查接口")
	assert.NotContains(t, res.Output, "[方向:root]", "根目标不是派生方向，不能标为所属方向")

	res, err = tool.Execute(ctx, json.RawMessage(`{"kind":"action","direction_id":"d1","offset":0,"limit":10}`))
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.Contains(t, res.Output, "步骤一：读配置")
	assert.NotContains(t, res.Output, "步骤二：查接口", "按方向筛选只返回该方向下的动作")

	// 2. 查看线索明细（含三样）与假设明细（含反驳原因与评估说明）
	res, err = tool.Execute(ctx, json.RawMessage(`{"kind":"lead"}`))
	require.NoError(t, err)
	assert.Contains(t, res.Output, "待深挖")
	assert.Contains(t, res.Output, "核对入口权限")

	res, err = tool.Execute(ctx, json.RawMessage(`{"kind":"hypothesis"}`))
	require.NoError(t, err)
	assert.Contains(t, res.Output, "claim_invalid：对照与验证响应一致")

	// 3. 按 node_id 查单个节点的完整详情与上下游边
	res, err = tool.Execute(ctx, json.RawMessage(`{"node_id":"a1"}`))
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.Contains(t, res.Output, "上游来路")
	assert.Contains(t, res.Output, "排查权限边界")
	assert.Contains(t, res.Output, "下游产出与关联")
	assert.Contains(t, res.Output, "发现未文档化的内部入口")

	// 4. 无参调用返回含待深挖线索与假设统计的概览
	res, err = tool.Execute(ctx, json.RawMessage(`{}`))
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.Contains(t, res.Output, "待深挖线索 (1)")
	assert.Contains(t, res.Output, "已证伪 1")
}

// 模型引用节点时常只写编号的开头（实测 260 次调用里 14 次，另有把规则的编号当代号填的）：node_id 与
// direction_id 认本任务里唯一的前缀，相邻边按解析出的完整编号找；解析不了的给出怎么改写的说明，
// 不把数据库的报错交给模型。
func TestGraphReadTool_NodeByPrefix(t *testing.T) {
	store := explorationgraph.NewMemoryStore()
	ctx := WithTaskID(t.Context(), "t-prefix")
	done, open := explorationgraph.StateCompleted, explorationgraph.StateOpen
	now := time.Now()
	dir := "11111111-aaaa-4000-8000-000000000001"
	action := "22222222-bbbb-4000-8000-000000000002"
	sibling := "22222222-cccc-4000-8000-000000000003" // 与 action 共享前 8 位
	seed := func(n explorationgraph.Node, edges ...explorationgraph.Edge) {
		t.Helper()
		n.TaskID = "t-prefix"
		for i := range edges {
			edges[i].TaskID, edges[i].CreatedAt = "t-prefix", now
		}
		require.NoError(t, store.CreateNodeWithEdges(ctx, n, edges))
	}
	seed(explorationgraph.Node{ID: dir, Kind: core.KindObjective, State: &open, SourceType: explorationgraph.SourcePlanner, Content: []byte(`{"description":"排查权限边界"}`)})
	seed(explorationgraph.Node{ID: action, Kind: core.KindAction, State: &done, SourceType: explorationgraph.SourcePlanner, Content: []byte(`{"instruction":"步骤一：读配置"}`)},
		explorationgraph.Edge{SrcID: dir, Rel: explorationgraph.RelGenerates, DstID: action})
	seed(explorationgraph.Node{ID: sibling, Kind: core.KindAction, State: &done, SourceType: explorationgraph.SourcePlanner, Content: []byte(`{"instruction":"步骤二：查接口"}`)})
	tool := NewGraphReadTool(store)

	res, err := tool.Execute(ctx, json.RawMessage(`{"node_id":"22222222-bbbb"}`))
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.Contains(t, res.Output, "## 节点详情 ["+action+"]")
	assert.Contains(t, res.Output, "上游来路", "相邻边按解析出的完整编号找")
	assert.Contains(t, res.Output, "排查权限边界")

	res, err = tool.Execute(ctx, json.RawMessage(`{"kind":"action","direction_id":"11111111"}`))
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.Contains(t, res.Output, "步骤一：读配置")
	assert.NotContains(t, res.Output, "步骤二：查接口")

	for _, tc := range []struct{ args, want string }{
		{`{"node_id":"22222222"}`, "本任务里不止一个节点的编号以 22222222 开头，写全编号"},
		{`{"node_id":"H33"}`, "本任务里没有节点 H33（填完整编号，或编号开头至少 8 位）"},
		{`{"kind":"action","direction_id":"H33"}`, "direction_id：本任务里没有节点 H33（填完整编号，或编号开头至少 8 位）"},
	} {
		res, err := tool.Execute(ctx, json.RawMessage(tc.args))
		require.NoError(t, err)
		assert.Equal(t, tc.want, res.Error, tc.args)
	}
}

// 目标与方向清单：根目标与派生方向分别标注，已关闭的方向带关闭类别与理由（含监察者异议）；
// 已坐实结果清单按 renderFindings 呈现。
func TestGraphReadTool_ObjectivesResultsAndClosureLabels(t *testing.T) {
	store := explorationgraph.NewMemoryStore()
	ctx := WithTaskID(t.Context(), "t-obj")
	seed := func(n explorationgraph.Node) {
		t.Helper()
		n.TaskID = "t-obj"
		_, err := store.CreateNode(ctx, n)
		require.NoError(t, err)
	}
	open, completed := core.NodeStateOpen, core.NodeStateCompleted
	seed(explorationgraph.Node{ID: "root", Kind: core.KindObjective, SourceType: explorationgraph.SourceUser,
		State: &open, Content: []byte(`{"goal":"拿下内网"}`)})
	reached := explorationgraph.DirectionReached
	reason := "目标要查全，这个方向一个动作都没有"
	seed(explorationgraph.Node{ID: "dir-1", Kind: core.KindObjective, SourceType: explorationgraph.SourcePlanner,
		State: &completed, Content: []byte(`{"description":"从管理入口横向"}`),
		DirectionClosed: &explorationgraph.DirectionClosure{Kind: reached, Reason: reason}})
	seed(explorationgraph.Node{ID: "res-1", Kind: core.KindResult, SourceType: explorationgraph.SourceExecutor,
		Content: []byte(`{"statement":"admin 弱口令可登录"}`)})

	tool := NewGraphReadTool(store)
	res, err := tool.Execute(ctx, json.RawMessage(`{"kind":"objective"}`))
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.Contains(t, res.Output, "[root] [根目标·")
	assert.Contains(t, res.Output, "[dir-1] [方向·")
	assert.Contains(t, res.Output, "（达成："+reason+"）", "已关闭的方向带关闭类别与理由")
	assert.NotContains(t, res.Output, "监察者的异议")

	res, err = tool.Execute(ctx, json.RawMessage(`{"kind":"result"}`))
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.Contains(t, res.Output, "## 已坐实结果")
	assert.Contains(t, res.Output, "admin 弱口令可登录")

	// 关闭类别与理由的文案映射（rationale 用于时间线与规划摘要）。
	assert.Equal(t, "达成", directionClosureLabel(explorationgraph.DirectionReached))
	assert.Equal(t, "已走到头", directionClosureLabel(explorationgraph.DirectionExhausted))
	assert.Equal(t, "放弃", directionClosureLabel(explorationgraph.DirectionAbandoned))
	assert.Equal(t, "价值够不上一个动作", closureLabel(explorationgraph.ClosureNotWorth))
	assert.Equal(t, "超出任务目标", closureLabel(explorationgraph.ClosureOutOfScope))
	assert.Equal(t, "前提已证伪", closureLabel(explorationgraph.ClosurePremiseRefuted))
	assert.Equal(t, "已走到头", closureLabel(explorationgraph.ClosureExhausted))
	assert.Equal(t, "受阻", closureLabel(explorationgraph.ClosureBlocked))
	assert.Equal(t, "已无必要", closureLabel(explorationgraph.ClosureMoot))
	assert.Equal(t, "已有结论", closureLabel(explorationgraph.ClosureConcluded))
	assert.Equal(t, "干涸", closureLabel(explorationgraph.ClosureDry))
	assert.Equal(t, "被否决关闭", closureLabel(explorationgraph.ClosureVetoed))
	assert.Equal(t, "自定义类别", closureLabel("自定义类别"), "未知的类别原样透出")
}
