package corpus

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/rs/zerolog"
)

// ModelSource 在每次操作时取当前语义检索模型。密钥是运行期可变的（存库热改、跨进程失效），
// 所以不做进构造函数：每个操作都现取，配置后下一次操作即按新状态执行。
// 零值 Models = 语义检索不可用（退回字面检索）；reason 是不可用原因，未配置返回空串——
// 那是常态而非故障，非空时透出到 Status 供页面提示（如密文解不开）。
type ModelSource func(ctx context.Context) (Models, string)

// StaticModels 把固定模型包成 ModelSource（测试用：生产装配按次现取，见 ModelSource）。
func StaticModels(m Models) ModelSource {
	return func(context.Context) (Models, string) { return m, "" }
}

// SemanticHealth 记录语义检索最近一次尝试的结果：失败时上报降级原因，恢复时清除。
// 实现方负责跨进程可见与过期（Redis 记录，见 retrievalstatus）；nil = 不上报（单测）。
// 上报绝不阻塞检索：实现方自己吞掉存储故障。
type SemanticHealth interface {
	Degraded(ctx context.Context, reason string)
	Healthy(ctx context.Context)
}

// Service 是知识库的唯一入口：检索、增删改、印证与向量补齐。
type Service struct {
	store  *Store
	source ModelSource
	health SemanticHealth
	logger zerolog.Logger
}

// NewService 构造知识库服务。来源当前不可用（零值模型）时只做字面检索、写入不生成向量；
// 不阻塞主流程——知识库永远不挡对话与任务。health 非 nil 时，语义调用的成败会上报
// （任务运行中密钥失效，知识库页的检索方式标识据此显示降级）。
func NewService(store *Store, source ModelSource, health SemanticHealth, logger zerolog.Logger) *Service {
	return &Service{store: store, source: source, health: health, logger: logger.With().Str("component", "corpus").Logger()}
}

// current 取当前模型与不可用原因。
func (s *Service) current(ctx context.Context) (Models, string) { return s.source(ctx) }

// Status 是知识库的检索能力与索引覆盖情况。
type Status struct {
	Mode Mode
	// Unavailable 是语义检索不可用且非「未配置」时的原因（如密文解不开）；未配置为空——
	// 页面据此区分「去配置」与「配置有问题」两种提示。
	Unavailable    string
	EmbeddingModel string // 语义模式下启用的向量模型
	RerankModel    string // 语义模式下启用的重排模型
	Index          IndexStats
}

// Status 返回检索能力与索引覆盖情况。
func (s *Service) Status(ctx context.Context) (Status, error) {
	models, reason := s.current(ctx)
	st, err := s.store.indexStats(ctx, vectorSpace(models))
	if err != nil {
		return Status{}, err
	}
	out := Status{Mode: ModeLexical, Unavailable: reason, Index: st}
	if models.Semantic() {
		out.Mode = ModeSemantic
		out.EmbeddingModel, out.RerankModel = models.EmbeddingModel, models.RerankModel
	}
	return out, nil
}

// Search 检索给读者用的知识：按相关度门槛过滤，宁可返回空。语义检索出故障时退回字面检索并在
// 结果里注明（调用方取消除外）。
func (s *Service) Search(ctx context.Context, q Query) (Result, error) {
	res, err := s.rank(ctx, q.Text, q.Scope)
	if err != nil {
		return Result{}, err
	}
	threshold := minRelevance
	if res.Mode == ModeLexical {
		threshold = minCoverage
	}
	res.Threshold = threshold
	res.Hits = keep(res.Hits, threshold, q.limit())
	space := s.space(ctx)
	for i := range res.Hits {
		res.Hits[i].Entry = indexedIn(space, res.Hits[i].Entry)
	}
	return res, nil
}

// Neighbors 取与 text 最接近的 k 条已有知识，不设相关度门槛：供收尾整合判断候选经验是新增、
// 印证还是合并。两种用途的代价相反——给读者的检索多一条无关条目会占上下文、误导判断，要精确；
// 整合多给一条近邻只是让判定多看一眼，漏掉一条重复就会重复写入，要召回。标定显示以经验全文
// 为查询时，重复条目与其余条目的分数重叠很大（重复条目最低 0.21），却几乎都排在前 3 名。
func (s *Service) Neighbors(ctx context.Context, text string, scope Scope, k int) ([]Entry, error) {
	res, err := s.rank(ctx, text, scope)
	if err != nil {
		return nil, err
	}
	hits := keep(res.Hits, 0, k)
	out := make([]Entry, len(hits))
	for i, h := range hits {
		out[i] = h.Entry
	}
	return out, nil
}

