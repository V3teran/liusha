package planner

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
)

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

// graph_read 真正兑现摘要折叠时「用 graph_read 深挖」的指引：支持按类分页翻看已完成动作与
// 较早事实、按方向筛选、查单节点详情与上下游边、查看线索与假设证伪说明。
func TestGraphReadTool_OnDemandDeepInspection(t *testing.T) {
	store := explorationgraph.NewMemoryStore()
	ctx := WithTaskID(context.Background(), "t-read")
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
