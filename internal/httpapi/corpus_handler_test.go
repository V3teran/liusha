package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/configstore"
	"github.com/V3teran/liusha/internal/corpus"
	"github.com/V3teran/liusha/internal/retrievalstatus"
	"github.com/V3teran/liusha/internal/scenariostore"
)

const corpusID = "11111111-2222-4333-8444-555555555555"

// fakeCorpus 是知识库的内存假实现：只有一条 ID 为 corpusID 的条目。
type fakeCorpus struct {
	semantic    bool // Status 返回语义模式（降级合并用）
	entry       corpus.Entry
	listed      corpus.ListQuery
	created     corpus.Draft
	patched     corpus.Patch
	searched    corpus.Query
	imported    []string
	importSc    *string
	importRes   *corpus.ImportResult // 非空时导入结果用它（默认每份文件导入 2 条、重复 1 条）
	importErrOn string               // 非空时正文等于它的那一份导入报错（之前几份照常）
	dupOn       string               // 正文等于它时 Create 报重复
	adoptions   []corpus.Adoption    // Adoptions 的返回（缺省一条做成、一条未了）
}

func (f *fakeCorpus) Status(context.Context) (corpus.Status, error) {
	st := corpus.Status{Mode: corpus.ModeLexical, Index: corpus.IndexStats{Total: 1}}
	if f.semantic {
		st.Mode = corpus.ModeSemantic
		st.EmbeddingModel, st.RerankModel = "e", "r"
	}
	return st, nil
}

func (f *fakeCorpus) List(_ context.Context, q corpus.ListQuery) (corpus.Page, error) {
	if err := q.Validate(); err != nil {
		return corpus.Page{}, err
	}
	f.listed = q
	return corpus.Page{Items: []corpus.Entry{f.entry}, Total: 1}, nil
}

func (f *fakeCorpus) Facets(_ context.Context, q corpus.ListQuery) (corpus.Facets, error) {
	ctf := "ctf"
	return corpus.Facets{
		Scenarios: []corpus.ScenarioFacet{{Count: 2}, {Scenario: &ctf, Count: 1}},
		Sources:   []corpus.SourceFacet{{Source: corpus.SourceAgent, Count: 3}},
	}, q.Validate()
}

func (f *fakeCorpus) Get(_ context.Context, id string) (corpus.Entry, []corpus.Confirmation, error) {
	if id != corpusID {
		return corpus.Entry{}, nil, fmt.Errorf("%w: %w", corpus.ErrNotFound, pgx.ErrNoRows)
	}
	return f.entry, []corpus.Confirmation{{TaskID: "t1", TaskGoal: "目标", ConfirmedAt: time.Unix(0, 0)}}, nil
}

func (f *fakeCorpus) Adoptions(context.Context, string) ([]corpus.Adoption, error) {
	if f.adoptions != nil {
		return f.adoptions, nil
	}
	at := time.Unix(1700000000, 0).UTC() // 库里读出的时刻是 UTC（与 pgx 一致）
	return []corpus.Adoption{
		{TaskID: "t1", TaskGoal: "目标", TaskStatus: "completed", ActionID: "a1", ActionStatus: "completed",
			Instruction: "照 K1 的做法", Outcome: corpus.AdoptionSucceeded, AdoptedAt: at, SettledAt: &at},
		{TaskID: "t2", TaskGoal: "目标二", TaskStatus: "active", ActionID: "a2", ActionStatus: "running",
			Instruction: "再试一次", Outcome: corpus.AdoptionUnresolved, AdoptedAt: at},
	}, nil
}

func (f *fakeCorpus) Create(_ context.Context, d corpus.Draft) (corpus.Entry, error) {
	d, err := d.Normalize()
	if err != nil {
		return corpus.Entry{}, err
	}
	if d.Content == f.dupOn {
		return corpus.Entry{}, &corpus.DuplicateError{ExistingID: corpusID}
	}
	f.created = d
	return corpus.Entry{ID: corpusID, Title: d.Title, Content: d.Content, Scenario: d.Scenario, Source: d.Source}, nil
}

