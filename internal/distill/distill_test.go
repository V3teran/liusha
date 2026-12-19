package distill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/task"
)

func texts(ms []material) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = m.ref + "|" + fmt.Sprint(m.detour) + "|" + m.text
	}
	return out
}

// 桶优先级：弯路全保优先，其后结果、事实、有产出的动作；预算耗尽后低优先级的桶让位并留痕；
// 编号按最终顺序。
func TestAssembleMaterials_PriorityAndNumbering(t *testing.T) {
	facts := make([]string, 400)
	for i := range facts {
		facts[i] = fmt.Sprintf("确认的事实：F%03d", i) + strings.Repeat("x", 80)
	}
	got := assembleMaterials([]string{"证伪的主张：H1"}, []string{"坐实的结果：R1"}, facts, []string{"有产出的动作：A1"})

	require.GreaterOrEqual(t, len(got), 3)
	assert.Equal(t, material{ref: "M1", detour: true, text: "证伪的主张：H1"}, got[0])
	assert.Equal(t, material{ref: "M2", text: "坐实的结果：R1"}, got[1])
	joined := strings.Join(texts(got), "\n")
	assert.Contains(t, joined, "F399", "桶内保留最新")
	assert.NotContains(t, joined, "F000")
	assert.NotContains(t, joined, "A1", "预算耗尽后低优先级的桶整体让位")
	last := got[len(got)-1]
	assert.Empty(t, last.ref)
	assert.Contains(t, last.text, "未列出")
}

func TestAssembleMaterials_TruncatesLongItems(t *testing.T) {
	got := assembleMaterials([]string{strings.Repeat("长", materialMaxRunes+50)})
	require.Len(t, got, 1)
	assert.LessOrEqual(t, len([]rune(got[0].text)), materialMaxRunes+len([]rune("…（截断）")))
	assert.True(t, hasDetour(got))
	assert.False(t, hasDetour(assembleMaterials(nil, []string{"坐实的结果：R"})))
}

func TestRenderMaterials(t *testing.T) {
	got := renderMaterials([]material{
		{ref: "M1", detour: true, text: "失败的动作：甲"},
		{ref: "M2", text: "确认的事实：乙"},
		{text: "（另有 3 条较早的材料因体量上限未列出）"},
	})
	assert.Equal(t, "[M1]【弯路】失败的动作：甲\n[M2] 确认的事实：乙\n（另有 3 条较早的材料因体量上限未列出）\n", got)
}

