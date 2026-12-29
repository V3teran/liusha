package attachment

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/sandbox/sandboxtest"
	"github.com/V3teran/liusha/internal/workspace"
)

var ctx = context.Background()

// stores 是一套附件环境：api 本机的暂存目录与一台真实的沙盒（任务文件在它的盘上，ws 直接看它的盘）。
type stores struct {
	staging *workspace.Store
	ws      *workspace.Store // 沙盒 main 的工作区（核对落位结果用）
	root    string
}

// stat 按树里的路径看文件：暂存的在 api 本机，其余在沙盒的盘上。
func (st stores) stat(rel string) (os.FileInfo, error) {
	if strings.HasPrefix(rel, ".staging/") {
		return st.staging.Stat(local(rel))
	}
	return st.ws.Stat(rel)
}

func newStores(t *testing.T) (*Store, stores) {
	t.Helper()
	staging, err := workspace.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = staging.Close() }) // Windows 上打开着的目录句柄会让临时目录删不掉
	pool, roots := sandboxtest.Pool(t, "main")
	ws, err := workspace.NewStore(roots["main"])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Close() })
	return NewStore(staging, pool), stores{staging: staging, ws: ws, root: roots["main"]}
}

// task 是任务 task-1（批次 asg-1，钉在沙盒 main）在会话 conv-1 里的落位目标。
var task = Dest{ConversationID: "conv-1", AssignmentID: "asg-1", TaskID: "task-1", Sandbox: "main"}

