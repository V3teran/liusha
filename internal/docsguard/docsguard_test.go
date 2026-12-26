package docsguard

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// repoRoot 从测试运行目录（包目录）向上找仓库根（AGENTS.md 所在）。
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for range 6 {
		if _, err := os.Stat(filepath.Join(dir, "AGENTS.md")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	t.Fatal("向上找不到 AGENTS.md（仓库根）")
	return ""
}

// testFuncPattern 只认测试函数的声明（func TestXxx(t *testing.T)），不认同名符号的其他用法。
var testFuncPattern = regexp.MustCompile(`func ((?:Test|Fuzz|Benchmark)[A-Z]\w*)\(`)

// TestManualNamedTestsExist：手册里点名的每个测试（`Test…` / `Fuzz…`）在仓库测试代码里
// 必须有同名声明。手册的「这条不变式有测试守着」全靠它点名——点名随重命名失效时这条先红。
func TestManualNamedTestsExist(t *testing.T) {
	root := repoRoot(t)
	raw, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	refPattern := regexp.MustCompile("`((?:Test|Fuzz|Benchmark)[A-Z]\\w*)`")
	seen := map[string]bool{}
	for _, m := range refPattern.FindAllStringSubmatch(string(raw), -1) {
		seen[m[1]] = true
	}
	if len(seen) == 0 {
		t.Fatal("手册里没有点名任何测试：映射 pass 没有落地或反引号丢了")
	}

	// 收集全仓测试函数名（跳过 vendor 与 node_modules）。
	declared := map[string]bool{}
	err = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err //nolint:nilerr // 读不了的测试文件跳过整棵子树，不因此拦文档守门
		}
		if d.IsDir() {
			name := d.Name()
			if name == "vendor" || name == "node_modules" || name == "web" || strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err //nolint:nilerr // 同上
		}
		for _, m := range testFuncPattern.FindAllSubmatch(b, -1) {
			declared[string(m[1])] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	for name := range seen {
		if !declared[name] {
			t.Errorf("手册点名的测试 %s 在仓库里不存在（重命名后手册没跟上）", name)
		}
	}
}
