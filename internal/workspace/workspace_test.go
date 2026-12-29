package workspace

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() }) // Windows 上打开着的目录句柄会让临时目录删不掉
	return s
}

func TestWriteReadDeleteRoundtrip(t *testing.T) {
	s := newTestStore(t)
	if err := s.Write("task-1/out/scripts/scan.sh", []byte("#!/bin/sh\necho hi\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	fc, err := s.Read("task-1/out/scripts/scan.sh")
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if fc.Binary || fc.Content != "#!/bin/sh\necho hi\n" {
		t.Fatalf("内容不符: %+v", fc)
	}
	tree, err := s.Tree()
	if err != nil {
		t.Fatalf("tree: %v", err)
	}
	// task-1/ + task-1/work/ + task-1/work/scripts/ + 脚本文件
	if len(tree) != 4 {
		t.Fatalf("tree 应含 4 节点: %+v", tree)
	}
	if !tree[0].IsDir || tree[0].Path != "task-1/" || tree[0].Depth != 0 {
		t.Fatalf("顶层任务目录应在前: %+v", tree[0])
	}
	if err := s.Delete("task-1"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := s.Read("task-1/out/scripts/scan.sh"); err == nil {
		t.Fatal("删除后仍可读")
	}
}

// 空文件是合法的读取结果——「新建文件」建出来的就是空文件，工具也会留下空输出。读到空内容、
// Size 0，不是错误；把已有文件写空后同样可读。
func TestReadEmptyFile(t *testing.T) {
	s := newTestStore(t)
	if err := s.Write("task-1/out/empty.txt", nil); err != nil {
		t.Fatalf("write: %v", err)
	}
	fc, err := s.Read("task-1/out/empty.txt")
	if err != nil {
		t.Fatalf("读取空文件不应报错: %v", err)
	}
	if fc.Binary || fc.Content != "" || fc.Size != 0 || fc.Truncated {
		t.Fatalf("空文件内容不符: %+v", fc)
	}
	if err := s.Write("task-1/out/empty.txt", []byte("x")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := s.Write("task-1/out/empty.txt", nil); err != nil {
		t.Fatalf("write empty: %v", err)
	}
	if fc, err = s.Read("task-1/out/empty.txt"); err != nil || fc.Content != "" || fc.Size != 0 {
		t.Fatalf("写空后应读到空内容: err=%v fc=%+v", err, fc)
	}
}

// 真实文件系统上的树：最新的任务目录排首、组内聚合。目录名故意让字母序与时间序相反（旧目录 aaa、
// 新目录 zzz）——名字顺着字母序起（task-old / task-new）时，纯字典序也给出同样的结果，测不出排序失效。
func TestTreeNewestTaskFirst(t *testing.T) {
	s := newTestStore(t)
	_ = s.Write("aaa-old/work/a.txt", []byte("a"))
	_ = s.Write("mmm-mid/out/c.txt", []byte("c"))
	_ = s.Write("zzz-new/out/b.txt", []byte("b"))
	_ = s.Write("notes.md", []byte("n"))
	for name, days := range map[string]int{"aaa-old": 3, "mmm-mid": 2, "zzz-new": 1} {
		stamp := filepath.Join(s.Root(), name)
		past := time.Now().AddDate(0, 0, -days)
		require.NoError(t, os.Chtimes(stamp, past, past))
	}

	tree, err := s.Tree()
	require.NoError(t, err)
	var got []string
	for _, e := range tree {
		got = append(got, e.Path)
	}
	assert.Equal(t, []string{
		"zzz-new/", "zzz-new/out/", "zzz-new/out/b.txt",
		"mmm-mid/", "mmm-mid/out/", "mmm-mid/out/c.txt",
		"aaa-old/", "aaa-old/work/", "aaa-old/work/a.txt",
		"notes.md",
	}, got, "顶层目录按修改时间降序成组，组内聚合，顶层散文件殿后")
}

// SortTree 也给合并多处来的条目用（沙盒池里各台的树），直接对合成的条目排序。
func TestSortTree_NewestTopDirectoryFirst(t *testing.T) {
	at := func(day int) time.Time { return time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC) }
	in := []Entry{
		{Path: "notes.md", Depth: 0, ModTime: at(9)},
		{Path: "aaa-old/out/x.txt", Depth: 2, ModTime: at(9)}, // 子条目再新也不改变所属的组
		{Path: "mmm-mid/", Depth: 0, IsDir: true, ModTime: at(3)},
		{Path: "zzz-new/out/y.txt", Depth: 2, ModTime: at(5)},
		{Path: "aaa-old/", Depth: 0, IsDir: true, ModTime: at(1)},
		{Path: "zzz-new/", Depth: 0, IsDir: true, ModTime: at(5)},
	}
	SortTree(in)
	var got []string
	for _, e := range in {
		got = append(got, e.Path)
	}
	assert.Equal(t, []string{
		"zzz-new/", "zzz-new/out/y.txt", "mmm-mid/", "aaa-old/", "aaa-old/out/x.txt", "notes.md",
	}, got)
}

func TestReadBinaryFlagged(t *testing.T) {
	s := newTestStore(t)
	if err := s.Write("task-1/out/blob.bin", []byte{0xff, 0xfe, 0x00, 0x01}); err != nil {
		t.Fatal(err)
	}
	fc, err := s.Read("task-1/out/blob.bin")
	if err != nil || !fc.Binary {
		t.Fatalf("二进制应被标记: %+v err=%v", fc, err)
	}
}

func TestZipToDirectory(t *testing.T) {
	s := newTestStore(t)
	_ = s.Write("task-1/work/deep/poc.py", []byte("print(1)"))
	var buf strings.Builder
	if err := s.ZipTo("task-1/work", &zipWriterAdapter{&buf}); err != nil {
		t.Fatalf("zip: %v", err)
	}
	if buf.Len() == 0 {
		t.Fatal("zip 输出为空")
	}
	// zip 魔数
	if !strings.HasPrefix(buf.String(), "PK") {
		t.Fatal("输出不是 zip 格式")
	}
}

func TestOpenFileRejectsDir(t *testing.T) {
	s := newTestStore(t)
	_ = s.Write("task-1/x.txt", []byte("x"))
	if _, _, err := s.OpenFile("task-1"); err == nil {
		t.Fatal("目录应被 OpenFile 拒绝")
	}
	f, _, err := s.OpenFile("task-1/x.txt")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	_ = f.Close()
}

func TestHiddenTopLevelDirsExcludedFromFileSurface(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() }) // Windows 上打开着的目录句柄会让临时目录删不掉
	// 控制面中转层（附件暂存 .staging/）：落盘真实存在，文件面整体不可见
	if err := store.Write(".staging/pending/u1/a.txt", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := store.Write("task1/out/report.txt", []byte("y")); err != nil {
		t.Fatal(err)
	}

	tree, err := store.Tree()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range tree {
		if strings.HasPrefix(e.Path, ".staging") {
			t.Fatalf("树不应包含顶层点前缀子树: %s", e.Path)
		}
	}
	// resolve 不拒绝隐藏子树：下载与搬家通道仍可达
	if _, err := store.Stat(".staging/pending/u1/a.txt"); err != nil {
		t.Fatalf("隐藏子树应可经 resolve 读取: %v", err)
	}
	if err := store.MoveFile(".staging/pending/u1/a.txt", "task1/inbox/a.txt"); err != nil {
		t.Fatalf("隐藏子树应可搬出: %v", err)
	}
}

func TestUnicodeFileNamesAllowed(t *testing.T) {
	s := newTestStore(t)
	// 中文笔记名是真实需求（agent/用户都可能建），黑名单校验下必须合法
	if err := s.Write("任务-1/work/渗透笔记.md", []byte("# 笔记")); err != nil {
		t.Fatalf("中文文件名写入失败: %v", err)
	}
	fc, err := s.Read("任务-1/work/渗透笔记.md")
	if err != nil || fc.Binary || fc.Content != "# 笔记" {
		t.Fatalf("read: %+v err=%v", fc, err)
	}
	if err := s.Mkdir("任务-1/报告/最终版"); err != nil {
		t.Fatalf("中文目录创建失败: %v", err)
	}
}

func TestPathTraversalRejected(t *testing.T) {
	s := newTestStore(t)
	_ = s.Write("task-1/safe.txt", []byte("x"))
	for _, tc := range []struct{ rel string }{
		{"../task-1/safe.txt"},
		{"../../etc/passwd"},
		{"/etc/passwd"},
		{"a/../..\\b.txt"},
		{"sub/\x01ctl"},
	} {
		if _, err := s.Read(tc.rel); err == nil {
			t.Errorf("Read 应拒绝 %q", tc.rel)
		}
		if err := s.Write(tc.rel, []byte("x")); err == nil {
			t.Errorf("Write 应拒绝 %q", tc.rel)
		}
		if err := s.Delete(tc.rel); err == nil {
			t.Errorf("Delete 应拒绝 %q", tc.rel)
		}
	}
	if _, err := s.Read("task-1/safe.txt"); err != nil {
		t.Fatalf("合法路径被误拒: %v", err)
	}
}

func TestDeleteRootDenied(t *testing.T) {
	s := newTestStore(t)
	_ = s.Write("task-1/x.txt", []byte("x"))
	for _, rel := range []string{".", ""} {
		if err := s.Delete(rel); err == nil {
			t.Errorf("工作区根目录删除应被拒绝 (rel=%q)", rel)
		}
	}
	if _, err := os.Stat(filepath.Join(s.Root(), "task-1", "x.txt")); err != nil {
		t.Fatalf("误删任务目录: %v", err)
	}
}

// zipWriterAdapter 把 strings.Builder 适配为 io.Writer（测试内最小依赖）。
type zipWriterAdapter struct{ b *strings.Builder }

func (a *zipWriterAdapter) Write(p []byte) (int, error) { return a.b.Write(p) }

// 会话状态子树（state/）整体排除出文件面：树不显示、读写下载归档全拒绝
// （chromium 登录态等 $HOME 落盘是沙盒内部状态，不是操作员工件；数据保留在盘）。
func TestStateDirExcludedFromFileSurface(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() }) // Windows 上打开着的目录句柄会让临时目录删不掉
	if err := store.Write("asg-1/70bbf3bb/out/poc.py", []byte("print(1)")); err != nil {
		t.Fatal(err)
	}
	// 直接写盘模拟沙盒 $HOME 落盘（不经过文件 API）；state 在任务目录下
	// （<assignment>/<task>/state 两级分层），曾因排除判定停在单层时代整棵漏出
	if err := os.MkdirAll(filepath.Join(store.Root(), "asg-1", "70bbf3bb", "state", ".cache", "chromium"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Root(), "asg-1", "70bbf3bb", "state", ".cache", "chromium", "x"), []byte("junk"), 0o640); err != nil {
		t.Fatal(err)
	}

	tree, err := store.Tree()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range tree {
		if strings.HasPrefix(e.Path, "asg-1/70bbf3bb/state") {
			t.Fatalf("树不应包含 state 子树: %s", e.Path)
		}
	}
	if _, err := store.Read("asg-1/70bbf3bb/state/x"); err == nil {
		t.Fatal("Read 应拒绝 state 路径")
	}
	if err := store.Write("asg-1/70bbf3bb/state/x", []byte("x")); err == nil {
		t.Fatal("Write 应拒绝 state 路径")
	}
	if err := store.Delete("asg-1/70bbf3bb/state"); err == nil {
		t.Fatal("Delete 应拒绝 state 路径")
	}
	var zipBuf bytes.Buffer
	if err := store.ZipTo("asg-1/70bbf3bb", &zipBuf); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(zipBuf.Bytes()), int64(zipBuf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		if strings.Contains(f.Name, "state") {
			t.Fatalf("归档不应包含 state 子树: %s", f.Name)
		}
	}
	if _, err := store.Read("asg-1/70bbf3bb/out/poc.py"); err != nil {
		t.Fatalf("state 之外的读写不受影响: %v", err)
	}
}