// 材料覆盖：证伪的主张（带原因与说明）、事实、结果；动作按结局分类——失败、被否决、做完却
// 没有产出的是弯路，有产出的附产出数；被中止与未结束的动作不入材料。
func TestCollect_ClassifiesTrajectory(t *testing.T) {
	ctx := context.Background()
	g := explorationgraph.NewMemoryStore()
	state := func(s explorationgraph.State) *explorationgraph.State { return &s }
	vstatus := func(v explorationgraph.VerificationStatus) *explorationgraph.VerificationStatus { return &v }
	reason := "超时"
	nodes := []explorationgraph.Node{
		{ID: "a-fail", Kind: core.KindAction, State: state(explorationgraph.StateFailed), StateReason: &reason, Content: json.RawMessage(`{"instruction":"失败的事"}`)},
		{ID: "a-rej", Kind: core.KindAction, State: state(explorationgraph.StateRejected), Content: json.RawMessage(`{"instruction":"不该做的事"}`)},
		{ID: "a-empty", Kind: core.KindAction, State: state(explorationgraph.StateCompleted), Content: json.RawMessage(`{"instruction":"白做的事"}`)},
		{ID: "a-yield", Kind: core.KindAction, State: state(explorationgraph.StateCompleted), Content: json.RawMessage(`{"instruction":"有用的事"}`)},
		{ID: "a-abort", Kind: core.KindAction, State: state(explorationgraph.StateAborted), Content: json.RawMessage(`{"instruction":"被收回的事"}`)},
		{ID: "a-open", Kind: core.KindAction, State: state(explorationgraph.StateOpen), Content: json.RawMessage(`{"instruction":"还没做的事"}`)},
		{ID: "o-fact", Kind: core.KindObservation, Content: json.RawMessage(`{"category":"entity","statement":"事实一"}`)},
		{ID: "o-fact2", Kind: core.KindObservation, Content: json.RawMessage(`{"category":"access","statement":"事实二"}`)},
		// 动作零观察完结时执行者会补一条 CategoryNote 执行总结，它不算有效产出——a-empty 仍须判为弯路。
		{ID: "o-fallback", Kind: core.KindObservation, Content: json.RawMessage(`{"category":"note","statement":"执行总结：未发现有效信息"}`)},
		{ID: "o-ref", Kind: core.KindObservation, VerificationStatus: vstatus(explorationgraph.VerificationRefuted),
			Content: json.RawMessage(`{"category":"hypothesis","statement":"错的主张"}`), Metadata: json.RawMessage(`{"refute_reason":"claim_invalid","refute_detail":"证据不足"}`)},
		{ID: "o-pend", Kind: core.KindObservation, VerificationStatus: vstatus(explorationgraph.VerificationPending), Content: json.RawMessage(`{"category":"hypothesis","statement":"待验证"}`)},
		{ID: "r1", Kind: core.KindResult, Content: json.RawMessage(`{"statement":"结果一"}`)},
	}
	producedBy := map[string]string{"o-fact": "a-yield", "o-fact2": "a-yield", "o-fallback": "a-empty", "o-ref": "a-fail"}
	for _, n := range nodes { // 动作在前：观察连同产出它的边一起写入
		n.TaskID = "t"
		var edges []explorationgraph.Edge
		if src, ok := producedBy[n.ID]; ok {
			edges = append(edges, explorationgraph.Edge{TaskID: "t", SrcID: src, Rel: explorationgraph.RelGenerates, DstID: n.ID})
		}
		require.NoError(t, g.CreateNodeWithEdges(ctx, n, edges))
	}

	s := &Service{graph: g, logger: zerolog.Nop()}
	ms, err := s.collect(ctx, "t")
	require.NoError(t, err)
	got := strings.Join(texts(ms), "\n")

	for _, want := range []string{
		"|true|证伪的主张：错的主张（原因：claim_invalid；说明：证据不足）",
		"|true|失败的动作：失败的事（原因：超时）",
		"|true|被否决的动作：不该做的事",
		"|true|没有任何产出的动作：白做的事",
		"|false|坐实的结果：结果一",
		"|false|确认的事实：事实一",
		"|false|有产出的动作（2 条观察）：有用的事",
	} {
		assert.Contains(t, got, want)
	}
	for _, absent := range []string{"被收回的事", "还没做的事", "待验证"} {
		assert.NotContains(t, got, absent)
	}
}

// 被规划层更正过的事实不再成立：不入材料（既不是走通的路，也不是走错的路），取而代之的那条
// 照常入。
func TestCollect_SkipsCorrectedFacts(t *testing.T) {
	ctx := context.Background()
	g := explorationgraph.NewMemoryStore()
	for _, n := range []explorationgraph.Node{
		{ID: "o-stale", TaskID: "t", Kind: core.KindObservation,
			Content:       json.RawMessage(`{"category":"access","statement":"旧事实"}`),
			FactCorrected: &explorationgraph.FactCorrection{ByObservationID: "o-fresh", Reason: "账户已被禁用", At: time.Now()}},
		{ID: "o-fresh", TaskID: "t", Kind: core.KindObservation, Content: json.RawMessage(`{"category":"access","statement":"新事实"}`)},
	} {
		_, err := g.CreateNode(ctx, n)
		require.NoError(t, err)
	}
	s := &Service{graph: g, logger: zerolog.Nop()}
	ms, err := s.collect(ctx, "t")
	require.NoError(t, err)
	got := strings.Join(texts(ms), "\n")
	assert.Contains(t, got, "确认的事实：新事实")
	assert.NotContains(t, got, "旧事实")
}

