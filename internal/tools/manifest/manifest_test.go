package manifest

import (
	"strings"
	"testing"
)

// TestDefault_IsValid 守住内置清单的合法性：Default() 解析失败会在启动时 panic。
// 每个工具都须归入已声明的分类（工具页与提示词按分类分组渲染）。
func TestDefault_IsValid(t *testing.T) {
	m, err := Parse(defaultYAML)
	if err != nil {
		t.Fatalf("内置工具清单不合法: %v", err)
	}
	cats := m.CategoryByCode()
	for _, tool := range m.Tools {
		if _, ok := cats[tool.Category]; !ok {
			t.Errorf("工具 %s 的分类 %q 未在 categories 中声明", tool.Name, tool.Category)
		}
	}
}

// fixture 覆盖多个 category，供 ByCategory / Names / FilterByNames 断言。
func fixture() *ToolManifest {
	return &ToolManifest{Tools: []Tool{
		{Name: "nuclei", Category: "vulnscan"},
		{Name: "trivy", Category: "vulnscan"},
		{Name: "curl", Category: "utility"},
	}}
}

// TestFilterByNames_EmptyReturnsNone 验证：空白名单 = 空集（严格白名单，不再是"全部可见"魔法）。
func TestFilterByNames_EmptyReturnsNone(t *testing.T) {
	got := fixture().FilterByNames(nil).Names()
	if len(got) != 0 {
		t.Fatalf("空白名单期望空集，得 %v", got)
	}
}

// TestFilterByNames_KeepsWhitelisted 验证：非空白名单只保留其中的工具。
func TestFilterByNames_KeepsWhitelisted(t *testing.T) {
	got := fixture().FilterByNames([]string{"curl", "nuclei", "absent"}).Names()
	want := []string{"curl", "nuclei"} // absent 不在目录，静默忽略
	if !equal(got, want) {
		t.Fatalf("白名单期望 %v，得 %v", want, got)
	}
}

// TestFilterByNames_WildcardKeepsAll 验证：通配 "*"（全部，含以后新增）= 保留目录全集。
// executor / evaluator 的出厂名单就是 ["*"]，生效值未取消任何项时原样下发到这里。
func TestFilterByNames_WildcardKeepsAll(t *testing.T) {
	got := fixture().FilterByNames([]string{"*"}).Names()
	want := []string{"curl", "nuclei", "trivy"}
	if !equal(got, want) {
		t.Fatalf("通配期望全集 %v，得 %v", want, got)
	}
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestLoad_RejectsInvalidNames 验证：工具名是 cli_tools 名单与 command_run 的寻址键，
// 重名或缺名都让清单加载失败（重名会在提示词的工具目录里重复出现，且名单只能指代其一）。
func TestLoad_RejectsInvalidNames(t *testing.T) {
	cases := map[string]string{
		"重名": "tools:\n  - name: trufflehog\n    category: vulnscan\n  - name: trufflehog\n    category: sast\n",
		"缺名": "tools:\n  - name: \"\"\n    category: recon\n",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(body)); err == nil {
				t.Fatal("期望加载失败")
			} else if name == "重名" && !strings.Contains(err.Error(), "trufflehog") {
				t.Fatalf("错误信息应指出重名工具，得 %v", err)
			}
		})
	}
}

// 分桶与排序：ByCategory 桶内按名字典序（稳定 prompt 顺序，利于 prompt cache 命中），
// OrderedCategories 按 order 排序（渲染顺序），均不改原实例。
func TestByCategoryAndOrderedCategories(t *testing.T) {
	m := &ToolManifest{
		Categories: []Category{{Code: "b", Name: "乙", Order: 2}, {Code: "a", Name: "甲", Order: 1}},
		Tools: []Tool{
			{Name: "zebra", Category: "recon"},
			{Name: "apple", Category: "recon"},
			{Name: "solo", Category: "fuzz"},
		},
	}
	buckets := m.ByCategory()
	if got := buckets["recon"]; len(got) != 2 || got[0].Name != "apple" || got[1].Name != "zebra" {
		t.Fatalf("桶内应按名字典序，得 %v", got)
	}
	if len(buckets["fuzz"]) != 1 {
		t.Fatalf("fuzz 桶应 1 条，得 %v", buckets["fuzz"])
	}

	ordered := m.OrderedCategories()
	if len(ordered) != 2 || ordered[0].Code != "a" || ordered[1].Code != "b" {
		t.Fatalf("应按 order 升序，得 %+v", ordered)
	}
	// 原实例的顺序不受排序影响（不可变）。
	if m.Categories[0].Code != "b" {
		t.Fatal("OrderedCategories 不应改原实例")
	}
}
