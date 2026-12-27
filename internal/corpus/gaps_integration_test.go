//go:build integration

package corpus

import (
	"context"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/dbtest"
)

// 空查询是无效输入：给读者的检索与整合的近邻查询都拒绝，不拿空串去撞数据库。
func TestSearchAndNeighbors_RejectEmptyText(t *testing.T) {
	models, _, _ := semanticModels()
	s, _ := newService(t, models)

	_, err := s.Search(t.Context(), Query{Text: "   "})
	require.ErrorIs(t, err, ErrInvalid)

	_, err = s.Neighbors(t.Context(), "", Scope{}, 3)
	require.ErrorIs(t, err, ErrInvalid)
}

// 显式给定的条数照办：要几条给几条（默认值与封顶各有别的用例管）。
func TestSearch_HonorsExplicitLimit(t *testing.T) {
	models, _, _ := semanticModels()
	s, _ := newService(t, models)
	mustCreate(t, s, Draft{Title: "诱饵一", Content: "含诱饵的条目"})
	mustCreate(t, s, Draft{Title: "诱饵二", Content: "另一个含诱饵的条目"})
	mustCreate(t, s, Draft{Title: "无关", Content: "别的条目"})

	res, err := s.Search(t.Context(), Query{Text: "诱饵", Limit: 1})
	require.NoError(t, err)
	require.Len(t, res.Hits, 1)
}

// 场景改成空白按「改回通用」处理（不为空串立一条场景）。
func TestUpdate_BlankScenarioBecomesGeneral(t *testing.T) {
	models, _, _ := semanticModels()
	s, _ := newService(t, models)
	e := mustCreate(t, s, Draft{Title: "场景条目", Content: "内容", Scenario: ptr("web")})

	got, err := s.Update(t.Context(), e.ID, Patch{ScenarioSet: true, Scenario: ptr("  ")})
	require.NoError(t, err)
	assert.Nil(t, got.Scenario, "空白场景按通用处理")
}

// 改写的标题不合法（空白）时拒绝，条目保持原样。
func TestRevise_RejectsBlankTitle(t *testing.T) {
	models, _, _ := semanticModels()
	s, _ := newService(t, models)
	e := mustCreate(t, s, Draft{Title: "任务沉淀的条目", Content: "内容"})

	err := s.Revise(t.Context(), e, "   ", "新正文", "t1")
	require.ErrorIs(t, err, ErrInvalid)
}

// 合并的新文本不合法时拒绝。
func TestMerge_RejectsInvalidContent(t *testing.T) {
	models, _, _ := semanticModels()
	s, _ := newService(t, models)
	a := mustCreate(t, s, Draft{Title: "重复甲", Content: "同一件事：旧口令泄露"})
	b := mustCreate(t, s, Draft{Title: "重复乙", Content: "同一件事：旧口令仍在用"})

	err := s.Merge(t.Context(), a, []Entry{b}, "合并后的标题", "   ", "t1")
	require.ErrorIs(t, err, ErrInvalid)
}

// 向量化失败不挡写入：条目照常落库（向量稍后补齐），并告知健康灯语义检索降级。
func TestCreate_EmbedderFailureStillWritesAndReportsDegraded(t *testing.T) {
	models, e, _ := semanticModels()
	health := &fakeHealth{}
	s, _ := newServiceWithHealth(t, models, health)
	e.fail.Store(true)

	got, err := s.Create(t.Context(), Draft{Title: "降级写入", Content: "条目正文", Source: SourceAgent})
	require.NoError(t, err, "向量化失败不挡写入")
	assert.False(t, got.Indexed, "没算出向量就没有索引")
	assert.True(t, health.degraded, "向量化失败要告知健康灯")
}

type fakeHealth struct {
	degraded bool
	healthy  bool
}

func (h *fakeHealth) Degraded(context.Context, string) { h.degraded = true }
func (h *fakeHealth) Healthy(context.Context)          { h.healthy = true }