// TestSaveAndMaterialize 走通主链：pending 上传 → 随下发搬进 inbox；同名冲突
// 落 -1 后缀不互顶；已落位的引用（随续接重发）原样沿用。
func TestSaveAndMaterialize(t *testing.T) {
	s, st := newStores(t)

	ref, err := s.SaveUpload(ctx, Dest{UploadID: "upload-1"}, strings.NewReader("hello targets"), "targets.txt", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(ref.Path, ".staging/pending/upload-1/") {
		t.Fatalf("pending 落点不符: %s", ref.Path)
	}

	mat, err := s.Materialize(ctx, task, []Ref{ref})
	if err != nil {
		t.Fatal(err)
	}
	if len(mat) != 1 || mat[0].Path != path.Join("asg-1", "task-1", "inbox", "targets.txt") {
		t.Fatalf("落位路径不符: %+v", mat)
	}
	if _, err := st.stat(ref.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("暂存原件应已搬走: %v", err)
	}

	// 任务会话直落 inbox
	direct, err := s.SaveUpload(ctx, Dest{AssignmentID: "asg-1", TaskID: "task-1", Sandbox: "main"}, strings.NewReader("dict"), "rockyou.txt", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(direct.Path, path.Join("asg-1", "task-1", "inbox/")) {
		t.Fatalf("任务直落路径不符: %s", direct.Path)
	}

	// 再传同名 targets.txt（随续接）→ -1 后缀，原件保留
	if _, err := s.SaveUpload(ctx, Dest{UploadID: "upload-2"}, strings.NewReader("v2"), "targets.txt", 1<<20); err != nil {
		t.Fatal(err)
	}
	mat2, err := s.Materialize(ctx, task, []Ref{{Name: "targets.txt", Path: ".staging/pending/upload-2/targets.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	if mat2[0].Path != path.Join("asg-1", "task-1", "inbox", "targets-1.txt") {
		t.Fatalf("重名应落 -1 后缀: %+v", mat2)
	}
	// 原件与后缀件并存
	for _, p := range []string{mat[0].Path, mat2[0].Path} {
		if _, err := st.stat(p); err != nil {
			t.Fatalf("落位件应并存: %s: %v", p, err)
		}
	}
}

// TestMaterializeRejectsForeignPath：引用防伪造——跨任务 inbox、会话外暂存、
// 路径穿越一律整批拒绝。
func TestMaterializeRejectsForeignPath(t *testing.T) {
	s, st := newStores(t)
	// 造一个别人的 inbox 件
	if err := st.ws.Write("asg-x/task-x/inbox/secret.txt", []byte("x")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		"asg-x/task-x/inbox/secret.txt",  // 其他任务 inbox
		".staging/conv/other-conv/a.txt", // 其他会话暂存
		"../../etc/passwd",               // 穿越（resolve 拒绝）
		"no-such-file.txt",               // 根外不存在
	} {
		if _, err := s.Materialize(ctx, task, []Ref{{Name: "a", Path: p}}); err == nil {
			t.Fatalf("非法引用应拒绝: %s", p)
		}
	}

	// 合法根内但文件已失踪（pending 超期被清扫后旧草稿才发送）：过期语义，
	// 带文件名供重新上传，不泄漏内部路径
	_, err := s.Materialize(ctx, task,
		[]Ref{{Name: "one.txt", Path: ".staging/pending/swept/one.txt"}})
	if !errors.Is(err, ErrRefExpired) {
		t.Fatalf("合法根内失踪应报过期，得 %v", err)
	}
	if !strings.Contains(err.Error(), "one.txt") || strings.Contains(err.Error(), ".staging") {
		t.Fatalf("过期错误应带文件名且不泄漏内部路径: %v", err)
	}
}

// TestRemoveStaging：会话删除收口——本会话暂存整目录删除，他者不受波及。
func TestRemoveStaging(t *testing.T) {
	s, st := newStores(t)
	if _, err := s.SaveUpload(ctx, Dest{ConversationID: "conv-1"}, strings.NewReader("x"), "a.txt", 1<<20); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveUpload(ctx, Dest{ConversationID: "conv-2"}, strings.NewReader("y"), "b.txt", 1<<20); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveStaging("conv-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.stat(convStagingRel("conv-1")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("conv-1 暂存应已删除: %v", err)
	}
	if _, err := st.stat(convStagingRel("conv-2") + "/b.txt"); err != nil {
		t.Fatalf("conv-2 暂存不应波及: %v", err)
	}
	// 不存在的会话：no-op
	if err := s.RemoveStaging("conv-none"); err != nil {
		t.Fatalf("无暂存应视为清理成功: %v", err)
	}
}

// TestSweepStalePending：超期 pending 目录整目录清扫，新鲜目录保留。
func TestSweepStalePending(t *testing.T) {
	s, st := newStores(t)
	if _, err := s.SaveUpload(ctx, Dest{UploadID: "old"}, strings.NewReader("x"), "a.txt", 1<<20); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveUpload(ctx, Dest{UploadID: "fresh"}, strings.NewReader("y"), "b.txt", 1<<20); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(filepath.Join(st.staging.Root(), "pending", "old"), old, old); err != nil {
		t.Fatal(err)
	}
	s.SweepStalePending(24 * time.Hour)
	if _, err := st.stat(pendingStagingRel("old")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("超期 pending 应被清扫: %v", err)
	}
	if _, err := st.stat(pendingStagingRel("fresh") + "/b.txt"); err != nil {
		t.Fatalf("新鲜 pending 应保留: %v", err)
	}
}

// TestInlineTexts：小文本内联原文；二进制占位；越权/失踪引用不进内容、给可见占位。
func TestInlineTexts(t *testing.T) {
	s, _ := newStores(t)
	if _, err := s.SaveUpload(ctx, Dest{ConversationID: "conv-1"}, strings.NewReader("192.168.1.1\n192.168.1.2"), "targets.txt", 1<<20); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveUpload(ctx, Dest{ConversationID: "conv-1"}, strings.NewReader(string([]byte{0x00, 0x01, 0x02})), "shell.bin", 1<<20); err != nil {
		t.Fatal(err)
	}
	dest := Dest{ConversationID: "conv-1"}
	out, err := s.InlineTexts(ctx, dest, []Ref{
		{Name: "targets.txt", Path: ".staging/conv/conv-1/targets.txt"},
		{Name: "shell.bin", Path: ".staging/conv/conv-1/shell.bin"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "192.168.1.1") || !strings.Contains(out, "附件 1：targets.txt") {
		t.Fatalf("小文本应内联: %s", out)
	}
	if !strings.Contains(out, "shell.bin") || strings.Contains(out, "\x00") {
		t.Fatalf("二进制应占位说明且不进内容: %s", out)
	}
	if empty, _ := s.InlineTexts(ctx, dest, nil); empty != "" {
		t.Fatalf("空引用应返回空串: %q", empty)
	}

	// 引用防伪造与落位同源：越权路径不落原文，合法根内失踪给过期语义
	leak, err := s.InlineTexts(ctx, dest, []Ref{
		{Name: "secret", Path: "asg-x/task-x/inbox/secret.txt"},
		{Name: "ghost", Path: ".staging/conv/conv-1/gone.txt"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(leak, "asg-x") {
		t.Fatalf("越权路径不得出现在 prompt 形态里: %s", leak)
	}
	if !strings.Contains(leak, "引用非法") || !strings.Contains(leak, "已过期或不存在") {
		t.Fatalf("越权/失踪应分别给可见占位: %s", leak)
	}
}

// TestManifest：清单携带 agent 可读的绝对路径（任务所属沙盒报告的工作区根 + 相对路径）与尺寸。
func TestManifest(t *testing.T) {
	s, st := newStores(t)
	m, err := s.Manifest(ctx, task, []Ref{{Name: "targets.txt", Size: 2048, Path: "asg-1/task-1/inbox/targets.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m, sandbox.AgentPath(st.root)+"/asg-1/task-1/inbox/targets.txt") {
		t.Fatalf("清单应含沙盒工作区内绝对路径: %s", m)
	}
	if !strings.Contains(m, "2.0 KB") {
		t.Fatalf("清单应含人类可读尺寸: %s", m)
	}
	if empty, _ := s.Manifest(ctx, task, nil); empty != "" {
		t.Fatal("空引用清单应为空串")
	}
}

// TestSanitizeName：目录成分、控制字符、前后空白点号全剥；空名回退 attachment。
func TestSanitizeName(t *testing.T) {
	cases := map[string]string{
		"../../etc/passwd":     "passwd",
		"C:\\evil\\path\\x.sh": "x.sh",
		"  .hidden.txt ":       "hidden.txt",
		"报\u0007告.txt":         "报告.txt",
		"":                     "attachment",
		"...":                  "attachment",
	}
	for in, want := range cases {
		if got := sanitizeName(in); got != want {
			t.Errorf("sanitizeName(%q) = %q, want %q", in, got, want)
		}
	}
}

// 并发同名上传：每次上传都得到独立落点、内容互不覆盖。
func TestSaveUploadConcurrentSameNameNoClobber(t *testing.T) {
	s, st := newStores(t)
	const n = 8
	type result struct {
		ref Ref
		err error
	}
	results := make(chan result, n)
	for i := 0; i < n; i++ {
		go func(i int) {
			ref, err := s.SaveUpload(ctx, Dest{UploadID: "u"}, strings.NewReader(strings.Repeat(string(rune('a'+i)), 64)), "same.txt", 1<<20)
			results <- result{ref, err}
		}(i)
	}
	seen := map[string]bool{}
	for i := 0; i < n; i++ {
		r := <-results
		if r.err != nil {
			t.Fatalf("上传失败: %v", r.err)
		}
		if seen[r.ref.Path] {
			t.Fatalf("两次上传落到同一路径: %s", r.ref.Path)
		}
		seen[r.ref.Path] = true
		got, err := st.staging.Read(local(r.ref.Path))
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Content) != 64 || strings.Count(got.Content, got.Content[:1]) != 64 {
			t.Fatalf("文件内容被交错写坏: %q", got.Content)
		}
	}
}

// 批内有一条已过期引用：整批拒绝，且有效引用原地不动（重试时仍可用）。
func TestMaterializeAllOrNothing(t *testing.T) {
	s, st := newStores(t)
	good, err := s.SaveUpload(ctx, Dest{ConversationID: "conv-1"}, strings.NewReader("ok"), "a.txt", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	expired := Ref{Name: "gone.txt", Path: path.Join(path.Dir(good.Path), "gone.txt")}

	_, err = s.Materialize(ctx, Dest{ConversationID: "conv-1", AssignmentID: "asg", TaskID: "t", Sandbox: "main"}, []Ref{good, expired})
	if !errors.Is(err, ErrRefExpired) {
		t.Fatalf("应因过期引用整批拒绝，得 %v", err)
	}
	if _, err := st.stat(good.Path); err != nil {
		t.Fatalf("有效引用不应被搬走: %v", err)
	}
	if _, err := st.stat(path.Join("asg", "t", "inbox", "a.txt")); err == nil {
		t.Fatal("拒绝的批次不应在 inbox 留下文件")
	}
}

// 任务会话直落 inbox 时撞名：请求体每次重发前倒回开头，后缀件内容完整。
func TestSaveUploadToSandboxRetriesWholeBodyOnClash(t *testing.T) {
	s, st := newStores(t)
	dest := Dest{AssignmentID: "asg-1", TaskID: "task-1", Sandbox: "main"}
	if _, err := s.SaveUpload(ctx, dest, strings.NewReader("first"), "dup.txt", 1<<20); err != nil {
		t.Fatal(err)
	}
	ref, err := s.SaveUpload(ctx, dest, strings.NewReader("second-body"), "dup.txt", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if ref.Path != "asg-1/task-1/inbox/dup-1.txt" {
		t.Fatalf("撞名应落 -1 后缀: %s", ref.Path)
	}
	got, err := st.ws.Read(ref.Path)
	if err != nil || got.Content != "second-body" {
		t.Fatalf("后缀件内容应完整: %q %v", got.Content, err)
	}
}

// 任务所属沙盒不在池里：明确报错，不落到别的沙盒上。
func TestSaveUploadUnknownSandbox(t *testing.T) {
	s, _ := newStores(t)
	_, err := s.SaveUpload(ctx, Dest{AssignmentID: "a", TaskID: "t", Sandbox: "gone"}, strings.NewReader("x"), "x.txt", 1<<20)
	if !errors.Is(err, sandbox.ErrNotInPool) {
		t.Fatalf("应报沙盒不在池里，得 %v", err)
	}
}

// 读附件时出错（任务所属的沙盒不可达）：占位行说「此刻读取失败」，不断言文件过大或是二进制——
// 文件可能很小、是纯文本，把故障说成文件的属性，助手据它回答，排障的人也会去查文件而不是查沙盒。
func TestInlineTexts_ReadFailureIsNotBlamedOnTheFile(t *testing.T) {
	s, _ := newStores(t)
	// 池里只有 main：任务钉在不存在的 ghost 上，取文件接口即出错。
	onGhost := Dest{ConversationID: "conv-1", AssignmentID: "asg-1", TaskID: "task-1", Sandbox: "ghost"}
	out, err := s.InlineTexts(ctx, onGhost, []Ref{{Name: "notes.txt", Size: 12, Path: "asg-1/task-1/inbox/notes.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "此刻读取失败") {
		t.Fatalf("读取出错应如实说读取失败: %q", out)
	}
	if strings.Contains(out, "过大或为二进制") {
		t.Fatalf("读取出错不该说成文件过大或为二进制: %q", out)
	}

	// 文件确实不在（沙盒可达、路径下没有它）：仍是「已过期或不存在」，两种情形分得开。
	inMain := Dest{ConversationID: "conv-1", AssignmentID: "asg-1", TaskID: "task-1", Sandbox: "main"}
	out, err = s.InlineTexts(ctx, inMain, []Ref{{Name: "gone.txt", Size: 12, Path: "asg-1/task-1/inbox/gone.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, ErrRefExpired.Error()) || strings.Contains(out, "读取失败") {
		t.Fatalf("文件不存在应说过期或不存在: %q", out)
	}
}
