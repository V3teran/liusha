//go:build integration

// consolidate 的整合编排（真知识库 + 按角色接统一假模型）：印证、修订、合并、改不动时回退
// 新增，以及「已改写过的条目不再按旧版本动」。词面检索兜底找近似条目，候选标题带上种子条目
// 的特征短语即可对上号。
package distill

import (
	"testing"

	"github.com/google/uuid"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/corpus"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/llmtest"
	"github.com/V3teran/liusha/internal/task"
)

// consolidateService 起一套整合器：真知识库（共享容器里的库）+ 按角色接统一假模型。
func consolidateService(t *testing.T, step llmtest.Step) (*Service, *corpus.Service, func() task.Task) {
	t.Helper()
	pool := dbtest.NewPgPool(t)
	t.Cleanup(pool.Close)
	cs := corpus.NewService(corpus.NewStore(pool), corpus.StaticModels(corpus.Models{}), nil, zerolog.Nop())
	m := llmtest.New()
	m.Then(step)
	s := &Service{router: m.Router(t), role: llm.CallDistill, corpus: cs, logger: zerolog.Nop()}
	// smokeTask 每次发一个真的任务行（印证与采用回执都挂在 task 外键上）。
	smokeTask := func() task.Task {
		id := uuid.NewString()
		dbtest.SeedTask(t, pool, id)
		return task.Task{ID: id}
	}
	return s, cs, smokeTask
}

// seedExisting 经真知识库造一条已有条目（Neighbors 按标题里的特征短语命中）。
func seedExisting(t *testing.T, cs *corpus.Service, title, content, source string) corpus.Entry {
	t.Helper()
	e, err := cs.Create(t.Context(), corpus.Draft{Title: title, Content: content, Source: source})
	require.NoError(t, err)
	return e
}

func decideStep(decisions string) llmtest.Step {
	content := `{"decisions":[` + decisions + `]}`
	return func(llmtest.Call) (llm.Response, error) {
		return llm.Response{Content: content, FinishReason: "stop"}, nil
	}
}

// 没有任何近似条目的候选全部按新增写入；结局账目与库一致。
func TestConsolidate_AddsWhenNothingIsClose(t *testing.T) {
	s, cs, smokeTask := consolidateService(t, decideStep(``))

	out, err := s.consolidate(t.Context(), smokeTask(), []Lesson{
		{Title: "全新做法甲", Content: "甲的正文"},
		{Title: "全新做法乙", Content: "乙的正文"},
	})
	require.NoError(t, err)
	assert.Equal(t, 2, out.Added)
	assert.Zero(t, out.Confirmed)
	page, err := cs.List(t.Context(), corpus.ListQuery{Limit: 50})
	require.NoError(t, err)
	assert.Len(t, page.Items, 2)
}

// 印证：候选与已有条目讲同一件事——不写入新条目，印证数加一。
func TestConsolidate_ConfirmsExistingEntry(t *testing.T) {
	s, cs, smokeTask := consolidateService(t, decideStep(
		`{"candidate":"C1","action":"confirm","targets":["E1"]}`))
	existing := seedExisting(t, cs, "绕过登录验证码的办法", "重新发送验证码请求。", corpus.SourceAgent)

	out, err := s.consolidate(t.Context(), smokeTask(), []Lesson{
		{Title: "绕过登录验证码的办法（实测有效）", Content: "再次实测：重新发送验证码请求。"},
	})
	require.NoError(t, err)
	assert.Equal(t, 1, out.Confirmed)
	assert.Zero(t, out.Added, "印证不写新条目")
	_, confirmations, err := cs.Get(t.Context(), existing.ID)
	require.NoError(t, err)
	assert.Len(t, confirmations, 1, "印证数加一")
}

// 修订：候选让已有条目更准——标题与正文被改写、仍是同一条。
func TestConsolidate_RevisesExistingEntry(t *testing.T) {
	s, cs, smokeTask := consolidateService(t, decideStep(
		`{"candidate":"C1","action":"revise","targets":["E1"],"title":"SQL 报错注入的步骤（修订）","content":"补充：仅当错误回显开启时适用。"}`))
	existing := seedExisting(t, cs, "SQL 报错注入的步骤", "构造单引号报错。", corpus.SourceAgent)

	out, err := s.consolidate(t.Context(), smokeTask(), []Lesson{
		{Title: "SQL 报错注入的步骤（补充适用条件）", Content: "构造单引号报错，仅当错误回显开启时适用。"},
	})
	require.NoError(t, err)
	assert.Equal(t, 1, out.Revised)
	got, _, err := cs.Get(t.Context(), existing.ID)
	require.NoError(t, err)
	assert.Equal(t, "SQL 报错注入的步骤（修订）", got.Title)
	assert.Equal(t, "补充：仅当错误回显开启时适用。", got.Content)
}

// 合并：候选与两条互相重复的条目讲同一件事——第一条保留、其余并入删除。
func TestConsolidate_MergesDuplicates(t *testing.T) {
	s, cs, smokeTask := consolidateService(t, decideStep(
		`{"candidate":"C1","action":"merge","targets":["E1","E2"],"title":"端口扫描的技巧（合并版）","content":"合并后的正文。"}`))
	first := seedExisting(t, cs, "端口扫描的技巧", "nmap 的常用参数。", corpus.SourceAgent)
	second := seedExisting(t, cs, "端口扫描的技巧补遗", "nmap 的速率调节。", corpus.SourceAgent)

	out, err := s.consolidate(t.Context(), smokeTask(), []Lesson{
		{Title: "端口扫描的技巧总结", Content: "nmap 的常用参数与速率调节。"},
	})
	require.NoError(t, err)
	assert.Equal(t, 1, out.Revised)
	assert.Equal(t, 1, out.Merged, "一条被并入删除")
	kept, _, err := cs.Get(t.Context(), first.ID)
	require.NoError(t, err)
	assert.Equal(t, "端口扫描的技巧（合并版）", kept.Title)
	_, _, err = cs.Get(t.Context(), second.ID)
	assert.Error(t, err, "被并入的条目已删除")
}