// 动作没做成是因为人不允许其中的操作：最近一次要先经人批准的调用被人驳回；被人否决的动作同理。
// 这些都不是弯路——那是人对一次操作的取舍，不是技术上走错了；人批准过却仍没做成的、监察者否决的
// 与没人驳回的失败动作照常算弯路。
func TestCollect_DeniedByHumanIsNoDetour(t *testing.T) {
	ctx := context.Background()
	g := explorationgraph.NewMemoryStore()
	open := explorationgraph.StateOpen
	for _, id := range []string{"a-denied", "a-denied-empty", "a-approved", "a-plain", "a-vetoed", "a-monitor-rejected"} {
		_, err := g.CreateNode(ctx, explorationgraph.Node{ID: id, TaskID: "t", Kind: core.KindAction, State: &open,
			Content: json.RawMessage(`{"instruction":"` + id + `"}`)})
		require.NoError(t, err)
	}
	ok, err := g.RejectAction(ctx, "t", "a-vetoed", explorationgraph.SourceUser, explorationgraph.RejectStep, "这一步不用做")
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = g.RejectAction(ctx, "t", "a-monitor-rejected", explorationgraph.SourceMonitor, explorationgraph.RejectStep, "与另一个动作重复")
	require.NoError(t, err)
	require.True(t, ok)
	for _, id := range []string{"a-denied", "a-denied-empty", "a-approved", "a-plain"} {
		ok, err := g.ClaimAction(ctx, "t", id, "run-1")
		require.NoError(t, err)
		require.True(t, ok)
	}
	// 三个动作各有一次调用被拦下：两次被驳回、一次被批准，之后由 run-2 重新认领、带着决定做完
	for id, approve := range map[string]bool{"a-denied": false, "a-denied-empty": false, "a-approved": true} {
		req, err := g.SuspendAction(ctx, "t", id, "run-1", approval.Draft{Suspension: approval.Suspension{
			Rule: approval.Rule{Code: "H1", Name: "写操作"}, Reason: "要提交表单",
			Call:       approval.Call{Tool: "echo", Arguments: json.RawMessage(`{"id":"` + id + `"}`)},
			Operations: []registry.Operation{{Tool: "echo", Fields: map[string]string{"id": id}}},
		}})
		require.NoError(t, err)
		require.NoError(t, g.DecideApprovalInMemory(ctx, req.ID, approval.Decision{Approve: approve, Note: "人的批注"}))
		ok, err = g.ClaimAction(ctx, "t", id, "run-2")
		require.NoError(t, err)
		require.True(t, ok)
	}

	finishes := []struct {
		id, run string
		to      explorationgraph.State
	}{
		{id: "a-denied", run: "run-2", to: explorationgraph.StateFailed},
		{id: "a-denied-empty", run: "run-2", to: explorationgraph.StateCompleted},
		{id: "a-approved", run: "run-2", to: explorationgraph.StateFailed},
		{id: "a-plain", run: "run-1", to: explorationgraph.StateFailed},
	}
	for _, f := range finishes {
		ok, err := g.FinishAction(ctx, "t", f.id, f.run, f.to, "执行者报告未能完成")
		require.NoError(t, err)
		require.True(t, ok)
	}

	s := &Service{graph: g, logger: zerolog.Nop()}
	ms, err := s.collect(ctx, "t")
	require.NoError(t, err)
	got := strings.Join(texts(ms), "\n")
	assert.Contains(t, got, "失败的动作：a-plain")
	assert.Contains(t, got, "失败的动作：a-approved", "人批准过的调用之后仍没做成，是技术上的弯路")
	assert.Contains(t, got, "被否决的动作：a-monitor-rejected", "监察者否决的是智能体自己走错了，照常算弯路")
	for _, id := range []string{"a-denied", "a-denied-empty", "a-vetoed"} {
		assert.NotContains(t, got, id+"\n")
		assert.NotContains(t, got, "："+id)
	}
}

