package coordinator

import (
	"slices"
	"testing"

	"github.com/V3teran/liusha/internal/registry"
)

// TestIntersectPlannerSafeTools 锁定规划者函数工具的上界：声明名单（语义同 allowlist.Allows）
// 与规划安全集求交，执行面工具无论怎么配都进不来。
func TestIntersectPlannerSafeTools(t *testing.T) {
	cases := []struct {
		name      string
		whitelist []string
		want      []string
	}{
		{"nil 默认拒绝", nil, []string{}},
		{"空名单为空集", []string{}, []string{}},
		{"全部 = 安全集全部", []string{"*"},
			[]string{"progress_evaluate", "graph_read", "corpus_search", "web_search", "web_fetch", "code_search"}},
		{"执行面工具被挡下", []string{"corpus_search", "command_run", "http_request", "credential_read", "traffic_list"},
			[]string{"corpus_search"}},
		{"调用记录不给规划者", []string{"web_fetch", "invocation_read"}, []string{"web_fetch"}},
		{"公开资料工具放行", []string{"web_search", "web_fetch", "browser_drive"}, []string{"web_search", "web_fetch"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := intersectPlannerSafeTools(tc.whitelist); !slices.Equal(got, tc.want) {
				t.Fatalf("intersectPlannerSafeTools(%v) = %v, want %v", tc.whitelist, got, tc.want)
			}
		})
	}
}

// 上界里的每个名字都是工具目录里真有的工具：写错一个字，这个工具就静默地到不了规划者手里。
func TestPlannerSafeToolsAreCatalogued(t *testing.T) {
	for _, name := range plannerSafeTools {
		if !slices.ContainsFunc(registry.FunctionToolCatalog, func(m registry.FunctionToolMeta) bool { return m.Name == name }) {
			t.Errorf("规划者工具上界里的 %s 不在工具目录里", name)
		}
	}
}
