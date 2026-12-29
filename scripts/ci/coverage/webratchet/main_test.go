package main

import (
	"math"
	"strings"
	"testing"
)

// 前端覆盖率棘轮是 CI 的门禁：这里钉住三件事——目录覆盖率按行数加权、文件归到哪个目录
// （不随仓库检出在哪条路径下变）、比较的判定。

func entry(covered, total int) summaryEntry {
	var e summaryEntry
	e.Lines.Covered, e.Lines.Total = covered, total
	return e
}

func TestAggregate_WeightedByLines(t *testing.T) {
	// lib 下一个 10 行全覆盖的小文件、一个 90 行全没覆盖的大文件：目录是 10%。
	// 按每文件百分数等权平均会得到 50%。
	files := map[string]summaryEntry{
		"/repo/web/src/lib/small.ts": entry(10, 10),
		"/repo/web/src/lib/big.ts":   entry(0, 90),
	}
	if got := aggregate(files)["src/lib"]; math.Abs(got-10) >= 0.05 {
		t.Fatalf("目录覆盖率应以行数计权重，得到 %v", got)
	}
}

func TestAggregate_SkipsFilesWithoutLinesAndSummaryTotal(t *testing.T) {
	// 只有类型与常量的文件不拉低目录；汇总里的「total」行（键不含源码根）与源码根之外的产物不参与。
	files := map[string]summaryEntry{
		"/repo/web/src/lib/types.ts":    entry(0, 0),
		"/repo/web/src/lib/run.ts":      entry(5, 10),
		"/repo/web/src/types-only.ts":   entry(0, 0),
		"total":                         entry(300, 400),
		"/repo/web/coverage/index.html": entry(0, 0),
	}
	got := aggregate(files)
	if len(got) != 1 || got["src/lib"] != 50 {
		t.Fatalf("没有可覆盖行的文件不该出现，其它文件照常: %v", got)
	}
}

func TestSourceRel_LastSourceRootOnSeparator(t *testing.T) {
	cases := map[string]struct {
		rel string
		ok  bool
	}{
		"/home/me/src/liusha/web/src/pages/A.tsx": {"src/pages/A.tsx", true},
		"src/lib/x.ts":                          {"src/lib/x.ts", true},
		"C:\\work\\liusha\\web\\src\\api\\c.ts": {"src/api/c.ts", true},
		"/repo/mysrc/lib/x.ts":                  {"", false},
		"/repo/web/coverage/index.html":         {"", false},
	}
	for file, want := range cases {
		rel, ok := sourceRel(file)
		if ok != want.ok || rel != want.rel {
			t.Fatalf("%s: 得到 (%q, %v)，想要 (%q, %v)", file, rel, ok, want.rel, want.ok)
		}
	}
}

func TestDirOf_FeaturesByDomainOthersByTopDirectory(t *testing.T) {
	cases := map[string]struct {
		dir string
		ok  bool
	}{
		"src/features/conversation/TimelineThread.tsx": {"src/features/conversation", true},
		"src/features/conversation/cards/Card.tsx":     {"src/features/conversation", true},
		"src/api/client.ts":                            {"src/api", true},
		"src/hooks/useX.ts":                            {"src/hooks", true},
		"src/pages/LoginPage.tsx":                      {"src/pages", true},
		"src/test-setup.ts":                            {"src", true},
		"src/test/helpers.tsx":                         {"", false},
	}
	for rel, want := range cases {
		dir, ok := dirOf(rel)
		if ok != want.ok || dir != want.dir {
			t.Fatalf("%s: 得到 (%q, %v)，想要 (%q, %v)", rel, dir, ok, want.dir, want.ok)
		}
	}
}

func TestCompare_RegressionVanishAndNewDirectory(t *testing.T) {
	baseline := map[string]float64{"src/lib": 80, "src/api": 70, "src/gone": 60}
	current := map[string]float64{"src/lib": 79.9, "src/api": 69.5, "src/new": 10}
	failures, added := compare(baseline, current, 0.2)
	// lib 只降 0.1，在容忍之内；api 降 0.5 超了；gone 基线里有、本次没有。
	if len(failures) != 2 {
		t.Fatalf("超容忍的下降与消失都该失败: %v", failures)
	}
	if !strings.Contains(strings.Join(failures, "\n"), "src/api") || !strings.Contains(strings.Join(failures, "\n"), "src/gone") {
		t.Fatalf("失败原因应点名目录: %v", failures)
	}
	if len(added) != 1 || !strings.HasPrefix(added[0], "src/new") {
		t.Fatalf("新目录只说明、不拦: %v", added)
	}
}

func TestCompare_PassesWithinTolerance(t *testing.T) {
	if failures, _ := compare(map[string]float64{"src/lib": 80}, map[string]float64{"src/lib": 79.8}, 0.2); len(failures) != 0 {
		t.Fatalf("恰好落在容忍线内应通过: %v", failures)
	}
}
