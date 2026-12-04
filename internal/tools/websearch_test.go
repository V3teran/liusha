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
	"github.com/V3teran/liusha/internal/websearch"
)

type fakeWebSearch struct {
	got struct {
		query string
		limit int
	}
	res []websearch.Result
	err error
}

func (f *fakeWebSearch) Search(_ context.Context, query string, limit int) ([]websearch.Result, error) {
	f.got.query, f.got.limit = query, limit
	return f.res, f.err
}

func (f *fakeWebSearch) Budget() time.Duration { return time.Second }

// searchArgs 拼一份合法的入参；limit 为 0 时不带这个字段（模型常省略它）。
func searchArgs(query string, limit int) string {
	if limit > 0 {
		return `{"query":"` + query + `","limit":` + strconv.Itoa(limit) + `}`
	}
	return `{"query":"` + query + `"}`
}

func searchTool(f *fakeWebSearch) registry.Tool {
	return newWebSearchTool(Deps{WebSearch: f, Logger: zerolog.Nop()}, 0)
}

func TestWebSearchTool(t *testing.T) {
	t.Run("把查询词与条数交给检索，结果逐条列出", func(t *testing.T) {
		f := &fakeWebSearch{res: []websearch.Result{
			{Title: "标题一", URL: "https://a.test/1", Snippet: "摘要一", Published: "2026-01-02"},
			{URL: "https://b.test/2", Snippet: "摘要二"},
		}}
		res, err := searchTool(f).Execute(context.Background(), []byte(searchArgs("apache 2.4", 3)))
		if err != nil {
			t.Fatal(err)
		}
		if f.got.query != "apache 2.4" || f.got.limit != 3 {
			t.Fatalf("检索收到 query=%q limit=%d", f.got.query, f.got.limit)
		}
		for _, want := range []string{"[1] 标题一", "https://a.test/1 · 2026-01-02", "摘要一", "[2] https://b.test/2", "摘要二", "未经核实"} {
			if !strings.Contains(res.Output, want) {
				t.Errorf("输出应包含 %q，得：\n%s", want, res.Output)
			}
		}
		if res.Error != "" {
			t.Errorf("不应报错，得 %q", res.Error)
		}
	})

	t.Run("没有结果时如实说明", func(t *testing.T) {
		res, err := searchTool(&fakeWebSearch{}).Execute(context.Background(), []byte(searchArgs("q", 5)))
		if err != nil || !strings.Contains(res.Output, "没有搜到") {
			t.Fatalf("res=%+v err=%v", res, err)
		}
	})

	t.Run("搜索服务都没能完成：作为工具错误交回，说清楚下一步怎么办", func(t *testing.T) {
		attempt := func(service string, kind websearch.FailureKind, reason string) websearch.Attempt {
			return websearch.Attempt{Service: service, Failure: &websearch.Failure{Kind: kind, Reason: reason}}
		}
		cases := []struct {
			name     string
			attempts []websearch.Attempt
			want     string
		}{
			{"有服务暂时不可用：稍后再试", []websearch.Attempt{
				attempt("Tavily", websearch.Unavailable, "请求超时"), attempt("博查", websearch.Misconfigured, "密钥无效"),
			}, "稍后再试"},
			{"全是接入问题：重试无用", []websearch.Attempt{attempt("博查", websearch.Misconfigured, "密钥无效")}, "重试无用"},
			{"查询没被接受：换个更简单的查询", []websearch.Attempt{
				attempt("Tavily", websearch.QueryRefused, "查询没被接受（HTTP 400：query too long）"),
				attempt("博查", websearch.Misconfigured, "密钥无效"),
			}, "写得更短、更简单"},
		}
		for _, c := range cases {
			res, err := searchTool(&fakeWebSearch{err: &websearch.Exhausted{Attempts: c.attempts}}).
				Execute(context.Background(), []byte(searchArgs("q", 5)))
			if err != nil || !strings.HasPrefix(res.Error, "web_search: ") || !strings.Contains(res.Error, c.attempts[0].Service+"（") ||
				!strings.Contains(res.Error, c.want) {
				t.Errorf("%s：res=%+v err=%v", c.name, res, err)
			}
		}
	})

	t.Run("取消与超时原样交回", func(t *testing.T) {
		f := &fakeWebSearch{err: context.DeadlineExceeded}
		if _, err := searchTool(f).Execute(context.Background(), []byte(searchArgs("q", 5))); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v，期望 context.DeadlineExceeded", err)
		}
	})

	t.Run("参数不合法", func(t *testing.T) {
		tool := searchTool(&fakeWebSearch{})
		for name, args := range map[string]string{
			"不是 JSON": `{`,
			"没有查询词":   `{}`,
			"查询词只有空白": `{"query":"   "}`,
		} {
			res, err := tool.Execute(context.Background(), []byte(args))
			if err != nil || !strings.HasPrefix(res.Error, "web_search: ") {
				t.Errorf("%s：应作为工具错误交回，得 res=%+v err=%v", name, res, err)
			}
		}
	})
}