// Update 把改动落到条目上（生效值真的变了，审计才比得出改了什么）。
func (f *fakeCorpus) Update(_ context.Context, id string, p corpus.Patch) (corpus.Entry, error) {
	if id != corpusID {
		return corpus.Entry{}, fmt.Errorf("%w: %w", corpus.ErrNotFound, pgx.ErrNoRows)
	}
	f.patched = p
	if p.Title != nil {
		f.entry.Title = *p.Title
	}
	if p.Content != nil {
		f.entry.Content = *p.Content
	}
	if p.ScenarioSet {
		f.entry.Scenario = p.Scenario
	}
	return f.entry, nil
}

func (f *fakeCorpus) Delete(_ context.Context, id string) (corpus.Entry, error) {
	if id != corpusID {
		return corpus.Entry{}, fmt.Errorf("%w: %w", corpus.ErrNotFound, pgx.ErrNoRows)
	}
	return f.entry, nil
}

func (f *fakeCorpus) Search(_ context.Context, q corpus.Query) (corpus.Result, error) {
	if strings.TrimSpace(q.Text) == "" {
		return corpus.Result{}, fmt.Errorf("%w：检索内容不能为空", corpus.ErrInvalid)
	}
	f.searched = q
	return corpus.Result{Mode: corpus.ModeSemantic, Hits: []corpus.Hit{{Entry: f.entry, Score: 0.8}}}, nil
}

func (f *fakeCorpus) PreviewImport(_ context.Context, docs []string) ([][]corpus.ImportSection, error) {
	out := make([][]corpus.ImportSection, len(docs))
	for i, md := range docs {
		for j, sec := range corpus.SplitMarkdown(md) {
			out[i] = append(out[i], corpus.ImportSection{Section: sec, Duplicate: j > 0})
		}
	}
	return out, nil
}

func (f *fakeCorpus) Import(_ context.Context, md string, scenario *string) (corpus.ImportResult, error) {
	f.imported = append(f.imported, md)
	f.importSc = scenario
	if f.importErrOn != "" && md == f.importErrOn {
		return corpus.ImportResult{}, errors.New("向量化接口超时")
	}
	if f.importRes != nil {
		return *f.importRes, nil
	}
	return corpus.ImportResult{Imported: 2, Duplicates: 1}, nil
}

func newCorpusRouter(t *testing.T) (*gin.Engine, *fakeCorpus) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	ctf := "ctf"
	kb := &fakeCorpus{entry: corpus.Entry{ID: corpusID, Title: "诱饵", Content: "正文", Scenario: &ctf,
		Source: corpus.SourceAgent, Confirmations: 2}}
	scenarios := &fakeScenarios{items: []configstore.ScenarioDetail{
		{Scenario: scenariostore.Scenario{Code: "ctf", Name: "CTF"}},
	}}
	r := gin.New()
	registerCorpusRoutes(r, Deps{Corpus: kb, ScenarioStore: scenarios})
	return r, kb
}

func corpusBody(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out), w.Body.String())
	return out
}

func TestCorpusList_ParsesFiltersAndNamesScenario(t *testing.T) {
	r, kb := newCorpusRouter(t)

	w := serve(r, http.MethodGet, "/corpus?search=%E8%AF%B1&scenario=ctf&source=agent&sort=failed&page=2&size=10", "")

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, corpus.ListQuery{Search: "诱", Scenario: "ctf", Source: "agent", Sort: corpus.SortFailed, Offset: 10, Limit: 10}, kb.listed)
	item := corpusBody(t, w)["items"].([]any)[0].(map[string]any)
	assert.Equal(t, map[string]any{"code": "ctf", "name": "CTF", "deleted": false}, item["scenario"])
	assert.EqualValues(t, 2, item["confirmations"])
	assert.Equal(t, "K0", item["code"], "没设编号的条目（单测假数据）写成 K0")
	assert.Equal(t, map[string]any{"succeeded": float64(0), "failed": float64(0)}, item["adoptions"])
}

func TestCorpusList_EntryCarriesCodeAndAdoptions(t *testing.T) {
	r, kb := newCorpusRouter(t)
	kb.entry.Seq, kb.entry.Adoptions = 12, corpus.AdoptionStats{Succeeded: 3, Failed: 1}

	w := serve(r, http.MethodGet, "/corpus", "")

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	item := corpusBody(t, w)["items"].([]any)[0].(map[string]any)
	assert.Equal(t, "K12", item["code"])
	assert.Equal(t, map[string]any{"succeeded": float64(3), "failed": float64(1)}, item["adoptions"])
}

