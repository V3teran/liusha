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

// testFuncPattern 只认测试函数的声明（行首的 func TestXxx(），不认同名符号的其他用法：注释、
// 字符串、方法（func (s *T) TestXxx(）里出现同形字样不算声明——否则守卫能被一段示例文本喂饱。
var testFuncPattern = regexp.MustCompile(`(?m)^func ((?:Test|Fuzz|Benchmark)[A-Z]\w*)(?:\[[^\]\n]*\])?\(`)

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

	// 收集全仓测试函数名（跳过 vendor、node_modules、前端与 testdata——testdata 里的 _test.go
	// 是夹具，go 不编译它）。读不了的路径直接报错中止：没扫全的时候报绿，等于没守。
	declared := map[string]bool{}
	err = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if name == "vendor" || name == "node_modules" || name == "web" || name == "testdata" || strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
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

// TestTestFuncPattern_OnlyTopLevelDeclarations：守卫靠这个模式认「声明」。注释、字符串、方法与
// 缩进里的同形字样不算——手册点名了一个不存在的测试时，别处的一段示例文本不能替它过关。
func TestTestFuncPattern_OnlyTopLevelDeclarations(t *testing.T) {
	src := `package x

func TestReal(t *testing.T) {}
func FuzzReal(f *testing.F) {}
func BenchmarkReal(b *testing.B) {}
func TestGeneric[T any](t *testing.T) {}

// func TestInComment(t *testing.T) {}
const doc = "func TestInString(t *testing.T) {}"
func (s *T) TestMethod(t *testing.T) {}
	if true {
		func TestIndented(t *testing.T) {}
	}
`
	var got []string
	for _, m := range testFuncPattern.FindAllStringSubmatch(src, -1) {
		got = append(got, m[1])
	}
	want := []string{"TestReal", "FuzzReal", "BenchmarkReal", "TestGeneric"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("只该认出顶层的声明：得到 %v，想要 %v", got, want)
	}
}
