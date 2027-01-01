package taskfiles

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/sandbox/sandboxtest"
	"github.com/V3teran/liusha/internal/sandbox/server"
	"github.com/V3teran/liusha/internal/workspace"
)

var ctx = context.Background()

// fixture 是一套任务文件面：两台真实沙盒（各自的盘在临时目录）、api 本机的暂存区，以及
// 「任务 → 沙盒」的一份分配表。
type fixture struct {
	router  *Router
	staging *workspace.Store
	roots   map[string]string // 沙盒名 → 它的工作区根
	dials   *dialer           // 被请求过的沙盒名（按顺序）
}

// dialer 记下路由器问了哪些沙盒：名字不在池里的那台也记（用来核对没有去碰别的沙盒）。
type dialer struct {
	pool *sandbox.Pool
	seen []string
}

func (d *dialer) Names() []string { return d.pool.Names() }

func (d *dialer) Files(name string) (sandbox.Files, error) {
	d.seen = append(d.seen, name)
	return d.pool.Files(name)
}

const (
	asgA  = "11111111-1111-4111-8111-111111111111"
	asgB  = "22222222-2222-4222-8222-222222222222"
	taskA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" // 在沙盒 a
	taskB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb" // 在沙盒 b
)

// newFixture 起两台沙盒，任务 A / B 分别钉在 a / b 上。
func newFixture(t *testing.T) *fixture {
	t.Helper()
	pool, roots := sandboxtest.Pool(t, "a", "b")
	staging, err := workspace.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = staging.Close() }) // Windows 上打开着的目录句柄会让临时目录删不掉
	d := &dialer{pool: pool}
	assign := map[string]string{taskA: "a", taskB: "b"}
	r := New(d, func(_ context.Context, taskID string) (string, error) {
		name, ok := assign[taskID]
		if !ok {
			return "", fs.ErrNotExist
		}
		return name, nil
	}, staging)
	return &fixture{router: r, staging: staging, roots: roots, dials: d}
}

// write 直接在某个沙盒的盘上放一个文件（绕过路由器，模拟沙盒里的命令产出的文件）。
func (f *fixture) write(t *testing.T, sandboxName, rel, body string) {
	t.Helper()
	p := filepath.Join(f.roots[sandboxName], filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// 树是各台沙盒合并出来的，暂存区不在树上（它是 api 本机的中转层）。
func TestTree_MergesSandboxes(t *testing.T) {
	f := newFixture(t)
	f.write(t, "a", asgA+"/"+taskA+"/out/a.txt", "A")
	f.write(t, "b", asgB+"/"+taskB+"/out/b.txt", "B")

	entries, unreachable, err := f.router.Tree(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(unreachable) != 0 {
		t.Fatalf("两台都可达，不应有缺的沙盒: %v", unreachable)
	}
	got := map[string]bool{}
	for _, e := range entries {
		got[e.Path] = true
	}
	for _, want := range []string{
		asgA + "/", asgA + "/" + taskA + "/", asgA + "/" + taskA + "/out/", asgA + "/" + taskA + "/out/a.txt",
		asgB + "/", asgB + "/" + taskB + "/", asgB + "/" + taskB + "/out/", asgB + "/" + taskB + "/out/b.txt",
	} {
		if !got[want] {
			t.Errorf("树里缺 %s：%v", want, got)
		}
	}
	if got[StagingTop+"/"] {
		t.Error("暂存区是 api 本机的中转层，不应出现在任务文件树上")
	}
}

// 同一批次目录在几台沙盒上都有时并成一项（取最新的修改时间），不重复列出。
func TestTree_MergesSameDirectory(t *testing.T) {
	f := newFixture(t)
	f.write(t, "a", asgA+"/"+taskA+"/out/a.txt", "A")
	f.write(t, "b", asgA+"/"+taskB+"/out/b.txt", "B")

	entries, _, err := f.router.Tree(ctx)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if e.Path == asgA+"/" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("同一批次目录应只出现一次，得 %d 次", n)
	}
}

// mustServer 起一台真实沙盒（临时工作区），返回它的地址。
func mustServer(t *testing.T) string {
	t.Helper()
	srv := server.New(server.Config{Token: "t", WorkspaceDir: t.TempDir()})
	ts := httptest.NewServer(srv.Handler())
	// 先关服务再放临时目录：文件接口的工作区根句柄开着时，Windows 上删不掉那个目录
	t.Cleanup(func() { _ = srv.Close() })
	t.Cleanup(ts.Close)
	return ts.URL
}

// 连不上的沙盒跳过、名字交回调用方（页面据此提示缺了哪台），树照常给出其余各台的。
func TestTree_ReportsUnreachable(t *testing.T) {
	pool := sandbox.NewPool(map[string]string{
		"up":   mustServer(t),
		"dead": "http://127.0.0.1:1", // 没有人监听
	}, "t")
	staging, err := workspace.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = staging.Close() })
	r := New(pool, func(context.Context, string) (string, error) { return "up", nil }, staging)

	entries, unreachable, err := r.Tree(ctx)
	if err != nil {
		t.Fatalf("一台连不上不该让整棵树失败: %v", err)
	}
	if len(unreachable) != 1 || unreachable[0] != "dead" {
		t.Fatalf("应报出连不上的 sandbox，得 %v", unreachable)
	}
	if entries == nil {
		t.Fatal("其余各台照常给出树（空也是空切片，不是 nil）")
	}
}

