package distill

import (
	"errors"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/llmtest"
	"github.com/V3teran/liusha/internal/task"
)

// distillGraph 造一段收敛了的任务过程：根目标 + 一条走失败的动作（弯路）+ 它的观察。
func distillGraph(t *testing.T) *explorationgraph.Store {
	t.Helper()
	g := explorationgraph.NewMemoryStore()
	ctx := t.Context()
	failed := explorationgraph.StateFailed
	open := core.NodeStateOpen
	_, err := g.CreateNode(ctx, explorationgraph.Node{ID: "root", TaskID: "t", Kind: core.KindObjective,
		SourceType: explorationgraph.SourceUser, State: &open, Content: []byte(`{"goal":"摸清目标站"}`)})
	require.NoError(t, err)
	_, err = g.CreateNode(ctx, explorationgraph.Node{ID: "a1", TaskID: "t", Kind: core.KindAction,
		SourceType: explorationgraph.SourcePlanner, State: &failed,
		Content: []byte(`{"instruction":"用爆破字典撞后台"}`), StateReason: strPtr("字典耗尽仍未命中")})
	require.NoError(t, err)
	_, err = g.CreateNode(ctx, explorationgraph.Node{ID: "o1", TaskID: "t", Kind: core.KindObservation,
		SourceType: explorationgraph.SourceExecutor, Content: []byte(`{"category":"note","statement":"后台入口在 /admin"}`)})
	require.NoError(t, err)
	return g
}

func strPtr(s string) *string { return &s }

// 任务没有吃过亏（没有弯路）时不调模型：没有可沉淀的经验，沉淀以成功结束。
func TestDistillTask_NoDetourSkipsTheModel(t *testing.T) {
	s := &Service{graph: explorationgraph.NewMemoryStore(), tasks: statusReader{status: task.StatusCompleted}, logger: zerolog.Nop()}
	out, err := s.DistillTask(t.Context(), "t")
	require.NoError(t, err)
	assert.Zero(t, out.Total())
}

// 材料读不出来时交还错误，由队列重试——不能当成「没有弯路」把经验弄丢。
func TestDistillTask_CollectFailureIsReturned(t *testing.T) {
	s := &Service{
		graph:  failingGraph{Store: explorationgraph.NewMemoryStore(), failKind: core.KindAction},
		tasks:  statusReader{status: task.StatusCompleted},
		logger: zerolog.Nop(),
	}
	_, err := s.DistillTask(t.Context(), "t")
	require.ErrorContains(t, err, "采集材料")
}

// 图上没有根目标（目标节点缺失）时明确报错，不拿空目标去提炼。
func TestDistillTask_MissingRootObjectiveIsAnError(t *testing.T) {
	g := explorationgraph.NewMemoryStore()
	failed := explorationgraph.StateFailed
	_, err := g.CreateNode(t.Context(), explorationgraph.Node{ID: "a1", TaskID: "t", Kind: core.KindAction,
		State: &failed, Content: []byte(`{"instruction":"失败的事"}`)})
	require.NoError(t, err)
	s := &Service{graph: g, tasks: statusReader{status: task.StatusCompleted}, logger: zerolog.Nop()}
	_, err = s.DistillTask(t.Context(), "t")
	require.ErrorContains(t, err, "没有根目标")
}

// 提炼的模型调用失败：错误原样交还（队列重试），不当成「没有经验」。
func TestDistillTask_ModelFailureIsReturned(t *testing.T) {
	m := llmtest.New()
	m.Then(func(llmtest.Call) (llm.Response, error) { return llm.Response{}, errors.New("模型不可用") })
	s := &Service{graph: distillGraph(t), tasks: statusReader{status: task.StatusCompleted},
		router: m.Router(t), logger: zerolog.Nop()}
	_, err := s.DistillTask(t.Context(), "t")
	require.ErrorContains(t, err, "提炼经验")
}

// 提炼的输出解析不开（没有 lessons 输出对象）：按没有经验处理，沉淀以成功结束。
func TestDistillTask_UnparsableLessonOutputYieldsNothing(t *testing.T) {
	m := llmtest.New()
	m.Reply("这不是约定的输出形状")
	s := &Service{graph: distillGraph(t), tasks: statusReader{status: task.StatusCompleted},
		router: m.Router(t), logger: zerolog.Nop()}
	out, err := s.DistillTask(t.Context(), "t")
	require.NoError(t, err)
	assert.Zero(t, out.Total())
}

// 模型判读所有候选都不过证据门槛：同样按没有经验处理。
func TestDistillTask_LessonsBelowEvidenceGateYieldNothing(t *testing.T) {
	m := llmtest.New()
	m.Reply(`{"lessons":[{"title":"无凭无据","content":"凭空推断","scoped":false,"evidence":["M99"]}]}`)
	s := &Service{graph: distillGraph(t), tasks: statusReader{status: task.StatusCompleted},
		router: m.Router(t), logger: zerolog.Nop()}
	out, err := s.DistillTask(t.Context(), "t")
	require.NoError(t, err)
	assert.Zero(t, out.Total(), "引用不存在的材料的经验不过门槛")
}
