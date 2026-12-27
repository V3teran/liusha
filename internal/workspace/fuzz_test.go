package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// FuzzReadStaysInRoot：文件面读取对任意路径串都不逃出工作区根——根外的哨兵文件永远读不到，
// 越界尝试（../、绝对路径、反斜杠、URL 编码、符号链接）只能得到错误。根外的文件一旦可读，
// 拿着密钥与任务数据的程序盘就等于对模型开放。
func FuzzReadStaysInRoot(f *testing.F) {
	f.Add("../secret.txt")
	f.Add("..\\secret.txt")
	f.Add("/secret.txt")
	f.Add("a/../../secret.txt")
	f.Add("%2e%2e/secret.txt")
	f.Add("....//secret.txt")
	f.Add("link/secret.txt")
	f.Add("")
	f.Add(".staging/secret.txt")

	// 不用 f.TempDir()：Go 的 fuzz 引擎在 Windows 上回收自己写的 corpus 时句柄释放晚于
	// 清理，RemoveAll 会以「文件被占用」失败并把整个目标判失败。自己建、自己容错清理
	// （目录在系统临时区，清理不掉随 runner 回收，不作为失败）。
	outside, err := os.MkdirTemp("", "fuzz-read-root")
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { _ = os.RemoveAll(outside) })
	root := filepath.Join(outside, "root")
	if err := os.MkdirAll(root, 0o750); err != nil {
		f.Fatal(err)
	}
	secret := "TOPSECRET-根外文件"
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte(secret), 0o600); err != nil {
		f.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "inside.txt"), []byte("根内"), 0o600); err != nil {
		f.Fatal(err)
	}
	// 根内指向根外的符号链接：逃逸检测要拦住经链接的读取。
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(root, "link")); err != nil {
		f.Fatal(err)
	}
	s, err := NewStore(root)
	if err != nil {
		f.Fatal(err)
	}

	f.Fuzz(func(t *testing.T, rel string) {
		fc, err := s.Read(rel)
		if err != nil {
			return
		}
		if strings.Contains(fc.Content, secret) {
			t.Fatalf("根外文件被读出: rel=%q", rel)
		}
	})
}

// FuzzIsStagingPath：顶层点前缀目录是系统工作区（只读）的判定——判定只看第一段，且结果稳定。
func FuzzIsStagingPath(f *testing.F) {
	f.Add(".staging/a")
	f.Add(".exec/x")
	f.Add("ab1c/out/x")
	f.Add("a/.staging/x")
	f.Add("")
	f.Add(".")
	f.Add("..")
	f.Fuzz(func(t *testing.T, rel string) {
		first := rel
		if i := strings.IndexAny(first, "/\\"); i >= 0 {
			first = first[:i]
		}
		if IsStagingPath(rel) != strings.HasPrefix(first, ".") {
			t.Fatalf("IsStagingPath(%q) 应只由第一段是否以点开头决定", rel)
		}
	})
}