// rank 按当前检索方式给可见范围内的候选排序（全部候选，不过滤）。
func (s *Service) rank(ctx context.Context, text string, scope Scope) (Result, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Result{}, fmt.Errorf("%w：检索内容不能为空", ErrInvalid)
	}
	models, _ := s.current(ctx)
	if models.Semantic() {
		hits, err := s.store.rankSemantic(ctx, models, text, scope)
		if err == nil {
			if s.health != nil {
				s.health.Healthy(ctx)
			}
			return Result{Mode: ModeSemantic, Hits: hits}, nil
		}
		if ctx.Err() != nil {
			return Result{}, err
		}
		if s.health != nil {
			s.health.Degraded(ctx, err.Error())
		}
		s.logger.Warn().Err(err).Msg("语义检索失败，本次退回字面检索")
		hits, lexErr := s.store.recallLexical(ctx, text, scope, recallSize)
		if lexErr != nil {
			return Result{}, errors.Join(err, lexErr)
		}
		return Result{Mode: ModeLexical, Fallback: err.Error(), Hits: hits}, nil
	}
	hits, err := s.store.recallLexical(ctx, text, scope, recallSize)
	if err != nil {
		return Result{}, err
	}
	return Result{Mode: ModeLexical, Hits: hits}, nil
}

// vectorSpace 是 models 的向量空间标识（算向量的模型名）；语义检索不可用为空。
func vectorSpace(m Models) string {
	if !m.Semantic() {
		return ""
	}
	return m.EmbeddingModel
}

// space 是当前的向量空间（见 vectorSpace）。
func (s *Service) space(ctx context.Context) string {
	m, _ := s.current(ctx)
	return vectorSpace(m)
}

// indexedIn 标出条目在向量空间 space 里是否已建好索引（Entry.Indexed）。
func indexedIn(space string, e Entry) Entry {
	e.Indexed = space != "" && e.vectorModel == space
	return e
}

// embed 为条目文本生成向量，连同算它的模型；语义检索当前不可用返回零值。失败只记日志、返回
// 零值——条目照常写入，向量由 IndexPending 补齐。
func (s *Service) embed(ctx context.Context, text string) vector {
	models, _ := s.current(ctx)
	if !models.Semantic() {
		return vector{}
	}
	vecs, err := models.Embedder.EmbedPassage(ctx, []string{text})
	if err != nil || len(vecs) != 1 {
		if s.health != nil && err != nil {
			s.health.Degraded(ctx, err.Error())
		}
		s.logger.Warn().Err(err).Msg("知识条目向量化失败，先写入、稍后补齐")
		return vector{}
	}
	if s.health != nil {
		s.health.Healthy(ctx)
	}
	return vector{values: vecs[0], model: models.EmbeddingModel}
}

// Create 写入一条新知识。正文已存在返回 ErrDuplicate。
func (s *Service) Create(ctx context.Context, d Draft) (Entry, error) {
	d, err := d.Normalize()
	if err != nil {
		return Entry{}, err
	}
	e, err := s.store.insert(ctx, d, s.embed(ctx, Text(d.Title, d.Content)))
	if err != nil {
		return Entry{}, err
	}
	return indexedIn(s.space(ctx), e), nil
}

// Get 读取一条知识与印证过它的任务。
func (s *Service) Get(ctx context.Context, id string) (Entry, []Confirmation, error) {
	e, err := s.store.get(ctx, id)
	if err != nil {
		return Entry{}, nil, err
	}
	cs, err := s.store.confirmations(ctx, id)
	if err != nil {
		return Entry{}, nil, err
	}
	return indexedIn(s.space(ctx), e), cs, nil
}

// Page 是一页列表。
type Page struct {
	Items []Entry
	Total int
}

// List 列出知识（按更新时间倒序）。
func (s *Service) List(ctx context.Context, q ListQuery) (Page, error) {
	if err := q.Validate(); err != nil {
		return Page{}, err
	}
	items, total, err := s.store.list(ctx, q)
	if err != nil {
		return Page{}, err
	}
	space := s.space(ctx)
	for i := range items {
		items[i] = indexedIn(space, items[i])
	}
	return Page{Items: items, Total: total}, nil
}

// Facets 返回列表筛选项的分面计数。
func (s *Service) Facets(ctx context.Context, q ListQuery) (Facets, error) {
	if err := q.Validate(); err != nil {
		return Facets{}, err
	}
	return s.store.facets(ctx, q)
}

// Patch 是人工对条目的修改；nil 字段不改。ScenarioSet 为真时把场景改为 Scenario（nil = 通用）。
type Patch struct {
	Title       *string
	Content     *string
	Scenario    *string
	ScenarioSet bool
}