// 结算的空账什么都不做：没有结局可落与全是「未了结」都不写库。
func TestSettleAdoptions_EmptyOutcomesAreNoops(t *testing.T) {
	models, _, _ := semanticModels()
	s, _ := newService(t, models)
	ctx := t.Context()

	require.NoError(t, s.SettleAdoptions(ctx, "t-none", map[string]AdoptionOutcome{}))
	require.NoError(t, s.SettleAdoptions(ctx, "t-none", map[string]AdoptionOutcome{
		"a1": AdoptionUnresolved, "a2": AdoptionUnresolved,
	}))
}

// 改写与导入预览的输入护栏：改条目要合法标题；列表与分面拒绝不合法的查询。
func TestUpdateFacets_Guards(t *testing.T) {
	models, _, _ := semanticModels()
	s, _ := newService(t, models)
	e := mustCreate(t, s, Draft{Title: "条目", Content: "正文", Source: SourceAgent})

	_, err := s.Update(t.Context(), e.ID, Patch{Title: ptr("  ")})
	require.ErrorIs(t, err, ErrInvalid, "空白标题不合法")

	_, err = s.List(t.Context(), ListQuery{Source: "不合法"})
	require.Error(t, err, "不合法的来源过滤被拒")

	_, err = s.Facets(t.Context(), ListQuery{Source: "不合法"})
	require.Error(t, err, "分面同样拒绝")
}

// 向量化成功要告知健康灯恢复（降级过一次之后）。
func TestCreate_ReportsHealthyAfterEmbedding(t *testing.T) {
	models, e, _ := semanticModels()
	health := &fakeHealth{}
	s, _ := newServiceWithHealth(t, models, health)
	e.fail.Store(true)
	_, err := s.Create(t.Context(), Draft{Title: "先失败一次", Content: "条目", Source: SourceAgent})
	require.NoError(t, err)
	require.True(t, health.degraded)

	e.fail.Store(false)
	_, err = s.Create(t.Context(), Draft{Title: "再成功一次", Content: "另一条", Source: SourceAgent})
	require.NoError(t, err)
	assert.True(t, health.healthy, "向量化成功要告知健康灯")
}

// 补齐向量的三条护栏：没有配语义检索时无事可做；向量服务失败如实报错并降级；
// 向量服务给的条数不对也报错。
func TestIndexPending_Guards(t *testing.T) {
	ctx := t.Context()
	lexOnly, _ := newService(t, Models{})
	n, err := lexOnly.IndexPending(ctx)
	require.NoError(t, err)
	assert.Zero(t, n, "没有语义检索就没有待补的向量")

	health := &fakeHealth{}
	models, e, _ := semanticModels()
	s, _ := newServiceWithHealth(t, models, health)
	e.fail.Store(true)
	mustCreate(t, s, Draft{Title: "诱饵条目", Content: "正文", Source: SourceAgent}) // 向量化失败：条目待补
	_, err = s.IndexPending(ctx)
	require.ErrorContains(t, err, "补齐向量")
	assert.True(t, health.degraded)
}

// 检索结果可以订阅：工具交回的命中交给接收方留档；没有订阅者的调用不留存。
func TestSearchHitReporting(t *testing.T) {
	var got []Hit
	ctx := WithSearchHits(t.Context(), func(hits []Hit) { got = hits })
	ReportSearchHits(ctx, []Hit{{Score: 0.9}})
	require.Len(t, got, 1)
	assert.InDelta(t, 0.9, got[0].Score, 1e-9)

	ReportSearchHits(t.Context(), []Hit{{Score: 0.5}}) // 没有订阅者：不 panic
}

// 词面召回参与语义检索的合并：没建向量的条目靠字面召回也能出现在语义结果里。
func TestSearch_LexicalOnlyEntriesStillFoundUnderSemanticMode(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.NewPgPool(t)
	t.Cleanup(pool.Close)
	lexModels := Models{}
	current := lexModels
	store := NewStore(pool)
	s := NewService(store, func(context.Context) (Models, string) { return current, "" }, nil, zerolog.Nop())

	mustCreate(t, s, Draft{Title: "只有词面的条目", Content: "robots 协议的写法", Source: SourceAgent})

	e, r := &fakeEmbedder{}, &fakeReranker{}
	current = Models{Embedder: e, Reranker: r, EmbeddingModel: "fake-embed", RerankModel: "fake-rerank"}
	res, err := s.Search(ctx, Query{Text: "robots 协议"})
	require.NoError(t, err)
	assert.NotEmpty(t, res.Hits, "没建向量的条目经字面召回也能命中")
}