func TestCorpusList_RejectsBadFilters(t *testing.T) {
	r, _ := newCorpusRouter(t)
	for _, q := range []string{"scenario=ctf&general=true", "source=bogus", "sort=bogus"} {
		w := serve(r, http.MethodGet, "/corpus?"+q, "")
		assert.Equal(t, http.StatusBadRequest, w.Code, q)
	}
}

func TestCorpusFacets_GeneralIsNull(t *testing.T) {
	r, _ := newCorpusRouter(t)

	w := serve(r, http.MethodGet, "/corpus/facets", "")

	require.Equal(t, http.StatusOK, w.Code)
	sc := corpusBody(t, w)["scenarios"].([]any)
	assert.Nil(t, sc[0].(map[string]any)["scenario"], "通用知识的场景为 null")
	assert.EqualValues(t, 2, sc[0].(map[string]any)["count"])
}

func TestCorpusGet(t *testing.T) {
	r, _ := newCorpusRouter(t)

	w := serve(r, http.MethodGet, "/corpus/"+corpusID, "")
	require.Equal(t, http.StatusOK, w.Code)
	body := corpusBody(t, w)
	assert.Len(t, body["confirmations"], 1)

	adoptions := body["adoptions"].([]any)
	require.Len(t, adoptions, 2)
	first := adoptions[0].(map[string]any)
	assert.Equal(t, "a1", first["action_id"])
	assert.Equal(t, "completed", first["task_status"])
	assert.Equal(t, "completed", first["action_status"])
	assert.Equal(t, "照 K1 的做法", first["instruction"])
	assert.Equal(t, "succeeded", first["outcome"])
	assert.Equal(t, "2023-11-14T22:13:20Z", first["adopted_at"])
	assert.Equal(t, "2023-11-14T22:13:20Z", first["settled_at"])
	assert.Equal(t, []any{}, first["citations"], "未记录时仍返回数组")
	second := adoptions[1].(map[string]any)
	assert.Equal(t, "unresolved", second["outcome"])
	assert.Nil(t, second["settled_at"], "还没了结的采用没有落定时刻")

	assert.Equal(t, http.StatusNotFound, serve(r, http.MethodGet, "/corpus/22222222-2222-4333-8444-555555555555", "").Code)
	assert.Equal(t, http.StatusBadRequest, serve(r, http.MethodGet, "/corpus/not-a-uuid", "").Code)
}

func TestCorpusGet_OriginalCitations(t *testing.T) {
	r, kb := newCorpusRouter(t)
	at := time.Unix(1700000000, 123000).UTC()
	first, second := "K2", "K5"
	kb.adoptions = []corpus.Adoption{{ActionID: "a1", AdoptedAt: at, Citations: []corpus.Citation{
		{Code: &first, AdoptedAt: at, Snapshot: &corpus.CitationSnapshot{Title: "旧标题", Content: "第一行\n第二行", Source: corpus.SourceExpert, UpdatedAt: at.Add(-time.Minute)}},
		{Code: &second, AdoptedAt: at.Add(time.Second)},
		{AdoptedAt: at.Add(time.Minute)},
	}}}
	w := serve(r, http.MethodGet, "/corpus/"+corpusID, "")
	require.Equal(t, http.StatusOK, w.Code)
	rows := corpusBody(t, w)["adoptions"].([]any)
	require.Len(t, rows, 1)
	assert.Equal(t, []any{
		map[string]any{"code": "K2", "adopted_at": "2023-11-14T22:13:20.000123Z", "snapshot": map[string]any{
			"title": "旧标题", "content": "第一行\n第二行", "source": "expert", "updated_at": "2023-11-14T22:12:20.000123Z",
		}},
		map[string]any{"code": "K5", "adopted_at": "2023-11-14T22:13:21.000123Z", "snapshot": nil},
		map[string]any{"code": nil, "adopted_at": "2023-11-14T22:14:20.000123Z", "snapshot": nil},
	}, rows[0].(map[string]any)["citations"])
}