// 任务目录的读写都落在它所属的那台沙盒上。
func TestTaskPathsGoToOwningSandbox(t *testing.T) {
	f := newFixture(t)
	if err := f.router.Write(ctx, asgB+"/"+taskB+"/out/x.txt", []byte("hi")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.roots["b"], asgB, taskB, "out", "x.txt")); err != nil {
		t.Fatalf("任务 B 的文件应落在沙盒 b: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.roots["a"], asgB, taskB, "out", "x.txt")); !os.IsNotExist(err) {
		t.Fatalf("不得写到另一台沙盒上: %v", err)
	}
	fc, err := f.router.Read(ctx, asgB+"/"+taskB+"/out/x.txt")
	if err != nil {
		t.Fatal(err)
	}
	if fc.Content != "hi" {
		t.Fatalf("读回的内容不符: %q", fc.Content)
	}
}

// 任务已不在库里、工作区里还留着它的目录：它不是任何一台沙盒专属的任务目录，按批次层处理——
// 读逐台找得到就读，写一律拒绝（写入没有确定的落点）。
func TestTaskPaths_DeletedTaskDir(t *testing.T) {
	f := newFixture(t)
	const gone = "99999999-9999-4999-8999-999999999999"
	f.write(t, "b", asgA+"/"+gone+"/out/x.txt", "leftover")
	if fc, err := f.router.Read(ctx, asgA+"/"+gone+"/out/x.txt"); err != nil || fc.Content != "leftover" {
		t.Fatalf("已删任务留下的文件应读得到，得 %+v %v", fc, err)
	}
	if _, err := f.router.Read(ctx, asgA+"/"+gone+"/out/missing.txt"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("哪台上都没有的按不存在报，得 %v", err)
	}
	if err := f.router.Write(ctx, asgA+"/"+gone+"/out/x.txt", []byte("y")); !errors.Is(err, ErrOutsideTask) {
		t.Fatalf("已删任务的目录不可写，得 %v", err)
	}
}

// 任务还在、但它钉的沙盒已不在配置里：这是要报给操作员的配置问题（不然文件看起来「不见了」），
// 不悄悄按批次层去别的沙盒里找。
func TestTaskPaths_SandboxNotInPool(t *testing.T) {
	f := newFixture(t)
	f.router.sandbox = func(context.Context, string) (string, error) { return "gone", nil }
	_, err := f.router.Read(ctx, asgA+"/"+taskA+"/out/x.txt")
	if !errors.Is(err, sandbox.ErrNotInPool) {
		t.Fatalf("沙盒不在池里应原样报出，得 %v", err)
	}
}

// 第二段不是任务 ID（批次层下的散目录）、或任务已经从库里删掉但工作区里还留着目录：都不是任何
// 一台沙盒专属的任务目录，按批次层处理——读在哪台上有就读哪台，写一律拒绝。
func TestPaths_SecondSegmentIsNotATask(t *testing.T) {
	f := newFixture(t)
	f.write(t, "a", asgA+"/notes/x.txt", "leftover")
	if fc, err := f.router.Read(ctx, asgA+"/notes/x.txt"); err != nil || fc.Content != "leftover" {
		t.Fatalf("批次层下的散文件应读得到，得 %+v %v", fc, err)
	}
	if _, err := f.router.Read(ctx, asgA+"/notes/missing.txt"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("哪台上都没有的文件按不存在报，得 %v", err)
	}
	if err := f.router.Write(ctx, asgA+"/notes/x.txt", []byte("y")); !errors.Is(err, ErrOutsideTask) {
		t.Fatalf("不属于任何任务目录的路径不可写，得 %v", err)
	}
}

// 文件只能建在任务目录里：批次层与工作区根不属于任何一台沙盒，写入一律拒绝。
func TestWrite_RefusesOutsideTask(t *testing.T) {
	f := newFixture(t)
	for _, rel := range []string{"scratch.txt", asgA + "/inventory.txt", asgA + "/"} {
		if err := f.router.Write(ctx, rel, []byte("x")); !errors.Is(err, ErrOutsideTask) {
			t.Errorf("%s 应拒绝（不在任务目录里），得 %v", rel, err)
		}
		if err := f.router.Mkdir(ctx, rel); !errors.Is(err, ErrOutsideTask) {
			t.Errorf("建目录 %s 应拒绝，得 %v", rel, err)
		}
	}
}