// 人工编写的条目不能被改写：候选改不动它，改为新增。
func TestConsolidate_ExpertEntryFallsBackToAdd(t *testing.T) {
	s, cs, smokeTask := consolidateService(t, decideStep(
		`{"candidate":"C1","action":"revise","targets":["E1"],"title":"不该出现的标题","content":"不该出现的正文"}`))
	expert := seedExisting(t, cs, "人工编写的口径", "以人工口径为准。", corpus.SourceExpert)

	out, err := s.consolidate(t.Context(), smokeTask(), []Lesson{
		{Title: "人工编写的口径（修订尝试）", Content: "以人工口径为准，补充细节。"},
	})
	require.NoError(t, err)
	assert.Equal(t, 1, out.Added, "改不动时回退新增")
	assert.Zero(t, out.Revised)
	got, _, err := cs.Get(t.Context(), expert.ID)
	require.NoError(t, err)
	assert.Equal(t, "人工编写的口径", got.Title, "专家条目保持原样")
}

// 场景不匹配的候选改不动通用条目（改写会把内容窄化到一个场景）：回退新增，新条目带场景。
func TestConsolidate_ScopeMismatchFallsBackToAdd(t *testing.T) {
	s, cs, smokeTask := consolidateService(t, decideStep(
		`{"candidate":"C1","action":"revise","targets":["E1"],"title":"不该出现的标题","content":"不该出现的正文"}`))
	generic := seedExisting(t, cs, "端口扫描的技巧", "nmap 的常用参数。", corpus.SourceAgent)

	tk := smokeTask()
	tk.Scenario = &task.Scenario{Code: "ctf"}
	out, err := s.consolidate(t.Context(), tk, []Lesson{
		{Title: "端口扫描的技巧（CTF 版）", Content: "CTF 里 nmap 的常用参数。", Scoped: true},
	})
	require.NoError(t, err)
	assert.Equal(t, 1, out.Added, "适用范围不同：回退新增")
	assert.Zero(t, out.Revised)
	got, _, err := cs.Get(t.Context(), generic.ID)
	require.NoError(t, err)
	assert.Nil(t, got.Scenario, "通用条目保持通用")
}

// 已被本次前面的候选改写过的条目，后面的候选不再按旧版本改写——按新增落一条。
func TestConsolidate_RewrittenEntryIsNotTouchedTwice(t *testing.T) {
	s, cs, smokeTask := consolidateService(t, decideStep(
		`{"candidate":"C1","action":"revise","targets":["E1"],"title":"SQL 报错注入的步骤（修订）","content":"修订后的正文。"},`+
			`{"candidate":"C2","action":"revise","targets":["E1"],"title":"SQL 报错注入的步骤（二次修订）","content":"第二次的正文。"}`))
	existing := seedExisting(t, cs, "SQL 报错注入的步骤", "构造单引号报错。", corpus.SourceAgent)

	out, err := s.consolidate(t.Context(), smokeTask(), []Lesson{
		{Title: "SQL 报错注入的步骤（补充适用条件）", Content: "构造单引号报错，仅当错误回显开启时适用。"},
		{Title: "SQL 报错注入的步骤（另一份补充）", Content: "另一份补充。"},
	})
	require.NoError(t, err)
	assert.Equal(t, 1, out.Revised, "只有第一次修订落定")
	assert.Equal(t, 1, out.Added, "第二条候选按新增落一条")
	got, _, err := cs.Get(t.Context(), existing.ID)
	require.NoError(t, err)
	assert.Equal(t, "SQL 报错注入的步骤（修订）", got.Title, "旧版本不再被动")
}

// generate 走真模型提炼候选经验，并按证据门槛过滤：编号对不上材料的引用作废、没有弯路为证的
// 不沉淀、超过上限的丢弃。
func TestGenerate_ExtractsLessonsThroughTheRealModelPath(t *testing.T) {
	m := llmtest.New()
	m.Then(func(llmtest.Call) (llm.Response, error) {
		content := `{"lessons":[
			{"title":"超时重试要带上限","content":"对目标侧的请求重试必须有上限。","evidence":["M1"]},
			{"title":"没有代价为证","content":"凭空总结。","evidence":[]},
			{"title":"引用不存在","content":"编号是编的。","evidence":["M9"]},
			{"title":"","content":"空标题不沉淀","evidence":["M1"]}
		]}`
		return llm.Response{Content: content, FinishReason: "stop"}, nil
	})
	s := &Service{router: m.Router(t), role: llm.CallDistill, logger: zerolog.Nop()}

	ms := []material{
		{ref: "M1", detour: true, text: "失败的动作：超时"},
		{ref: "M2", text: "坐实的结果：可用"},
	}
	kept, err := s.generate(t.Context(), "对 127.0.0.1 做最小探测", nil, ms)
	require.NoError(t, err)
	require.Len(t, kept, 1)
	assert.Equal(t, "超时重试要带上限", kept[0].Title)
	assert.Equal(t, []string{"M1"}, kept[0].Evidence)
}
