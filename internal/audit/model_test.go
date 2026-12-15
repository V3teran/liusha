package audit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 审计详情里的长文本只留预览：短的原文照录，长的截到 PreviewRunes 字、以省略号收尾。
func TestPreview(t *testing.T) {
	if got := Preview("新目标"); got != "新目标" {
		t.Fatalf("短文本应原样，得 %q", got)
	}
	if got := Preview(strings.Repeat("目", PreviewRunes)); got != strings.Repeat("目", PreviewRunes) {
		t.Fatalf("恰好到长度的文本不该带省略号，得 %q", got)
	}
	got := Preview(strings.Repeat("目", PreviewRunes+50))
	if n := strings.TrimSuffix(got, "…"); n != strings.Repeat("目", PreviewRunes) {
		t.Fatalf("长文本应只留前 %d 字加省略号，得 %d 字", PreviewRunes, len([]rune(strings.TrimSuffix(got, "…"))))
	}
}

// 审计里的地址不留账号密码与查询串：两者都可能装着密钥。
func TestURL(t *testing.T) {
	cases := []struct{ raw, want string }{
		{"https://api.example.com/v1", "https://api.example.com/v1"},
		{"  https://api.example.com/v1  ", "https://api.example.com/v1"},
		{"https://user:pass@api.example.com/v1", "https://api.example.com/v1"},
		{"https://sk-secret@api.example.com/v1", "https://api.example.com/v1"},
		{"https://api.example.com/v1?key=sk-secret", "https://api.example.com/v1"},
		{"https://u:p@h.example/v1?api_key=x#frag", "https://h.example/v1"},
		{"socks5://127.0.0.1:1080", "socks5://127.0.0.1:1080"},
		{"http://127.0.0.1:8888/search", "http://127.0.0.1:8888/search"},
		{"", ""},
		{"not a url", ""},
		{"sk-secret", ""},
	}
	for _, c := range cases {
		if got := URL(c.raw); got != c.want {
			t.Errorf("URL(%q) = %q，应为 %q", c.raw, got, c.want)
		}
	}
}

// 词表里的每个动作在审计页都有中文名：两边各登记一次，漏了页面那一半，下拉与操作列就露出代码。
func TestFacetActionsHavePageLabels(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "web", "src", "features", "audit", "auditColumns.tsx"))
	if err != nil {
		t.Fatalf("读审计页的列定义: %v", err)
	}
	source := string(src)
	start := strings.Index(source, "const ACTION_LABEL")
	if start < 0 {
		t.Fatal("审计页的列定义里找不到 ACTION_LABEL")
	}
	block, _, ok := strings.Cut(source[start:], "\n}\n")
	if !ok {
		t.Fatal("ACTION_LABEL 没有收尾")
	}
	for _, action := range FacetActions {
		if !strings.Contains(block, "'"+action+"':") {
			t.Errorf("动作 %s 在审计页没有中文名（auditColumns.tsx 的 ACTION_LABEL）", action)
		}
	}
}
