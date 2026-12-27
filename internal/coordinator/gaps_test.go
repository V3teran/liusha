package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/agent"
	"github.com/V3teran/liusha/internal/bus"
	"github.com/V3teran/liusha/internal/configstore"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/convstream"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/llmtest"
	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/skill"
	"github.com/V3teran/liusha/internal/worker"
)

// 循环入口的护栏：缺探索图或缺事件总线直接报错，不带着残缺的依赖起四个智能体。
func TestRun_GuardsNilDependencies(t *testing.T) {
	_, err := Run(t.Context(), &Deps{Logger: zerolog.Nop()}, "t", "")
	require.ErrorContains(t, err, "required")

	_, err = Run(t.Context(), &Deps{Graph: explorationgraph.NewMemoryStore(), Logger: zerolog.Nop()}, "t", "")
	require.Error(t, err, "缺事件总线也报错")
}

// 图上没有根目标（目标节点还没建）时明确报错，不起循环。
func TestRun_MissingRootObjectiveIsAnError(t *testing.T) {
	_, err := Run(t.Context(), &Deps{
		Graph: explorationgraph.NewMemoryStore(), EventBus: bus.New(t.Context()), Logger: zerolog.Nop(),
	}, "t", "")
	require.ErrorContains(t, err, "没有根目标")
}

// 成员名册的兜底：未知成员的配置回落为只带编号的空配置；没有显示名时以编号相称。
func TestAgentConfigs_Fallbacks(t *testing.T) {
	cfgs := agentConfigs{monitor: agent.Agent{Code: "monitor"}}
	assert.Equal(t, "monitor", cfgs.byCode("missing").Code, "未知成员回落为监察者的配置")
	assert.InDelta(t, 0.5, cfgs.ratio("missing", ContextRatios{Monitor: 0.5}), 0, "未知成员按监察者的占比")
	assert.Equal(t, "planner", named("", "planner"))
	assert.Equal(t, "显示名", named("code", "显示名"))
}

// 回应入口的护栏：缺装配、成员不是工作成员，都在入口处拒绝。
func TestRespond_Guards(t *testing.T) {
	err := Respond(t.Context(), &Deps{Logger: zerolog.Nop()}, worker.RespondRequest{})
	require.ErrorContains(t, err, "回应需要")

	err = Respond(t.Context(), &Deps{
		Conversations:  &conversation.Store{},
		EventPublisher: &convstream.Publisher{},
		Router:         &llm.Router{},
		CfgStore:       &configstore.Store{},
		Graph:          explorationgraph.NewMemoryStore(),
		BuildTools:     func(skill.Reader, []string) []registry.Tool { return nil },
		Logger:         zerolog.Nop(),
	}, worker.RespondRequest{Member: "路过的智能体"})
	require.ErrorContains(t, err, "不是工作成员")
}

// 智能体启停是幂等的：重复 Start 不重复起。
func TestAgentLifecycle_StartIsIdempotent(t *testing.T) {
	started := 0
	l := newAgentLifecycle(t.Context(), zerolog.Nop(), []agentSpec{
		{code: "x", start: func(context.Context) error { started++; return nil }},
	}, func(string, error) {})
	l.Start()
	l.Start()
	l.Stop()
	assert.Equal(t, 1, started, "第二次 Start 是 no-op")
}

// 时间线出口的直通与降级：没有会话、静默工具不另记调用与结果事件；落库或广播失败只记日志，
// 不影响工具调用本身。
func TestToolTimeline_PassthroughAndDegradedPaths(t *testing.T) {
	logger := zerolog.Nop()
	e := newToolTimelineEvents(&fakeTimelineWriter{}, &fakeTimelinePub{}, logger)
	calls := 0
	next := func(context.Context, registry.Tool, []byte) (registry.ToolResult, error) {
		calls++
		return registry.ToolResult{}, nil
	}
	_, err := e.interceptor("")(t.Context(), echoTool{}, nil, next)
	require.NoError(t, err)
	assert.Equal(t, 1, calls, "没有会话的调用直通")

	_, err = e.interceptor("c1")(t.Context(), echoQuietTool{}, nil, next)
	require.NoError(t, err)
	assert.Equal(t, 2, calls, "静默工具直通")

	failing := []*toolTimelineEvents{
		newToolTimelineEvents(&failingTimelineWriter{err: errors.New("库不可写")}, &fakeTimelinePub{}, logger),
		newToolTimelineEvents(&fakeTimelineWriter{}, &failingPublisher{err: errors.New("推送断了")}, logger),
	}
	for _, e := range failing {
		res, err := e.interceptor("c1")(t.Context(), echoTool{}, []byte(`{}`), func(context.Context, registry.Tool, []byte) (registry.ToolResult, error) {
			return registry.ToolResult{Output: "观测"}, nil
		})
		require.NoError(t, err)
		require.Equal(t, "观测", res.Output, "出口失败不改变工具调用交回的结果")
	}
}