// 沙箱可在工作区内创建任意符号链接：指向宿主文件的链接、以及「逃逸链接/尚不存在的子目录/文件」
// 都不得被读、写、下载或删除穿透。
func TestSymlinkEscapeRejected(t *testing.T) {
	s := newTestStore(t)
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("host-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(s.Root(), "task-1"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(s.Root(), "task-1", "leak.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(s.Root(), "task-1", "outdir")); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Read("task-1/leak.txt"); err == nil {
		t.Error("Read 不应跟随指向工作区外的文件链接")
	}
	if f, _, err := s.OpenFile("task-1/leak.txt"); err == nil {
		_ = f.Close()
		t.Error("OpenFile 不应跟随指向工作区外的文件链接")
	}
	if err := s.Write("task-1/leak.txt", []byte("overwrite")); err == nil {
		t.Error("Write 不应经文件链接覆盖宿主文件")
	}
	if got, _ := os.ReadFile(secret); string(got) != "host-secret" {
		t.Fatalf("宿主文件被改写: %q", got)
	}
	if err := s.Write("task-1/outdir/new/x.txt", []byte("x")); err == nil {
		t.Error("Write 不应经目录链接在工作区外建目录/文件")
	}
	if _, err := os.Stat(filepath.Join(outside, "new")); err == nil {
		t.Fatal("工作区外被创建了目录")
	}
	if _, err := s.Read("task-1/outdir/secret.txt"); err == nil {
		t.Error("Read 不应经目录链接读到工作区外文件")
	}
	if err := s.Delete("task-1/outdir/secret.txt"); err == nil {
		t.Error("Delete 不应经目录链接删除工作区外文件")
	}
	if _, err := os.Stat(secret); err != nil {
		t.Fatalf("宿主文件被删除: %v", err)
	}
}