// 上下文已取消的检索如实交还取消：不静默退回字面检索装作没事。
func TestSearch_CanceledContextIsReturned(t *testing.T) {
	models, e, _ := semanticModels()
	s, _ := newService(t, models)
	e.fail.Store(true)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := s.Search(ctx, Query{Text: "诱饵"})
	require.Error(t, err)
}

// 上下文已取消的调用如实失败：存储层各读写的取消错误一路带出来（每条都是失败现场，
// 不许吞掉装成功）。空文档的导入预览无事可做。
func TestCanceledContext_FailsEveryPath(t *testing.T) {
	models, _, _ := semanticModels()
	s, _ := newService(t, models)
	ctx := t.Context()
	e := mustCreate(t, s, Draft{Title: "正常条目", Content: "正文", Source: SourceAgent})

	canceled, cancel := context.WithCancel(ctx)
	cancel()

	_, err := s.Status(canceled)
	require.Error(t, err)
	_, err = s.Create(canceled, Draft{Title: "取消", Content: "正文", Source: SourceAgent})
	require.Error(t, err)
	_, _, err = s.Get(canceled, e.ID)
	require.Error(t, err)
	_, err = s.List(canceled, ListQuery{})
	require.Error(t, err)
	_, err = s.Facets(canceled, ListQuery{})
	require.Error(t, err)
	_, err = s.Update(canceled, e.ID, Patch{Title: ptr("新标题")})
	require.Error(t, err)
	err = s.Revise(canceled, e, "新标题", "新正文", "t1")
	require.Error(t, err)
	err = s.Confirm(canceled, e.ID, "t1")
	require.Error(t, err)
	_, err = s.Delete(canceled, e.ID)
	require.Error(t, err)
	err = s.Exclusive(canceled, func(context.Context) error { return nil })
	require.Error(t, err, "拿不到写锁如实报错")
	_, err = s.IndexPending(canceled)
	require.Error(t, err)
	_, err = s.PreviewImport(canceled, []string{"# 一节\n正文"})
	require.Error(t, err)
	err = s.Adopt(canceled, "t1", "a1", "K1", nil)
	require.Error(t, err)
	_, err = s.Adoptions(canceled, e.ID)
	require.Error(t, err)
	_, err = s.AdoptionsOfTask(canceled, "t1")
	require.Error(t, err)
	err = s.SettleAdoptions(canceled, "t1", map[string]AdoptionOutcome{"a1": AdoptionSucceeded})
	require.Error(t, err)
	_, err = s.Neighbors(canceled, "查询文本", Scope{}, 3)
	require.Error(t, err)

	// 空文档预览不查库。
	sections, err := s.PreviewImport(ctx, nil)
	require.NoError(t, err)
	assert.Empty(t, sections)
}

// 向量服务交回的条数不对：补齐循环如实报错，不把缺的向量当成功写完。
func TestIndexPending_CountMismatchIsAnError(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	t.Cleanup(pool.Close)
	health := &fakeHealth{}
	bad := &wrongCountEmbedder{embed: mustRealEmbedder()}
	models := Models{Embedder: bad, Reranker: &fakeReranker{}, EmbeddingModel: "fake-embed", RerankModel: "fake-rerank"}
	s := NewService(NewStore(pool), StaticModels(models), health, zerolog.Nop())
	mustCreate(t, s, Draft{Title: "待补条目", Content: "正文", Source: SourceAgent})

	_, err := s.IndexPending(t.Context())
	require.ErrorContains(t, err, "期望")
}

// wrongCountEmbedder 查询向量化正常、条目向量化永远返回空（模拟坏掉的向量服务）。
type wrongCountEmbedder struct{ embed Embedder }

func (w *wrongCountEmbedder) EmbedQuery(ctx context.Context, text string) ([]float32, error) {
	return w.embed.EmbedQuery(ctx, text)
}

func (w *wrongCountEmbedder) EmbedPassage(context.Context, []string) ([][]float32, error) {
	return nil, nil
}

func mustRealEmbedder() Embedder {
	e, _, _ := semanticModels()
	return e.Embedder
}