type echoQuietTool struct{}

func (echoQuietTool) Name() string            { return "group_say" }
func (echoQuietTool) ShortDesc() string       { return "发言" }
func (echoQuietTool) Desc() string            { return "公开发言" }
func (echoQuietTool) Schema() json.RawMessage { return json.RawMessage(`{}`) }
func (echoQuietTool) Timeout() time.Duration  { return time.Second }
func (echoQuietTool) Execute(_ context.Context, _ json.RawMessage) (registry.ToolResult, error) {
	return registry.ToolResult{}, nil
}

type failingTimelineWriter struct{ err error }

func (w *failingTimelineWriter) AppendMessage(context.Context, string, conversation.Role, conversation.Kind, string, json.RawMessage) (conversation.Message, error) {
	return conversation.Message{}, w.err
}

type failingPublisher struct{ err error }

func (p *failingPublisher) PublishMessage(context.Context, string, any) error { return p.err }

// 压缩蒸馏经真路由（假模型）出纪要：输出去首尾空白；被裁前缀逐条截尾后仍装得下。
func TestCompactionDistill_RunsThroughTheRouter(t *testing.T) {
	m := llmtest.New()
	m.Reply("  纪要正文  ")
	d := newCompactionDistiller(m.Router(t), "t", "run-1", zerolog.Nop())
	long := strings.Repeat("旧历史", 3000)
	out, err := d.Distill(t.Context(), "executor", []llm.Message{
		{Role: llm.RoleUser, Content: long},
		{Role: llm.RoleAssistant, Content: "较新的结论"},
	}, "上一份纪要")
	require.NoError(t, err)
	assert.Equal(t, "纪要正文", out, "输出去首尾空白")
	require.Len(t, m.Calls(), 1)
	user := m.Calls()[0].LastUser()
	assert.Less(t, len(user), 50000, "蒸馏输入有总量上限")
	assert.Contains(t, user, "较新的结论", "紧邻尾部的最新被裁段保留")
	assert.Contains(t, user, "上一份纪要")
}

// 回应的依赖守卫是「任一缺失即拦」，不是「全部缺失才拦」：逐个置 nil 断言每一路都被
// 拦下——只测全空与全就绪两端时，守卫组合的漂移（|| 漂成 &&）不会被发现。
func TestRespond_GuardsEachDependency(t *testing.T) {
	full := func() *Deps {
		return &Deps{
			Conversations:  &conversation.Store{},
			EventPublisher: &convstream.Publisher{},
			Router:         &llm.Router{},
			CfgStore:       &configstore.Store{},
			Graph:          explorationgraph.NewMemoryStore(),
			BuildTools:     func(skill.Reader, []string) []registry.Tool { return nil },
			Logger:         zerolog.Nop(),
		}
	}
	for name, breakIt := range map[string]func(*Deps){
		"没有会话存储": func(d *Deps) { d.Conversations = nil },
		"没有事件发布": func(d *Deps) { d.EventPublisher = nil },
		"没有模型路由": func(d *Deps) { d.Router = nil },
		"没有配置存储": func(d *Deps) { d.CfgStore = nil },
		"没有图":    func(d *Deps) { d.Graph = nil },
		"没有工具装配": func(d *Deps) { d.BuildTools = nil },
	} {
		t.Run(name, func(t *testing.T) {
			d := full()
			breakIt(d)
			err := Respond(t.Context(), d, worker.RespondRequest{Member: "规划者"})
			require.ErrorContains(t, err, "回应需要")
		})
	}
}

// 装配的归一：负数预算归到 0（0 = 不限，不是「立即用尽」）；调用方给的任务状态轮询间隔
// 保留原值，只有没给（0）才用缺省。
func TestNewRunCoordinator_ConfigNormalized(t *testing.T) {
	c := newRunCoordinator(rulingConfig{TaskID: "t", MaxActions: -3, CheckInterval: 700 * time.Millisecond})
	assert.Equal(t, 0, c.maxActions, "负预算归 0（不限）")
	assert.Equal(t, 700*time.Millisecond, c.checkInterval, "调用方给的间隔保留")

	c = newRunCoordinator(rulingConfig{TaskID: "t"})
	assert.Equal(t, 5*time.Second, c.checkInterval, "没给间隔用缺省")
}