func TestCorpusCreate(t *testing.T) {
	r, kb := newCorpusRouter(t)

	w := serve(r, http.MethodPost, "/corpus", `{"title":"新","content":"正文","scenario":"ctf"}`)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.Equal(t, corpus.SourceExpert, kb.created.Source, "页面录入的是人工内容")
	assert.Equal(t, "ctf", *kb.created.Scenario)

	w = serve(r, http.MethodPost, "/corpus", `{"title":"新","content":"正文2"}`)
	require.Equal(t, http.StatusCreated, w.Code)
	assert.Nil(t, kb.created.Scenario, "不给场景即通用")

	assert.Equal(t, http.StatusBadRequest, serve(r, http.MethodPost, "/corpus", `{"title":"新","content":"x","scenario":"nope"}`).Code, "场景不存在")
	assert.Equal(t, http.StatusBadRequest, serve(r, http.MethodPost, "/corpus", `{"title":"","content":"x"}`).Code)

	kb.dupOn = "重复"
	w = serve(r, http.MethodPost, "/corpus", `{"title":"新","content":"重复"}`)
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Equal(t, corpusID, corpusBody(t, w)["existing_id"])
}

func TestCorpusUpdate(t *testing.T) {
	r, kb := newCorpusRouter(t)

	w := serve(r, http.MethodPatch, "/corpus/"+corpusID, `{"scenario":null}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.True(t, kb.patched.ScenarioSet)
	assert.Nil(t, kb.patched.Scenario, "null 即改为通用")
	assert.Nil(t, kb.patched.Title, "未给出的字段不改")

	w = serve(r, http.MethodPatch, "/corpus/"+corpusID, `{"content":"新正文"}`)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "新正文", *kb.patched.Content)
	assert.False(t, kb.patched.ScenarioSet)

	assert.Equal(t, http.StatusBadRequest, serve(r, http.MethodPatch, "/corpus/"+corpusID, `{"source":"agent"}`).Code, "来源不可直接修改")
	assert.Equal(t, http.StatusBadRequest, serve(r, http.MethodPatch, "/corpus/"+corpusID, `{"scenario":"nope"}`).Code)
	assert.Equal(t, http.StatusNotFound, serve(r, http.MethodPatch, "/corpus/22222222-2222-4333-8444-555555555555", `{"title":"x"}`).Code)
}

func TestCorpusDelete(t *testing.T) {
	r, _ := newCorpusRouter(t)
	assert.Equal(t, http.StatusNoContent, serve(r, http.MethodDelete, "/corpus/"+corpusID, "").Code)
	assert.Equal(t, http.StatusNotFound, serve(r, http.MethodDelete, "/corpus/22222222-2222-4333-8444-555555555555", "").Code)
}

func TestCorpusSearch(t *testing.T) {
	r, kb := newCorpusRouter(t)

	w := serve(r, http.MethodPost, "/corpus/search", `{"query":"诱饵","scenario":"ctf","limit":3}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "ctf", *kb.searched.Scope.Scenario)
	assert.Equal(t, 3, kb.searched.Limit)
	body := corpusBody(t, w)
	assert.Equal(t, "semantic", body["mode"])
	assert.InDelta(t, 0.8, body["hits"].([]any)[0].(map[string]any)["score"], 1e-9)

	w = serve(r, http.MethodPost, "/corpus/search", `{"query":"诱饵"}`)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Nil(t, kb.searched.Scope.Scenario, "不给场景即无场景任务的视角")

	assert.Equal(t, http.StatusBadRequest, serve(r, http.MethodPost, "/corpus/search", `{"query":"  "}`).Code)
}

// corpusImportBody 拼一份导入请求：文件按文件名排序写入（服务端按收到的先后逐份导入，顺序要定得下来）。
func corpusImportBody(t *testing.T, files map[string]string, scenario string) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		fw, err := mw.CreateFormFile("files", name)
		require.NoError(t, err)
		_, _ = fw.Write([]byte(files[name]))
	}
	if scenario != "" {
		require.NoError(t, mw.WriteField("scenario", scenario))
	}
	require.NoError(t, mw.Close())
	return &buf, mw.FormDataContentType()
}

