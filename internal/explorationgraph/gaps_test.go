package explorationgraph

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/framework/core"
)

// 元数据合并是浅合并（传入键覆盖、未提及键保留），与 PostgreSQL 的 jsonb || 对齐；
// 目标不存在与补丁不是 JSON 对象都如实报错。
func TestUpdateNodeMetadata_MergesShallowly(t *testing.T) {
	s := NewMemoryStore()
	ctx := t.Context()
	_, err := s.CreateNode(ctx, Node{ID: "n1", TaskID: "t", Kind: core.KindAction,
		Content: []byte(`{}`), Metadata: []byte(`{"kept":"旧值","overridden":"旧值"}`)})
	require.NoError(t, err)

	require.NoError(t, s.UpdateNodeMetadata(ctx, "n1", []byte(`{"overridden":"新值","added":1}`)))
	n, err := s.GetNode(ctx, "n1")
	require.NoError(t, err)
	var md map[string]any
	require.NoError(t, json.Unmarshal(n.Metadata, &md))
	assert.Equal(t, "旧值", md["kept"], "未提及的键保留")
	assert.Equal(t, "新值", md["overridden"])
	assert.InDelta(t, float64(1), md["added"], 0)

	require.Error(t, s.UpdateNodeMetadata(ctx, "没有这个节点", []byte(`{"k":1}`)), "目标不存在报错")
	require.Error(t, s.UpdateNodeMetadata(ctx, "n1", []byte(`不是 JSON`)), "补丁不是 JSON 对象报错")
}

// 任务状态同步的护栏：没有任务无事可做；未知状态拒绝。
func TestSyncWithTask_Guards(t *testing.T) {
	require.NoError(t, SyncWithTask(t.Context(), nil, nil, TaskActive))
	require.ErrorContains(t, SyncWithTask(t.Context(), nil, []string{"x"}, TaskStatus("进行中")), "未知任务状态")
}

// 节点上的读取函数对残缺内容如实返回空：非目标节点、空内容、不是 JSON 的内容都不给出错
// 的字段值，也不炸。
func TestNodeReaders_TolerateMalformedContent(t *testing.T) {
	nonObjective := Node{ID: "a", Kind: core.KindAction, Content: []byte(`{"description":"动作不是目标"}`)}
	assert.Empty(t, nonObjective.Goal())

	badContent := Node{ID: "o", Kind: core.KindObservation, Content: []byte(`这不是 JSON`)}
	assert.Empty(t, badContent.Goal())
	assert.Empty(t, badContent.Category())
	assert.Empty(t, badContent.Statement())
	assert.Empty(t, badContent.OverturnedNote())

	empty := Node{ID: "o2", Kind: core.KindObservation}
	assert.Empty(t, empty.Category())
	assert.Empty(t, empty.Statement())
}

// 复杂度归一认两端的词，不认识的归中档。
func TestNormalizeComplexity(t *testing.T) {
	assert.Equal(t, ComplexitySimple, NormalizeComplexity(" Trivial "))
	assert.Equal(t, ComplexityComplex, NormalizeComplexity("EXTREME"))
	assert.Equal(t, ComplexityModerate, NormalizeComplexity("看不懂的词"))
}

// 序列化的兜底：序列化不开的值回空对象，节点写入不被阻塞。
func TestMustJSON_UnmarshalableFallsBackToEmptyObject(t *testing.T) {
	assert.JSONEq(t, `{}`, string(MustJSON(map[string]any{"k": make(chan int)})))
	assert.JSONEq(t, `{"k":1}`, string(MustJSON(map[string]any{"k": 1})))
}

// 批量认领假设按限额抢占 pending：认领过的不再重复认领，不是假设的节点跳过。
func TestClaimPendingHypotheses_MemoryBatch(t *testing.T) {
	s := NewMemoryStore()
	ctx := t.Context()
	pending := VerificationPending
	for _, id := range []string{"h1", "h2", "h3"} {
		_, err := s.CreateNode(ctx, Node{ID: id, TaskID: "t", Kind: core.KindObservation,
			VerificationStatus: &pending, Content: []byte(`{"category":"hypothesis","statement":"主张` + id + `"}`)})
		require.NoError(t, err)
	}
	_, err := s.CreateNode(ctx, Node{ID: "f1", TaskID: "t", Kind: core.KindObservation,
		Content: []byte(`{"category":"access","statement":"事实"}`)})
	require.NoError(t, err)

	claimed, err := s.ClaimPendingHypotheses(ctx, "t", "run-1", 2)
	require.NoError(t, err)
	require.Len(t, claimed, 2, "至多认领限额条")
	for _, n := range claimed {
		require.NotNil(t, n.VerificationStatus)
		assert.Equal(t, VerificationVerifying, *n.VerificationStatus)
		assert.Equal(t, "run-1", n.VerifyClaimedBy)
	}

	// 剩下的一条归下一个 run；再领一轮已经没有 pending。
	claimed, err = s.ClaimPendingHypotheses(ctx, "t", "run-2", 2)
	require.NoError(t, err)
	require.Len(t, claimed, 1)
	assert.Equal(t, "run-2", claimed[0].VerifyClaimedBy)

	claimed, err = s.ClaimPendingHypotheses(ctx, "t", "run-3", 2)
	require.NoError(t, err)
	assert.Empty(t, claimed)
}