// 归档整个批次同样排除各任务的会话状态与顶层暂存区：排除按工作区根判定，
// 不按下载目录的相对路径——按相对路径判，下载批次时看到的是 <任务>/state，浏览器登录态
// 会被打进可分享的 ZIP。
func TestZipToBatchExcludesStateAndHidden(t *testing.T) {
	store := newTestStore(t)
	if err := store.Write("asg-1/t1/out/poc.py", []byte("print(1)")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		filepath.Join("asg-1", "t1", "state", "chromium", "Cookies"),
		filepath.Join(".staging", "c1", "a.txt"),
	} {
		full := filepath.Join(store.Root(), p)
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("secret"), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{"asg-1"} {
		var buf bytes.Buffer
		if err := store.ZipTo(dir, &buf); err != nil {
			t.Fatalf("ZipTo(%q): %v", dir, err)
		}
		zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
		if err != nil {
			t.Fatal(err)
		}
		var sawPoc bool
		for _, f := range zr.File {
			if strings.Contains(f.Name, "state") || strings.Contains(f.Name, ".staging") {
				t.Fatalf("ZipTo(%q) 不应包含会话状态或暂存区: %s", dir, f.Name)
			}
			sawPoc = sawPoc || strings.HasSuffix(f.Name, "out/poc.py")
		}
		if !sawPoc {
			t.Fatalf("ZipTo(%q) 应包含任务产物", dir)
		}
	}
}

// 搬入与同名上传交错：两边不能都报成功——搬入的检查与改名不是一个原子操作时，上传在两步之间
// 建出的同名文件会被改名静默顶掉，两个引用指向同一份内容。
func TestMoveFileNeverOverwritesConcurrentCreate(t *testing.T) {
	s := newTestStore(t)
	for i := 0; i < 500; i++ {
		src, dst := fmt.Sprintf("in/src-%d", i), fmt.Sprintf("inbox/f-%d", i)
		if err := s.Write(src, []byte("moved")); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var moveErr, writeErr error
		wg.Add(2)
		go func() { defer wg.Done(); moveErr = s.MoveFile(src, dst) }()
		go func() { defer wg.Done(); _, writeErr = s.WriteFrom(dst, strings.NewReader("uploaded"), 1<<10) }()
		wg.Wait()
		if moveErr == nil && writeErr == nil {
			got, _ := os.ReadFile(filepath.Join(s.Root(), "inbox", fmt.Sprintf("f-%d", i)))
			t.Fatalf("第 %d 轮搬入与上传都报成功，留下的是 %q：另一份被静默覆盖", i, got)
		}
		if moveErr != nil && !errors.Is(moveErr, ErrExists) {
			t.Fatalf("搬入失败只应是 ErrExists: %v", moveErr)
		}
	}
}

// 新建是独占创建：同名文件（或目录）已存在时报 ErrExists，原内容一字不动——
// 「新建」若走覆盖写，重名就是清空别人的文件。
func TestCreateNeverOverwritesExisting(t *testing.T) {
	s := newTestStore(t)
	if err := s.Create("task-1/out/poc.py", []byte("print(1)\n")); err != nil {
		t.Fatalf("首次新建: %v", err)
	}
	if err := s.Create("task-1/out/poc.py", nil); !errors.Is(err, ErrExists) {
		t.Fatalf("重名新建应报 ErrExists，得 %v", err)
	}
	fc, err := s.Read("task-1/out/poc.py")
	if err != nil {
		t.Fatal(err)
	}
	if fc.Content != "print(1)\n" {
		t.Fatalf("重名新建不得改动原文件，内容变成 %q", fc.Content)
	}
	if err := s.Create("task-1/out", nil); !errors.Is(err, ErrExists) {
		t.Fatalf("与目录重名应报 ErrExists，得 %v", err)
	}
	if err := s.Create("../escape", nil); err == nil {
		t.Fatal("穿越路径应被拒绝")
	}
}