func TestCorpusImport(t *testing.T) {
	r, kb := newCorpusRouter(t)
	post := func(files map[string]string, scenario string) *httptest.ResponseRecorder {
		body, ct := corpusImportBody(t, files, scenario)
		req := httptest.NewRequest(http.MethodPost, "/corpus/import", body)
		req.Header.Set("Content-Type", ct)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	w := post(map[string]string{"a.md": "# 甲\n内容"}, "ctf")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, map[string]any{"imported": float64(2), "duplicates": float64(1)}, corpusBody(t, w))
	assert.Equal(t, "ctf", *kb.importSc)

	assert.Len(t, kb.imported, 1)

	body, ct := corpusImportBody(t, map[string]string{"b.md": "# 甲\n一\n# 乙\n二"}, "")
	mw := httptest.NewRequest(http.MethodPost, "/corpus/import", body)
	mw.Header.Set("Content-Type", ct)
	_ = mw.ParseMultipartForm(1 << 20)
	mw.MultipartForm.Value["dry_run"] = []string{"true"}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, mw)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []any{
		map[string]any{"file": "b.md", "title": "甲", "content": "一", "duplicate": false},
		map[string]any{"file": "b.md", "title": "乙", "content": "二", "duplicate": true},
	}, corpusBody(t, w)["sections"])
	assert.Len(t, kb.imported, 1, "预览不写入")

	assert.Equal(t, http.StatusBadRequest, post(map[string]string{"a.txt": "x"}, "").Code, "只收 .md")
	assert.Equal(t, http.StatusBadRequest, post(map[string]string{"a.md": "\xff\xfe"}, "").Code, "只收 UTF-8")
	assert.Equal(t, http.StatusBadRequest, post(map[string]string{"a.md": "x"}, "nope").Code, "场景不存在")
	assert.Equal(t, http.StatusBadRequest, post(map[string]string{}, "").Code, "至少一个文件")
}

// fakeHealthReader 记录读取，返回预置降级记录。
type fakeHealthReader struct {
	rec retrievalstatus.Record
	ok  bool
}

func (f *fakeHealthReader) Get(context.Context) (retrievalstatus.Record, bool, error) {
	return f.rec, f.ok, nil
}

// TestCorpusStatus_DegradedMerge：语义配置在但最近一次语义调用失败（如密钥欠费）时，
// 状态响应带 degraded 与 degraded_at；健康（无记录）与字面模式不带。
func TestCorpusStatus_DegradedMerge(t *testing.T) {
	at := time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)
	fc := &fakeCorpus{semantic: true}
	fc.entry = corpus.Entry{ID: corpusID, Title: "T", Content: "C"}
	srv := newTestServer(t, Deps{
		Corpus:          fc,
		ScenarioStore:   &fakeScenarios{},
		RetrievalHealth: &fakeHealthReader{ok: true, rec: retrievalstatus.Record{Reason: "402 上游欠费", At: at}},
	})
	defer srv.Close()

	code, body := doJSON(t, "GET", srv.URL+"/api/corpus/status", nil)
	if code != 200 {
		t.Fatalf("status=%d", code)
	}
	if body["mode"] != "semantic" {
		t.Fatalf("mode=%v", body["mode"])
	}
	if body["degraded"] != "402 上游欠费" || body["degraded_at"] == nil {
		t.Fatalf("降级信息未合并: %v", body)
	}

	// 健康（无记录）：不带降级字段
	srv2 := newTestServer(t, Deps{
		Corpus:          fc,
		ScenarioStore:   &fakeScenarios{},
		RetrievalHealth: &fakeHealthReader{},
	})
	defer srv2.Close()
	code, body = doJSON(t, "GET", srv2.URL+"/api/corpus/status", nil)
	if code != 200 || body["degraded"] != nil {
		t.Fatalf("健康不应带降级: %v", body)
	}

	// 字面模式（未配置）：带 unavailable，不带 degraded
	fc2 := &fakeCorpus{}
	srv3 := newTestServer(t, Deps{
		Corpus:          fc2,
		ScenarioStore:   &fakeScenarios{},
		RetrievalHealth: &fakeHealthReader{ok: true, rec: retrievalstatus.Record{Reason: "x", At: at}},
	})
	defer srv3.Close()
	code, body = doJSON(t, "GET", srv3.URL+"/api/corpus/status", nil)
	if code != 200 || body["degraded"] != nil {
		t.Fatalf("字面模式不应带降级: %v", body)
	}
}