// 动作认领按派发先后取：用户指派的先于规划者排的；同批同先后的按编号破平；宽度占满后
// 不再认领。
func TestClaimNextAction_MemoryDispatchOrder(t *testing.T) {
	s := NewMemoryStore()
	ctx := t.Context()
	open := StateOpen
	same := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	seedAction := func(id string, st *State, source SourceType) {
		t.Helper()
		_, err := s.CreateNode(ctx, Node{ID: id, TaskID: "t", Kind: core.KindAction, State: st,
			SourceType: source, Content: []byte(`{"instruction":"` + id + `"}`), CreatedAt: same})
		require.NoError(t, err)
	}
	seedAction("b-planned", &open, SourcePlanner)
	seedAction("a-assigned", &open, SourceUser)
	seedAction("c-nostate", nil, SourcePlanner) // 没有状态的动作不参与派发

	got, err := s.ClaimNextAction(ctx, "t", "run-1", ClaimLimits{Width: 2})
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "a-assigned", got.ID, "用户指派的先认领")

	got, err = s.ClaimNextAction(ctx, "t", "run-1", ClaimLimits{Width: 2})
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "b-planned", got.ID, "第二个认领规划者排的（同先后的按编号破平）")

	// 宽度已满：没有可认领的，交回 nil。
	got, err = s.ClaimNextAction(ctx, "t", "run-1", ClaimLimits{Width: 2})
	require.NoError(t, err)
	assert.Nil(t, got)
}

// 验证审计链需要池后端：内存后端如实在入口拒绝，读路径按内存日志返回。
func TestVerificationAudit_MemoryGuards(t *testing.T) {
	s := NewMemoryStore()
	ctx := t.Context()
	_, err := s.RecordVerification(ctx, Verification{TaskID: "t", NodeID: "h1"})
	require.ErrorContains(t, err, "requires a pool-backed store")
	_, err = s.ConfirmingVerification(ctx, "r1")
	require.ErrorContains(t, err, "requires a pool-backed store")

	_, err = s.ListVerificationsByTask(ctx, "", 0)
	require.ErrorContains(t, err, "task_id is required", "空任务读不出审计（守卫先于读取）")

	rows, err := s.ListVerificationsByTask(ctx, "t", 0)
	require.NoError(t, err)
	assert.Empty(t, rows, "没有记录的审计链为空")

	_, _, err = s.LatestVerificationOf(ctx, "t", "h1", VerificationConfirmed)
	require.NoError(t, err, "没有记录时 ok=false 而不是报错")
}

// 假设落定的入参护栏：缺编号、缺归属、缺认领者、缺结论标记都在入口拒绝，不落半条审计。
func TestSettleHypothesis_InputGuards(t *testing.T) {
	s := NewMemoryStore()
	ctx := t.Context()
	base := HypothesisSettlement{
		Verification: Verification{ID: "v-1", TaskID: "t", NodeID: "h-1", Outcome: VerificationConfirmed, CreatedAt: time.Now()},
		ClaimedBy:    "run-1",
		Mark:         map[string]interface{}{"verification_status": "confirmed"},
	}
	require.ErrorContains(t, s.SettleHypothesis(ctx, func() HypothesisSettlement { b := base; b.Verification.ID = ""; return b }()), "id")
	require.ErrorContains(t, s.SettleHypothesis(ctx, func() HypothesisSettlement { b := base; b.Verification.TaskID = ""; return b }()), "task_id")
	require.ErrorContains(t, s.SettleHypothesis(ctx, func() HypothesisSettlement { b := base; b.Verification.NodeID = ""; return b }()), "node_id")
	require.ErrorContains(t, s.SettleHypothesis(ctx, func() HypothesisSettlement { b := base; b.ClaimedBy = ""; return b }()), "claimed_by")
	require.ErrorContains(t, s.SettleHypothesis(ctx, func() HypothesisSettlement { b := base; b.Mark = nil; return b }()), "mark")
}

// 批量认领的限额护栏：限额不为正时无事可做。
func TestClaimPendingHypotheses_NonPositiveLimitIsNoop(t *testing.T) {
	s := NewMemoryStore()
	claimed, err := s.ClaimPendingHypotheses(t.Context(), "t", "run-1", 0)
	require.NoError(t, err)
	assert.Empty(t, claimed)
	claimed, err = s.ClaimPendingHypotheses(t.Context(), "t", "run-1", -3)
	require.NoError(t, err)
	assert.Empty(t, claimed)
}
