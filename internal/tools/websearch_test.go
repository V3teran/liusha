package tools

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/search"
)

type fakeSearcher struct {
	got struct {
		query string
		page  int
	}
	page search.Page
	err  error
}

func (f *fakeSearcher) Search(_ context.Context, query string, page int) (search.Page, error) {
	f.got.query, f.got.page = query, page
	return f.page, f.err
}

func (f *fakeSearcher) Budget() time.Duration { return time.Second }

// searchArgs 拼一份合法的入参；page 为 0 时不带这个字段（模型常省略它）。
func searchArgs(query string, page int) string {
	if page > 0 {
		return `{"query":"` + query + `","page":` + strconv.Itoa(page) + `}`
	}
	return `{"query":"` + query + `"}`
}

func webSearchToolWith(f *fakeSearcher) registry.Tool {
	return newWebSearchTool(Deps{WebSearch: f, Logger: zerolog.Nop()}, 0)
}

func TestWebSearchTool(t *testing.T) {
	t.Run("把查询词与页码交给检索（缺省第 1 页），结果逐条列出，带翻页说明", func(t *testing.T) {
		f := &fakeSearcher{page: search.Page{Number: 1, HasMore: true, Fetched: 20, Total: 300, Results: []search.Result{
			{Title: "标题一", URL: "https://a.test/1", Snippet: "摘要一", Published: "2026-01-02"},
			{URL: "https://b.test/2", Snippet: "摘要二"},
		}}}
		res, err := webSearchToolWith(f).Execute(context.Background(), []byte(searchArgs("apache 2.4", 0)))
		if err != nil {
			t.Fatal(err)
		}
		if f.got.query != "apache 2.4" || f.got.page != 1 {
			t.Fatalf("检索收到 query=%q page=%d", f.got.query, f.got.page)
		}
		for _, want := range []string{"[1] 标题一", "https://a.test/1 · 2026-01-02", "摘要一", "[2] https://b.test/2", "摘要二", "未经核实",
			"第 1/2 页", "下一页传 page=2", "共约 300 条"} {
			if !strings.Contains(res.Output, want) {
				t.Errorf("输出应包含 %q，得：\n%s", want, res.Output)
			}
		}
		if res.Error != "" {
			t.Errorf("不应报错，得 %q", res.Error)
		}
	})

	t.Run("第二页的编号接着第一页", func(t *testing.T) {
		f := &fakeSearcher{page: search.Page{Number: 2, Fetched: 12, Results: []search.Result{{Title: "第十一条", URL: "https://a.test/11"}}}}
		res, _ := webSearchToolWith(f).Execute(context.Background(), []byte(searchArgs("q", 2)))
		if f.got.page != 2 || !strings.Contains(res.Output, "[11] 第十一条") || !strings.Contains(res.Output, "第 2/2 页") || strings.Contains(res.Output, "下一页") {
			t.Fatalf("得：\n%s", res.Output)
		}
	})

	t.Run("没有结果时如实说明", func(t *testing.T) {
		res, err := webSearchToolWith(&fakeSearcher{page: search.Page{Number: 1}}).Execute(context.Background(), []byte(searchArgs("q", 0)))
		if err != nil || !strings.Contains(res.Output, "没有搜到") {
			t.Fatalf("res=%+v err=%v", res, err)
		}
	})

	t.Run("页超出取回的结果：作为工具错误交回", func(t *testing.T) {
		res, err := webSearchToolWith(&fakeSearcher{err: &search.ErrPageOutOfRange{Page: 5, Pages: 2}}).
			Execute(context.Background(), []byte(searchArgs("q", 5)))
		if err != nil || !strings.Contains(res.Error, "共 2 页") {
			t.Fatalf("res=%+v err=%v", res, err)
		}
	})

	t.Run("搜索服务都没能完成：作为工具错误交回，说清楚下一步怎么办", func(t *testing.T) {
		attempt := func(service string, kind search.FailureKind, reason string) search.Attempt {
			return search.Attempt{Service: service, Failure: &search.Failure{Kind: kind, Reason: reason}}
		}
		cases := []struct {
			name     string
			attempts []search.Attempt
			want     string
		}{
			{"有服务暂时不可用：稍后再试", []search.Attempt{
				attempt("Tavily", search.Unavailable, "请求超时"), attempt("博查", search.Misconfigured, "密钥无效"),
			}, "稍后再试"},
			{"全是接入问题：重试无用", []search.Attempt{attempt("博查", search.Misconfigured, "密钥无效")}, "重试无用"},
			{"查询没被接受：换个更简单的查询", []search.Attempt{
				attempt("Tavily", search.QueryRefused, "查询没被接受（HTTP 400：query too long）"),
				attempt("博查", search.Misconfigured, "密钥无效"),
			}, "写得更短、更简单"},
		}
		for _, c := range cases {
			res, err := webSearchToolWith(&fakeSearcher{err: &search.Exhausted{Attempts: c.attempts}}).
				Execute(context.Background(), []byte(searchArgs("q", 0)))
			if err != nil || !strings.HasPrefix(res.Error, "web_search: ") || !strings.Contains(res.Error, c.attempts[0].Service+"（") ||
				!strings.Contains(res.Error, c.want) {
				t.Errorf("%s：res=%+v err=%v", c.name, res, err)
			}
		}
	})

	t.Run("取消与超时原样交回", func(t *testing.T) {
		f := &fakeSearcher{err: context.DeadlineExceeded}
		if _, err := webSearchToolWith(f).Execute(context.Background(), []byte(searchArgs("q", 0))); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v，期望 context.DeadlineExceeded", err)
		}
	})

	t.Run("参数不合法", func(t *testing.T) {
		tool := webSearchToolWith(&fakeSearcher{})
		for name, args := range map[string]string{
			"不是 JSON": `{`,
			"没有查询词":   `{}`,
			"查询词只有空白": `{"query":"   "}`,
			"页码为负":    `{"query":"q","page":-1}`,
		} {
			res, err := tool.Execute(context.Background(), []byte(args))
			if err != nil || !strings.HasPrefix(res.Error, "web_search: ") {
				t.Errorf("%s：应作为工具错误交回，得 res=%+v err=%v", name, res, err)
			}
		}
	})

	t.Run("翻页是同一个操作（审批规则按操作比）", func(t *testing.T) {
		tool := newWebSearchTool(Deps{}, 0)
		a, _ := tool.Operations([]byte(searchArgs("q", 1)))
		b, _ := tool.Operations([]byte(searchArgs("q", 2)))
		if len(a) != 1 || !a[0].Equal(b[0]) || a[0].Field("query") != "q" {
			t.Fatalf("%+v %+v", a, b)
		}
	})
}