// Update 应用人工修改。改了标题或正文，条目即为人工内容（source = expert），此后收尾整合
// 只能印证、不再改写它；只改场景不改变作者。
func (s *Service) Update(ctx context.Context, id string, p Patch) (Entry, error) {
	cur, err := s.store.get(ctx, id)
	if err != nil {
		return Entry{}, err
	}
	f := fields{Title: cur.Title, Content: cur.Content, Scenario: cur.Scenario, Source: cur.Source}
	if p.Title != nil {
		f.Title = strings.TrimSpace(*p.Title)
	}
	if p.Content != nil {
		f.Content = strings.TrimSpace(*p.Content)
	}
	if p.ScenarioSet {
		f.Scenario = p.Scenario
		if f.Scenario != nil && strings.TrimSpace(*f.Scenario) == "" {
			f.Scenario = nil
		}
	}
	if err := validate(f.Title, f.Content); err != nil {
		return Entry{}, err
	}
	textChanged := f.Title != cur.Title || f.Content != cur.Content
	var vec vector
	if textChanged {
		f.Source = SourceExpert
		vec = s.embed(ctx, Text(f.Title, f.Content))
	}
	if err := s.store.updateIf(ctx, id, cur.UpdatedAt, f, textChanged, vec); err != nil {
		return Entry{}, err
	}
	e, err := s.store.get(ctx, id)
	if err != nil {
		return Entry{}, err
	}
	return indexedIn(s.space(ctx), e), nil
}

// ErrAuthored 表示条目是人工内容，不能被收尾整合改写。
var ErrAuthored = errors.New("人工内容不能被收尾整合改写")

// Revise 用一次收尾整合的结论改写任务沉淀的条目，并记下 taskID 的印证。seen 是整合时看到的
// 版本：其间被人改过返回 ErrStale，人工内容返回 ErrAuthored——两者都由调用方另行处理。
func (s *Service) Revise(ctx context.Context, seen Entry, title, content, taskID string) error {
	if seen.Source != SourceAgent {
		return ErrAuthored
	}
	title, content = strings.TrimSpace(title), strings.TrimSpace(content)
	if err := validate(title, content); err != nil {
		return err
	}
	f := fields{Title: title, Content: content, Scenario: seen.Scenario, Source: SourceAgent}
	if err := s.store.updateIf(ctx, seen.ID, seen.UpdatedAt, f, true, s.embed(ctx, Text(title, content))); err != nil {
		return err
	}
	return s.store.confirm(ctx, seen.ID, taskID)
}

func sameScenario(a, b *string) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

// Merge 用一次收尾整合的结论把讲同一件事的若干条任务沉淀合成一条：keep 改写为新文本，
// absorbed 的印证转给 keep 后删除，并记下 taskID 的印证。条目都是整合时看到的版本：其中有
// 人工内容返回 ErrAuthored，其间被改过或删除返回 ErrStale；适用范围不同的条目不能合并（合并会
// 悄悄改变可见范围），返回 ErrInvalid。
func (s *Service) Merge(ctx context.Context, keep Entry, absorbed []Entry, title, content, taskID string) error {
	if len(absorbed) == 0 {
		return fmt.Errorf("%w：合并至少需要两条条目", ErrInvalid)
	}
	for _, e := range append([]Entry{keep}, absorbed...) {
		if e.Source != SourceAgent {
			return ErrAuthored
		}
		if !sameScenario(e.Scenario, keep.Scenario) {
			return fmt.Errorf("%w：只能合并适用范围相同的条目", ErrInvalid)
		}
	}
	title, content = strings.TrimSpace(title), strings.TrimSpace(content)
	if err := validate(title, content); err != nil {
		return err
	}
	f := fields{Title: title, Content: content, Scenario: keep.Scenario, Source: SourceAgent}
	return s.store.merge(ctx, keep, absorbed, f, s.embed(ctx, Text(title, content)), taskID)
}

// Exclusive 在知识库写锁下执行 fn（跨进程互斥）。收尾整合「检索近似条目 → 判定 → 写入」
// 必须整体在锁内，否则并发的两次整合会各自判定为新增、写出重复知识。
func (s *Service) Exclusive(ctx context.Context, fn func(ctx context.Context) error) error {
	return s.store.exclusive(ctx, fn)
}

// Confirm 记下 taskID 印证了条目（幂等）。
func (s *Service) Confirm(ctx context.Context, entryID, taskID string) error {
	return s.store.confirm(ctx, entryID, taskID)
}

// Delete 删除一条知识（连同印证记录），返回被删的那一条。
func (s *Service) Delete(ctx context.Context, id string) (Entry, error) {
	return s.store.delete(ctx, id)
}

// indexBatch 是一次补齐的条目数（一次向量化请求）。
const indexBatch = 32

