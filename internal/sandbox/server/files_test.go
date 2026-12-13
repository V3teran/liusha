package server

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/workspace"
)

// 文件接口是 api 的文件面经网络读写任务文件的唯一通道：路径相对工作区根，错误码与 workspace 的
// 哨兵一一对应，客户端据此还原成同样的错误（sandbox.HTTPClient 的文件方法）。

// status 发一次不带体的文件请求，返回状态码与响应体。
func (h *harness) status(t *testing.T, method, path string, body io.Reader) (int, []byte) {
	t.Helper()
	resp, err := h.do(method, path, body)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func fileURL(op, rel string) string {
	return "/files/" + op + "?path=" + url.QueryEscape(rel)
}

// 写、读、查、流过、打包、删：一圈走完，字节与元信息都对得上。
func TestFiles_RoundTrip(t *testing.T) {
	h := newHarness(t)
	const rel = "asg/task/out/a.txt"

	if code, body := h.status(t, http.MethodPut, fileURL("content", rel), strings.NewReader("hello")); code != http.StatusOK {
		t.Fatalf("写入应回 200，得 %d: %s", code, body)
	}
	var fc workspace.FileContent
	h.decode(t, http.MethodGet, fileURL("content", rel), nil, &fc)
	if fc.Content != "hello" || fc.Path != rel {
		t.Fatalf("读回的内容不符: %+v", fc)
	}

	var info sandbox.FileInfo
	h.decode(t, http.MethodGet, fileURL("stat", rel), nil, &info)
	if info.Size != 5 || info.IsDir || info.ModTime.IsZero() {
		t.Fatalf("文件信息不符: %+v", info)
	}

	resp, err := h.do(http.MethodGet, fileURL("raw", rel), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if got, _ := io.ReadAll(resp.Body); string(got) != "hello" {
		t.Fatalf("原样字节不符: %q", got)
	}
	if resp.ContentLength != 5 {
		t.Fatalf("Content-Length 不符: %d", resp.ContentLength)
	}

	resp, err = h.do(http.MethodGet, fileURL("zip", "asg/task/out"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	pkg, _ := io.ReadAll(resp.Body)
	zr, err := zip.NewReader(bytes.NewReader(pkg), int64(len(pkg)))
	if err != nil {
		t.Fatalf("应为合法 zip: %v", err)
	}
	if len(zr.File) == 0 {
		t.Fatal("包是空的")
	}

	if code, body := h.status(t, http.MethodDelete, "/files?path="+url.QueryEscape(rel), nil); code != http.StatusOK {
		t.Fatalf("删除应回 200，得 %d: %s", code, body)
	}
	if _, err := os.Stat(filepath.Join(h.root, filepath.FromSlash(rel))); !os.IsNotExist(err) {
		t.Fatalf("删除后文件应不在: %v", err)
	}
	if code, _ := h.status(t, http.MethodGet, fileURL("content", rel), nil); code != http.StatusNotFound {
		t.Fatalf("删掉的文件读应回 404，得 %d", code)
	}
}

// 独占新建：同名已存在 409，原内容不动；limit 必填且为正。
func TestFiles_CreateIsExclusive(t *testing.T) {
	h := newHarness(t)
	const rel = "asg/task/inbox/x.txt"
	if code, body := h.status(t, http.MethodPost, fileURL("content", rel)+"&limit=1024", strings.NewReader("v1")); code != http.StatusOK {
		t.Fatalf("新建应回 200，得 %d: %s", code, body)
	}
	if code, _ := h.status(t, http.MethodPost, fileURL("content", rel)+"&limit=1024", strings.NewReader("v2")); code != http.StatusConflict {
		t.Fatalf("重名新建应回 409，得 %d", code)
	}
	var fc workspace.FileContent
	h.decode(t, http.MethodGet, fileURL("content", rel), nil, &fc)
	if fc.Content != "v1" {
		t.Fatalf("原文件不得被改动: %q", fc.Content)
	}
	if code, _ := h.status(t, http.MethodPost, fileURL("content", "asg/task/inbox/y.txt"), strings.NewReader("x")); code != http.StatusBadRequest {
		t.Fatalf("缺 limit 应回 400，得 %d", code)
	}
}

// 超过 limit 的流式写入回 413（客户端据此还原成 workspace.ErrTooLarge）。
func TestFiles_CreateTooLargeIs413(t *testing.T) {
	h := newHarness(t)
	code, _ := h.status(t, http.MethodPost, fileURL("content", "asg/task/inbox/big.bin")+"&limit=4", strings.NewReader("01234"))
	if code != http.StatusRequestEntityTooLarge {
		t.Fatalf("超过 limit 应回 413，得 %d", code)
	}
	if _, err := os.Stat(filepath.Join(h.root, "asg", "task", "inbox", "big.bin")); !os.IsNotExist(err) {
		t.Fatalf("被拒的写入不得留下文件: %v", err)
	}
}

// 建目录与删目录。
func TestFiles_MkdirAndDeleteDir(t *testing.T) {
	h := newHarness(t)
	if code, body := h.status(t, http.MethodPost, fileURL("dir", "asg/task/out/sub"), nil); code != http.StatusOK {
		t.Fatalf("建目录应回 200，得 %d: %s", code, body)
	}
	if info, err := os.Stat(filepath.Join(h.root, "asg", "task", "out", "sub")); err != nil || !info.IsDir() {
		t.Fatalf("目录应已建好: %v", err)
	}
	if code, body := h.status(t, http.MethodDelete, "/files?path="+url.QueryEscape("asg/task/out"), nil); code != http.StatusOK {
		t.Fatalf("删目录应回 200，得 %d: %s", code, body)
	}
	if _, err := os.Stat(filepath.Join(h.root, "asg", "task", "out")); !os.IsNotExist(err) {
		t.Fatalf("目录应已删除: %v", err)
	}
}

// 沙盒自己的中转层（顶层点前缀目录）只读：命令执行的暂存根不许经文件接口写或删。
func TestFiles_InternalDirsAreReadOnly(t *testing.T) {
	h := newHarness(t)
	if err := os.MkdirAll(filepath.Join(h.root, ".exec", "out-1"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.root, ".exec", "out-1", "x.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path string
		body         io.Reader
	}{
		{http.MethodPut, fileURL("content", ".exec/x"), strings.NewReader("x")},
		{http.MethodPost, fileURL("content", ".exec/y") + "&limit=10", strings.NewReader("x")},
		{http.MethodPost, fileURL("dir", ".exec/z"), nil},
		{http.MethodDelete, "/files?path=" + url.QueryEscape(".exec/out-1/x.txt"), nil},
	} {
		if code, body := h.status(t, tc.method, tc.path, tc.body); code != http.StatusBadRequest {
			t.Errorf("%s %s 应回 400，得 %d: %s", tc.method, tc.path, code, body)
		}
	}
	if b, err := os.ReadFile(filepath.Join(h.root, ".exec", "out-1", "x.txt")); err != nil || string(b) != "keep" {
		t.Fatalf("被拒的操作不得改动中转层: %q %v", b, err)
	}
}

// 路径逃不出工作区根，两层各自把守：词法上的穿越序列（".."、绝对路径）当场拒绝（400）；
// 工作区里的符号链接指到根外，由 os.Root 在内核侧拒绝（不存在，404）。工作区内容来自不受信
// 的命令执行，两层都不能省。
func TestFiles_PathEscapes(t *testing.T) {
	h := newHarness(t)
	for _, rel := range []string{"../../etc/passwd", "/etc/passwd"} {
		if code, _ := h.status(t, http.MethodGet, fileURL("content", rel), nil); code != http.StatusBadRequest {
			t.Errorf("词法越界 %q 应回 400，得 %d", rel, code)
		}
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(h.root, "linkout")); err != nil {
		t.Skipf("平台不支持符号链接: %v", err)
	}
	// 逃逸被内核拒绝，报出来是「不存在」（400 或 404 都算拒绝——两种状态码都不带内容）
	if code, body := h.status(t, http.MethodGet, fileURL("content", "linkout/secret"), nil); code == http.StatusOK || strings.Contains(string(body), "\"content\":\"s\"") {
		t.Errorf("经符号链接逃出根必须读不到，得 %d: %s", code, body)
	}
	if code, body := h.status(t, http.MethodPut, fileURL("content", "linkout/new"), strings.NewReader("x")); code == http.StatusOK {
		t.Errorf("经符号链接写到根外必须失败，得 %d: %s", code, body)
	}
	if _, err := os.Stat(filepath.Join(outside, "new")); !os.IsNotExist(err) {
		t.Errorf("根外不得被写入: %v", err)
	}
}

// 树的形状与 api 用的一致（条目带 Path/Depth/IsDir）。
func TestFiles_Tree(t *testing.T) {
	h := newHarness(t)
	if code, body := h.status(t, http.MethodPut, fileURL("content", "asg/task/out/a.txt"), strings.NewReader("x")); code != http.StatusOK {
		t.Fatalf("写入应回 200，得 %d: %s", code, body)
	}
	var entries []workspace.Entry
	h.decode(t, http.MethodGet, "/files/tree", nil, &entries)
	found := false
	for _, e := range entries {
		if e.Path == "asg/task/out/a.txt" {
			found = true
		}
	}
	if !found {
		t.Fatalf("树里应有刚写的文件: %+v", entries)
	}
}

// 打包一个文件（不是目录）：400，不当成空包。
func TestFiles_ZipFileIs400(t *testing.T) {
	h := newHarness(t)
	if code, body := h.status(t, http.MethodPut, fileURL("content", "asg/a.txt"), strings.NewReader("x")); code != http.StatusOK {
		t.Fatalf("写入应回 200，得 %d: %s", code, body)
	}
	if code, _ := h.status(t, http.MethodGet, fileURL("zip", "asg/a.txt"), nil); code != http.StatusBadRequest {
		t.Fatalf("打包文件应回 400，得 %d", code)
	}
}

// 文件接口与命令、释放同一套鉴权。
func TestFiles_RequiresToken(t *testing.T) {
	h := newHarness(t)
	resp, err := http.Get(h.ts.URL + "/files/tree")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("没有令牌应回 401，得 %d", resp.StatusCode)
	}
	var body struct{ Error string }
	_ = json.NewDecoder(resp.Body).Decode(&body)
}

// 服务停止时释放工作区根句柄：开着时 Windows 不允许删除或改名那个目录，而工作区目录正是部署方
// 会挪动、备份、清理的东西。这里不依赖平台差异——两种系统上「关掉之后根目录可删」都该成立，
// 句柄没释放时 Windows 上这一步会失败（Linux / macOS 上删得掉，所以只靠它们跑不出这个 bug）。
func TestClose_ReleasesWorkspaceRoot(t *testing.T) {
	root := t.TempDir()
	srv := New(Config{Token: testToken, WorkspaceDir: root, Shell: testShell})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	h := &harness{srv: srv, ts: ts, root: root}

	// 先经文件接口把工作区用起来（句柄在第一次文件操作时才打开）
	if code, body := h.status(t, http.MethodPut, fileURL("content", "asg/task/a.txt"),
		strings.NewReader("x")); code != http.StatusOK {
		t.Fatalf("写入应回 200，得 %d: %s", code, body)
	}

	if err := srv.Close(); err != nil {
		t.Fatalf("关闭工作区: %v", err)
	}
	// 句柄本身要真的放掉：macOS / Linux 允许删掉正在被打开的文件，所以上一步在它们上面抓不到
	// 「没关」——这一条在两个平台上都能抓（Windows 上不关会被上一步抓住，这里同样成立）。
	if ws := srv.files.ws; ws != nil {
		t.Fatal("关闭之后服务不该再持有工作区句柄")
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatalf("关闭之后根目录应可删（句柄还开着时 Windows 上会失败）: %v", err)
	}
	// 关闭之后仍然来的文件请求：明确回不可用，不拿已关闭的句柄去操作
	if code, _ := h.status(t, http.MethodGet, "/files/tree", nil); code != http.StatusServiceUnavailable {
		t.Fatalf("停止之后应回 503，得 %d", code)
	}
}