func TestAdmit_EvidenceGate(t *testing.T) {
	ms := []material{
		{ref: "M1", detour: true, text: "证伪的主张：甲"},
		{ref: "M2", text: "坐实的结果：乙"},
	}
	lessons := []Lesson{
		{Title: "有弯路为证", Content: "正文", Scoped: true, Evidence: []string{"M1", "[M2]", "M9"}},
		{Title: "只引用走通的路", Content: "正文", Evidence: []string{"M2"}},
		{Title: "没有引用", Content: "正文"},
		{Title: "引用不存在", Content: "正文", Evidence: []string{"M7"}},
		{Title: " ", Content: "正文", Evidence: []string{"M1"}},
		{Title: "二", Content: "正文", Evidence: []string{"M1"}},
		{Title: "三", Content: "正文", Evidence: []string{"M1"}},
		{Title: "超出上限", Content: "正文", Evidence: []string{"M1"}},
	}

	kept, dropped := admit(lessons, ms, true)

	require.Len(t, kept, maxLessons)
	assert.Equal(t, Lesson{Title: "有弯路为证", Content: "正文", Scoped: true, Evidence: []string{"M1", "M2"}}, kept[0], "无效编号剔除")
	assert.Equal(t, []string{"有弯路为证", "二", "三"}, []string{kept[0].Title, kept[1].Title, kept[2].Title})
	assert.Len(t, dropped, 5)

	kept, _ = admit(lessons[:1], ms, false)
	assert.False(t, kept[0].Scoped, "没有任务场景时一律为通用")
}

// failingGraph 读某一类节点时失败（模拟存储故障或取消）。
type failingGraph struct {
	*explorationgraph.Store
	failKind core.NodeKind
}

func (g failingGraph) ListNodesByKind(ctx context.Context, taskID string, kind core.NodeKind) ([]explorationgraph.Node, error) {
	if kind == g.failKind {
		return nil, errors.New("读失败")
	}
	return g.Store.ListNodesByKind(ctx, taskID, kind)
}

// 材料没采全不得当成「没有弯路」：唯一的弯路恰好在读失败的那一类里时，沉淀会以成功结束、
// 队列不再重试，这次的经验永久丢失。采集失败交还错误，由队列重试。
func TestCollect_ReadFailureIsAnError(t *testing.T) {
	for _, kind := range []core.NodeKind{core.KindObservation, core.KindResult, core.KindAction} {
		s := &Service{graph: failingGraph{Store: explorationgraph.NewMemoryStore(), failKind: kind}, logger: zerolog.Nop()}
		_, err := s.collect(context.Background(), "t")
		assert.Error(t, err, "读 %s 失败应报错", kind)
	}
}

// statusReader 返回给定状态的任务。
type statusReader struct{ status task.Status }

func (r statusReader) GetByID(_ context.Context, id string) (task.Task, error) {
	return task.Task{ID: id, Status: r.status}, nil
}

// 排队期间任务被续接（重开）或又被终止：沉淀的前提「任务自然收敛」已不成立，图上是一段
// 没有收敛的过程，不提炼、不调模型（Service 没装 router，调了即 panic）。
func TestDistillTask_SkipsTaskNoLongerCompleted(t *testing.T) {
	g := explorationgraph.NewMemoryStore()
	failed := explorationgraph.StateFailed
	require.NoError(t, g.CreateNodeWithEdges(context.Background(), explorationgraph.Node{
		ID: "a", TaskID: "t", Kind: core.KindAction, State: &failed, Content: json.RawMessage(`{"instruction":"失败的事"}`),
	}, nil))
	for _, st := range []task.Status{task.StatusActive, task.StatusAborted} {
		s := &Service{graph: g, tasks: statusReader{status: st}, logger: zerolog.Nop()}
		out, err := s.DistillTask(context.Background(), "t")
		require.NoError(t, err, st)
		assert.Zero(t, out.Total(), st)
	}
}