func TestCodeSearchTool(t *testing.T) {
	f := &fakeSearcher{page: search.Page{Number: 1, Fetched: 1, Total: 1, Results: []search.Result{{
		Title: "owner/repo · src/A.java", URL: "https://github.com/owner/repo/blob/main/src/A.java",
		Raw: "https://raw.githubusercontent.com/owner/repo/main/src/A.java", Snippet: "a()\n```b```",
	}}}}
	res, err := newCodeSearchTool(Deps{CodeSearch: f, Logger: zerolog.Nop()}, 0).
		Execute(context.Background(), []byte(`{"query":"getRuntime().exec language:java"}`))
	if err != nil || res.Error != "" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if f.got.query != "getRuntime().exec language:java" {
		t.Fatalf("查询原样交给检索：%q", f.got.query)
	}
	for _, want := range []string{"[1] owner/repo · src/A.java", "页面：https://github.com/owner/repo/blob/main/src/A.java",
		"原文：https://raw.githubusercontent.com/owner/repo/main/src/A.java", "````\na()\n```b```\n````", "第 1/1 页"} {
		if !strings.Contains(res.Output, want) {
			t.Errorf("输出应包含 %q，得：\n%s", want, res.Output)
		}
	}
	if res, _ := newCodeSearchTool(Deps{CodeSearch: &fakeSearcher{page: search.Page{Number: 1}}}, 0).
		Execute(context.Background(), []byte(`{"query":"x"}`)); !strings.Contains(res.Output, "没有搜到匹配的代码") {
		t.Fatalf("没有结果：%+v", res)
	}
}