// IndexPending 为还没有当前向量模型算的向量的条目补齐向量（没有向量的、换向量模型之前算的），
// 返回补齐的条数。语义检索当前不可用时什么都不做。条目在补齐期间被改写过的跳过（新文本的向量
// 由改写方生成或下一轮补齐）；补齐期间换了向量模型，写下的向量带着开始时的模型名，对新模型仍是
// 待补齐，由下一轮按新模型重嵌。
//
// 整个补齐在知识库写锁下进行：api（保存检索模型后的即时补齐）与 runner（周期巡检）会同时补，
// 不加锁就会重复向量化同一批条目，按旧模型开始的一方还会把另一方刚写下的新模型向量覆盖掉。
// 不得在 Exclusive 里调用它（写锁不可重入）。
func (s *Service) IndexPending(ctx context.Context) (int, error) {
	if s.space(ctx) == "" {
		return 0, nil
	}
	done := 0
	err := s.store.exclusive(ctx, func(ctx context.Context) error {
		// 拿到锁之后再取模型：等锁期间可能换了向量模型，按等锁之前的模型补就是白补
		models, _ := s.current(ctx)
		space := vectorSpace(models)
		if space == "" {
			return nil
		}
		n, err := s.indexPending(ctx, models.Embedder, space)
		done = n
		return err
	})
	return done, err
}

// indexPending 是 IndexPending 在写锁内的补齐循环。
func (s *Service) indexPending(ctx context.Context, embedder Embedder, space string) (int, error) {
	done := 0
	for {
		batch, err := s.store.pendingIndex(ctx, space, indexBatch)
		if err != nil || len(batch) == 0 {
			return done, err
		}
		texts := make([]string, len(batch))
		for i, e := range batch {
			texts[i] = e.Text()
		}
		vecs, err := embedder.EmbedPassage(ctx, texts)
		if err != nil {
			if s.health != nil {
				s.health.Degraded(ctx, err.Error())
			}
			return done, fmt.Errorf("补齐向量: %w", err)
		}
		if len(vecs) != len(batch) {
			return done, fmt.Errorf("补齐向量: 期望 %d 个向量，得到 %d", len(batch), len(vecs))
		}
		progressed := false
		for i, e := range batch {
			ok, err := s.store.setEmbedding(ctx, e.ID, e.UpdatedAt, vector{values: vecs[i], model: space})
			if err != nil {
				return done, err
			}
			if ok {
				done++
				progressed = true
			}
		}
		if !progressed {
			return done, nil // 整批都在补齐期间被改写：留给下一轮，避免空转
		}
		if s.health != nil {
			s.health.Healthy(ctx)
		}
	}
}

// ImportSection 是导入预览里的一条：切分出的条目与它是否与已有正文重复（重复的导入时跳过）。
type ImportSection struct {
	Section
	Duplicate bool
}

// PreviewImport 预览一批 Markdown 各会被切成哪些条目，不写入。按导入的顺序判重：与已有正文
// 相同、或与本批前面的条目相同的，导入时都会跳过。
func (s *Service) PreviewImport(ctx context.Context, docs []string) ([][]ImportSection, error) {
	split := make([][]Section, len(docs))
	var hashes []string
	for i, md := range docs {
		split[i] = SplitMarkdown(md)
		for _, sec := range split[i] {
			hashes = append(hashes, contentHash(sec.Content))
		}
	}
	existing, err := s.store.existingHashes(ctx, hashes)
	if err != nil {
		return nil, err
	}
	out := make([][]ImportSection, len(docs))
	for i, secs := range split {
		out[i] = make([]ImportSection, len(secs))
		for j, sec := range secs {
			h := contentHash(sec.Content)
			out[i][j] = ImportSection{Section: sec, Duplicate: existing[h]}
			existing[h] = true
		}
	}
	return out, nil
}

// ImportResult 是一次 Markdown 导入的结果。
type ImportResult struct {
	Imported   int // 新写入的条目
	Duplicates int // 正文与已有条目相同、跳过的条目
}

// Import 把 Markdown 切成条目（见 SplitMarkdown）作为人工内容写入，归属 scenario（nil = 通用）。
// 正文与已有条目相同的跳过并计数；其余写入失败即返回（已写入的保留）。
func (s *Service) Import(ctx context.Context, md string, scenario *string) (ImportResult, error) {
	var out ImportResult
	for _, sec := range SplitMarkdown(md) {
		_, err := s.Create(ctx, Draft{Title: sec.Title, Content: sec.Content, Scenario: scenario, Source: SourceExpert})
		switch {
		case errors.Is(err, ErrDuplicate):
			out.Duplicates++
		case err != nil:
			return out, fmt.Errorf("导入「%s」: %w", sec.Title, err)
		default:
			out.Imported++
		}
	}
	return out, nil
}