// 暂存区由附件包自己写：文件接口不往那里写（读与下载照常，附件经下载通道取回）。
func TestWrite_StagingIsReadOnly(t *testing.T) {
	f := newFixture(t)
	rel := StagingTop + "/pending/upload-1/note.txt"
	if err := f.router.Write(ctx, rel, []byte("x")); !errors.Is(err, workspace.ErrStagingReadOnly) {
		t.Fatalf("暂存区不可写，得 %v", err)
	}
	// 系统自己（附件包）写的暂存件读得到
	if err := f.staging.Write("pending/upload-1/note.txt", []byte("draft")); err != nil {
		t.Fatal(err)
	}
	fc, err := f.router.Read(ctx, rel)
	if err != nil {
		t.Fatal(err)
	}
	if fc.Content != "draft" || fc.Path != rel {
		t.Fatalf("应读出暂存件（Path 仍是树里的路径），得 %+v", fc)
	}
}

// 批次目录可能横跨几台沙盒：删除对每台都做，一台没有不算失败。
func TestDelete_BatchDirAcrossSandboxes(t *testing.T) {
	f := newFixture(t)
	f.write(t, "a", asgA+"/"+taskA+"/out/a.txt", "A")
	f.write(t, "b", asgA+"/"+taskB+"/out/b.txt", "B")

	if err := f.router.Delete(ctx, asgA); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b"} {
		if _, err := os.Stat(filepath.Join(f.roots[name], asgA)); !os.IsNotExist(err) {
			t.Errorf("沙盒 %s 上的批次目录应已删除: %v", name, err)
		}
	}
}

// 打包一个跨沙盒的批次目录：各台的包合成一个，同名条目（批次目录本身）只留一份。
func TestZip_BatchDirAcrossSandboxes(t *testing.T) {
	f := newFixture(t)
	f.write(t, "a", asgA+"/"+taskA+"/out/a.txt", "A")
	f.write(t, "b", asgA+"/"+taskB+"/out/b.txt", "B")

	var buf bytes.Buffer
	if err := f.router.Zip(ctx, asgA, &buf); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatalf("应为合法 zip: %v", err)
	}
	names := map[string]int{}
	for _, e := range zr.File {
		names[e.Name]++
	}
	// 沙盒打包时带上被下载目录本身的名字（asgA/），两台各打一份，合包时同名条目只留一份
	for _, want := range []string{asgA + "/" + taskA + "/out/a.txt", asgA + "/" + taskB + "/out/b.txt"} {
		if names[want] != 1 {
			t.Errorf("包里应有 %s（一份），得 %d", want, names[want])
		}
	}
	for name, n := range names {
		if n > 1 {
			t.Errorf("%s 在包里出现了 %d 次", name, n)
		}
	}
}

// 工作区根下的散文件（旧版直接放在根上的产物）读得到：在哪台上就读哪台。
func TestRead_ScatteredFile(t *testing.T) {
	f := newFixture(t)
	f.write(t, "b", "loose.txt", "scattered")
	fc, err := f.router.Read(ctx, "loose.txt")
	if err != nil {
		t.Fatal(err)
	}
	if fc.Content != "scattered" {
		t.Fatalf("应读出散文件，得 %q", fc.Content)
	}
}

// 下载通道：任务目录里的文件原样流出、字节数正确。
func TestOpen_StreamsFile(t *testing.T) {
	f := newFixture(t)
	body := "0123456789"
	if err := f.router.Write(ctx, asgA+"/"+taskA+"/out/data.bin", []byte(body)); err != nil {
		t.Fatal(err)
	}
	rc, n, err := f.router.Open(ctx, asgA+"/"+taskA+"/out/data.bin")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	if n != int64(len(body)) {
		t.Fatalf("字节数不符: %d", n)
	}
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != body {
		t.Fatalf("内容不符: %q", got)
	}
}

// 独占新建：重名回 workspace.ErrExists（不覆盖）。
func TestCreate_RefusesExisting(t *testing.T) {
	f := newFixture(t)
	rel := asgA + "/" + taskA + "/out/poc.py"
	if err := f.router.Create(ctx, rel, []byte("v1")); err != nil {
		t.Fatal(err)
	}
	if err := f.router.Create(ctx, rel, []byte("v2")); !errors.Is(err, workspace.ErrExists) {
		t.Fatalf("重名新建应报已存在，得 %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(f.roots["a"], filepath.FromSlash(rel))); err != nil || string(b) != "v1" {
		t.Fatalf("原文件不得被改动: %q %v", b, err)
	}
}

// StagingRel 只认顶层那一段：.staging 前缀但不在第一段的不是暂存路径；认出来的结果不带前导斜杠。
func TestStagingRel(t *testing.T) {
	cases := []struct {
		rel  string
		want string
		ok   bool
	}{
		{".staging", "", true},
		{".staging/", "", true},
		{".staging/conv/1/a.txt", "conv/1/a.txt", true},
		{"/.staging/conv/a.txt", "conv/a.txt", true},
		{".staging//", "", true},
		{".staging//conv/a.txt", "conv/a.txt", true},
		{".staging///", "", true},
		{".staging/../secret", "../secret", true},
		{"asg/.staging/a.txt", "", false},
		{".stagingx/a.txt", "", false},
		{"out/a.txt", "", false},
	}
	for _, c := range cases {
		got, ok := StagingRel(c.rel)
		if got != c.want || ok != c.ok {
			t.Errorf("StagingRel(%q) = %q, %v，期望 %q, %v", c.rel, got, ok, c.want, c.ok)
		}
	}
}
