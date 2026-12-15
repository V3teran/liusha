package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/workspace"
)

// localFiles 把本机 workspace.Store 适配成 WorkspaceFileAPI：这组用例只考 HTTP 层的形状
// （状态码、下载头、显示名、点前缀目录只读），路径归哪台沙盒由 taskfiles 自己的测试守。
type localFiles struct{ store *workspace.Store }

func (f localFiles) Tree(context.Context) ([]workspace.Entry, []string, error) {
	entries, err := f.store.Tree()
	return entries, nil, err
}

func (f localFiles) Read(_ context.Context, rel string) (workspace.FileContent, error) {
	return f.store.Read(rel)
}

func (f localFiles) Write(_ context.Context, rel string, data []byte) error {
	return f.store.Write(rel, data)
}

func (f localFiles) Create(_ context.Context, rel string, data []byte) error {
	return f.store.Create(rel, data)
}

func (f localFiles) Mkdir(_ context.Context, rel string) error { return f.store.Mkdir(rel) }

func (f localFiles) Delete(_ context.Context, rel string) error { return f.store.Delete(rel) }

func (f localFiles) Open(_ context.Context, rel string) (io.ReadCloser, int64, error) {
	file, info, err := f.store.OpenFile(rel)
	if err != nil {
		return nil, 0, err
	}
	return file, info.Size(), nil
}

func (f localFiles) Zip(_ context.Context, rel string, w io.Writer) error {
	return f.store.ZipTo(rel, w)
}

func newWorkspaceRawServer(t *testing.T) (*gin.Engine, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	ws, err := workspace.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Close() }) // Windows 上打开着的目录句柄会让临时目录删不掉
	r := gin.New()
	r.GET("/workspaces/raw", getWorkspaceRawHandler(localFiles{store: ws}))
	return r, ws.Root()
}

func getRaw(r *gin.Engine, rel string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/workspaces/raw?path="+url.QueryEscape(rel), nil))
	return w
}

// 下载不存在的目录：回 404，而不是空的 200 ZIP。
func TestWorkspaceRaw_MissingDirIs404(t *testing.T) {
	r, _ := newWorkspaceRawServer(t)
	w := getRaw(r, "nope/")
	if w.Code != http.StatusNotFound {
		t.Fatalf("不存在的目录应回 404，得 %d", w.Code)
	}
	if w.Header().Get("Content-Disposition") != "" {
		t.Fatal("错误响应不应带附件下载头")
	}
}

// 正常目录：200 + 合法 zip；中文目录名的下载头经 RFC 2231 编码。
func TestWorkspaceRaw_DirZipAndEncodedFilename(t *testing.T) {
	r, root := newWorkspaceRawServer(t)
	dir := filepath.Join(root, "任务一")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := getRaw(r, "任务一/")
	if w.Code != http.StatusOK {
		t.Fatalf("应回 200，得 %d", w.Code)
	}
	if _, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len())); err != nil {
		t.Fatalf("应为合法 zip: %v", err)
	}
	if cd := w.Header().Get("Content-Disposition"); cd != `attachment; filename*=utf-8''%E4%BB%BB%E5%8A%A1%E4%B8%80.zip` {
		t.Fatalf("下载头编码不符: %s", cd)
	}
}

// fakeDirLabels 是 WorkspaceLabelsAPI 的替身：记录收到的 ID，按表返回显示名。
type fakeDirLabels struct {
	gotAssignments, gotTasks []string
}

func (f *fakeDirLabels) DirectoryLabels(_ context.Context, assignmentIDs, taskIDs []string) (map[string]string, map[string]string, error) {
	f.gotAssignments, f.gotTasks = assignmentIDs, taskIDs
	return map[string]string{"11111111-1111-4111-8111-111111111111": "夜间复扫"},
		map[string]string{"22222222-2222-4222-8222-222222222222": "测试商城 shop.local"}, nil
}

// 目录树给批次 / 任务目录带上显示名（前端据此显示与搜索，不再拉全量任务）；非 UUID 的目录不查询。
func TestWorkspaceTree_LabelsBatchAndTaskDirs(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ws, err := workspace.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Close() })
	const asg, tk = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	for _, dir := range []string{asg + "/" + tk + "/inbox", "scratch"} {
		if err := os.MkdirAll(filepath.Join(ws.Root(), filepath.FromSlash(dir)), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	labels := &fakeDirLabels{}
	r := gin.New()
	r.GET("/workspaces/tree", getWorkspaceTreeHandler(localFiles{store: ws}, labels))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/workspaces/tree", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d", w.Code)
	}
	var body struct {
		Entries []struct {
			Path  string `json:"path"`
			Label string `json:"label"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range body.Entries {
		got[e.Path] = e.Label
	}
	if got[asg+"/"] != "夜间复扫" || got[asg+"/"+tk+"/"] != "测试商城 shop.local" {
		t.Fatalf("批次 / 任务目录应带显示名: %v", got)
	}
	if got["scratch/"] != "" || got[asg+"/"+tk+"/inbox/"] != "" {
		t.Fatalf("其它目录不带显示名: %v", got)
	}
	if len(labels.gotAssignments) != 1 || len(labels.gotTasks) != 1 {
		t.Fatalf("只查询 UUID 形态的批次 / 任务目录: %v %v", labels.gotAssignments, labels.gotTasks)
	}
}

// memWorkspace 是 WorkspaceFileAPI 的内存替身：只实现新建 / 写 / 读，其余不在这些用例的路径上。
type memWorkspace struct {
	files  map[string][]byte
	writes int // 覆盖写（Write）的调用次数
}

func (m *memWorkspace) Tree(context.Context) ([]workspace.Entry, []string, error) {
	return nil, nil, nil
}
func (m *memWorkspace) Read(_ context.Context, rel string) (workspace.FileContent, error) {
	data, ok := m.files[rel]
	if !ok {
		return workspace.FileContent{}, os.ErrNotExist
	}
	return workspace.FileContent{Path: rel, Content: string(data), Size: int64(len(data))}, nil
}
func (m *memWorkspace) Write(_ context.Context, rel string, data []byte) error {
	m.writes++
	m.files[rel] = append([]byte(nil), data...)
	return nil
}
func (m *memWorkspace) Create(_ context.Context, rel string, data []byte) error {
	if _, ok := m.files[rel]; ok {
		return workspace.ErrExists
	}
	m.files[rel] = append([]byte(nil), data...)
	return nil
}
func (m *memWorkspace) Mkdir(context.Context, string) error  { return nil }
func (m *memWorkspace) Delete(context.Context, string) error { return nil }
func (m *memWorkspace) Open(context.Context, string) (io.ReadCloser, int64, error) {
	return nil, 0, os.ErrNotExist
}
func (m *memWorkspace) Zip(context.Context, string, io.Writer) error { return nil }

func newWorkspaceCreateServer(m *memWorkspace) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/workspaces/content", postWorkspaceFileHandler(m, nil, nil))
	return r
}

func postContent(r *gin.Engine, rel, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/workspaces/content?path="+url.QueryEscape(rel), strings.NewReader(body)))
	return w
}

// 新建文件：不存在时 201 落盘。
func TestWorkspaceCreate_NewFileIs201(t *testing.T) {
	m := &memWorkspace{files: map[string][]byte{}}
	w := postContent(newWorkspaceCreateServer(m), "t/out/poc.py", "x")
	if w.Code != http.StatusCreated {
		t.Fatalf("新建应回 201，得 %d: %s", w.Code, w.Body.String())
	}
	if string(m.files["t/out/poc.py"]) != "x" {
		t.Fatalf("内容未落盘: %v", m.files)
	}
}

// 重名新建：409 带中文原因，原文件内容不变、不走覆盖写。
func TestWorkspaceCreate_ExistingIs409AndUntouched(t *testing.T) {
	m := &memWorkspace{files: map[string][]byte{"t/out/poc.py": []byte("keep")}}
	w := postContent(newWorkspaceCreateServer(m), "t/out/poc.py", "")
	if w.Code != http.StatusConflict {
		t.Fatalf("重名新建应回 409，得 %d", w.Code)
	}
	var body struct{ Error string }
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || !strings.Contains(body.Error, "已存在") {
		t.Fatalf("错误体应带中文原因: %s", w.Body.String())
	}
	if string(m.files["t/out/poc.py"]) != "keep" || m.writes != 0 {
		t.Fatalf("重名新建不得改动原文件: %q writes=%d", m.files["t/out/poc.py"], m.writes)
	}
}

// 非法路径：400。
func TestWorkspaceCreate_InvalidPathIs400(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ws, err := workspace.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Close() })
	r := gin.New()
	r.POST("/workspaces/content", postWorkspaceFileHandler(localFiles{store: ws}, nil, nil))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/workspaces/content?path="+url.QueryEscape("../x"), nil))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("穿越路径应回 400，得 %d", w.Code)
	}
}

// 顶层的点前缀目录是系统自己的中转层（命令执行的暂存根、附件暂存区），文件接口对它们只读：
// 新建、改写、建目录、删除一律 400、盘上原样；读与下载不拦（附件经下载通道取回）。此前经接口
// 一次调用就能删掉 .exec——所有在途命令的暂存目录随之消失。
func TestWorkspaceWrites_RefuseStagingDirs(t *testing.T) {
	gin.SetMode(gin.TestMode)
	root := t.TempDir()
	ws, err := workspace.NewStore(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Close() })
	staged := filepath.Join(root, ".staging", "pending", "abc", "note.txt")
	execFile := filepath.Join(root, ".exec", "out-1", "x.txt")
	for _, f := range []string{staged, execFile} {
		if err := os.MkdirAll(filepath.Dir(f), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("系统自己的文件"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := gin.New()
	r.PUT("/workspaces/content", putWorkspaceFileHandler(localFiles{store: ws}, nil, nil))
	r.POST("/workspaces/content", postWorkspaceFileHandler(localFiles{store: ws}, nil, nil))
	r.DELETE("/workspaces", deleteWorkspacePathHandler(localFiles{store: ws}, nil, nil))
	r.GET("/workspaces/content", getWorkspaceFileHandler(localFiles{store: ws}))
	r.GET("/workspaces/raw", getWorkspaceRawHandler(localFiles{store: ws}))

	for _, tc := range []struct{ method, target string }{
		{http.MethodPut, "/workspaces/content?path=" + url.QueryEscape(".exec/x")},
		{http.MethodPut, "/workspaces/content?path=" + url.QueryEscape(".exec/sub") + "&dir=1"},
		{http.MethodPut, "/workspaces/content?path=" + url.QueryEscape(".staging/pending/abc/hijack.txt")},
		{http.MethodPost, "/workspaces/content?path=" + url.QueryEscape(".staging/evil")},
		{http.MethodDelete, "/workspaces?path=" + url.QueryEscape(".exec")},
		{http.MethodDelete, "/workspaces?path=" + url.QueryEscape(".staging")},
		{http.MethodDelete, "/workspaces?path=" + url.QueryEscape(".staging/pending/abc/note.txt")},
		{http.MethodDelete, "/workspaces?path=" + url.QueryEscape(".EXEC/")},
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(tc.method, tc.target, strings.NewReader("x")))
		var body struct{ Error string }
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		if w.Code != http.StatusBadRequest || !strings.Contains(body.Error, "不能新建、改写或删除") {
			t.Errorf("%s %s 应回 400 并说明原因，得 %d: %s", tc.method, tc.target, w.Code, w.Body.String())
		}
	}
	for _, f := range []string{staged, execFile} {
		if b, err := os.ReadFile(f); err != nil || string(b) != "系统自己的文件" {
			t.Errorf("被拒的操作不得改动 %s: %q %v", f, b, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, ".exec", "x")); !os.IsNotExist(err) {
		t.Errorf("被拒的写入不得落文件: %v", err)
	}

	// 读与下载不拦：附件在暂存区，要经这两条通道取回
	const rel = ".staging/pending/abc/note.txt"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/workspaces/content?path="+url.QueryEscape(rel), nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "系统自己的文件") {
		t.Fatalf("暂存区的文件应读得到，得 %d: %s", w.Code, w.Body.String())
	}
	if got := getRaw(r, rel); got.Code != http.StatusOK || got.Body.String() != "系统自己的文件" {
		t.Fatalf("暂存区的文件应下载得到，得 %d: %q", got.Code, got.Body.String())
	}

	// 不以点开头的路径照常可写可删
	if w := putContent(r, "批次/out/a.txt"); w.Code != http.StatusOK {
		t.Fatalf("普通路径的写入应回 200，得 %d: %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/workspaces?path="+url.QueryEscape("批次"), nil))
	if w.Code != http.StatusOK {
		t.Fatalf("普通路径的删除应回 200，得 %d: %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(root, "批次")); !os.IsNotExist(err) {
		t.Errorf("普通路径应已被删除: %v", err)
	}
}

func putContent(r *gin.Engine, rel string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/workspaces/content?path="+url.QueryEscape(rel), strings.NewReader("x")))
	return w
}

// newWorkspaceAuditServer 起一个带操作审计与目录显示名的完整服务，工作区在本机临时目录。
func newWorkspaceAuditServer(t *testing.T, aud *fakeOpAudit, labels WorkspaceLabelsAPI) *httptest.Server {
	t.Helper()
	ws, err := workspace.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Close() })
	srv := newTestServer(t, Deps{Workspaces: localFiles{store: ws}, OpAudit: aud, WorkspaceLabels: labels})
	t.Cleanup(srv.Close)
	return srv
}

// 删除工作空间里的文件或目录落 workspace_file.delete：目标是路径本身（目录带尾斜杠，原样记）；
// 路径在批次、任务目录下的，详情带上它们的显示名——路径里只有编号，认不出删的是哪个任务的产物。
func TestWorkspaceDelete_Audited(t *testing.T) {
	const asg, tk = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	labels := &fakeDirLabels{}
	aud := &fakeOpAudit{}
	srv := newWorkspaceAuditServer(t, aud, labels)
	del := func(path string, wantMeta map[string]any, wantAssignments, wantTasks []string) {
		t.Helper()
		aud.events, labels.gotAssignments, labels.gotTasks = nil, nil, nil
		code, resp := doJSON(t, "DELETE", srv.URL+"/api/workspaces?path="+url.QueryEscape(path), nil)
		if code != http.StatusOK {
			t.Fatalf("删除 %s 应 200，得 %d (%v)", path, code, resp)
		}
		if len(aud.events) != 1 {
			t.Fatalf("删除 %s 应落一条审计，得 %d 条", path, len(aud.events))
		}
		assertAuditEvent(t, aud.events[0], audit.ActionWorkspaceFileDelete, "workspace_file", path, wantMeta)
		if !reflect.DeepEqual(labels.gotAssignments, wantAssignments) || !reflect.DeepEqual(labels.gotTasks, wantTasks) {
			t.Fatalf("删除 %s 取显示名的编号不符: 批次 %v、任务 %v，要 %v、%v", path, labels.gotAssignments, labels.gotTasks, wantAssignments, wantTasks)
		}
	}

	// 任务目录下的目录：批次名与任务目标都带上
	del(asg+"/"+tk+"/out/evidence/", map[string]any{"batch": "夜间复扫", "task": "测试商城 shop.local"}, []string{asg}, []string{tk})
	// 批次目录本身：只有批次名，不查任务
	del(asg+"/", map[string]any{"batch": "夜间复扫"}, []string{asg}, nil)
	// 工作区根下的散文件、不是编号的目录：不查显示名，没有附注
	del("scratch/notes.txt", map[string]any{}, nil, nil)
	del("手工目录/", map[string]any{}, nil, nil)
	// 路径本就不在盘上：删除是幂等的（照样回成功），审计照记
	del(asg+"/"+tk+"/out/gone.txt", map[string]any{"batch": "夜间复扫", "task": "测试商城 shop.local"}, []string{asg}, []string{tk})
}

// 没删成的删除不落审计：系统的中转层、工作区根目录、路径穿越，一律 400。
func TestWorkspaceDelete_NotAudited(t *testing.T) {
	aud := &fakeOpAudit{}
	srv := newWorkspaceAuditServer(t, aud, &fakeDirLabels{})
	for _, path := range []string{".exec", ".staging/x", "", "../x", "/etc/passwd"} {
		if code, _ := doJSON(t, "DELETE", srv.URL+"/api/workspaces?path="+url.QueryEscape(path), nil); code != http.StatusBadRequest {
			t.Fatalf("删除 %q 应 400，得 %d", path, code)
		}
	}
	if len(aud.events) != 0 {
		t.Fatalf("没删成不该落审计，得 %+v", aud.events)
	}
}

// 取不到显示名不影响落审计：详情没有附注，路径本身说清删的是哪一个。
func TestWorkspaceDelete_AuditedWithoutLabels(t *testing.T) {
	aud := &fakeOpAudit{}
	srv := newWorkspaceAuditServer(t, aud, nil)
	const path = "11111111-1111-4111-8111-111111111111/22222222-2222-4222-8222-222222222222/out/a.txt"
	if code, _ := doJSON(t, "DELETE", srv.URL+"/api/workspaces?path="+url.QueryEscape(path), nil); code != http.StatusOK {
		t.Fatalf("删除应 200，得 %d", code)
	}
	assertAuditEvent(t, aud.events[0], audit.ActionWorkspaceFileDelete, "workspace_file", path, map[string]any{})
}

// 保存文件、新建文件、新建目录都落审计：目标是路径本身，详情是写入的字节数，路径在批次、任务目录下
// 的带上它们的显示名。没写成的（系统的中转层、路径穿越、重名新建）不落。
func TestWorkspaceWrites_Audited(t *testing.T) {
	const asg, tk = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	aud := &fakeOpAudit{}
	srv := newWorkspaceAuditServer(t, aud, &fakeDirLabels{})
	content := srv.URL + "/api/workspaces/content?path="
	write := func(method, path, body string, want int) {
		t.Helper()
		aud.events = nil
		resp := doReq(t, method, content+url.QueryEscape(path), body)
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("%s %s 应 %d，得 %d", method, path, want, resp.StatusCode)
		}
	}

	// 保存（新建或覆盖）：任务目录下的文件，每次保存都记
	write(http.MethodPut, asg+"/"+tk+"/out/notes.md", "内容", http.StatusOK)
	assertOneAudit(t, aud, audit.ActionWorkspaceFileSet, "workspace_file", asg+"/"+tk+"/out/notes.md", map[string]any{
		"size": float64(len("内容")), "batch": "夜间复扫", "task": "测试商城 shop.local",
	})
	write(http.MethodPut, asg+"/"+tk+"/out/notes.md", "改过的内容", http.StatusOK)
	assertOneAudit(t, aud, audit.ActionWorkspaceFileSet, "workspace_file", asg+"/"+tk+"/out/notes.md", map[string]any{
		"size": float64(len("改过的内容")), "batch": "夜间复扫", "task": "测试商城 shop.local",
	})

	// 新建文件：工作区根下的散文件没有附注；空文件的字节数是 0
	write(http.MethodPost, "scratch/new.txt", "x", http.StatusCreated)
	assertOneAudit(t, aud, audit.ActionWorkspaceFileCreate, "workspace_file", "scratch/new.txt", map[string]any{"size": float64(1)})
	write(http.MethodPost, "scratch/empty.txt", "", http.StatusCreated)
	assertOneAudit(t, aud, audit.ActionWorkspaceFileCreate, "workspace_file", "scratch/empty.txt", map[string]any{"size": float64(0)})

	// 新建目录
	aud.events = nil
	if code, _ := doJSON(t, http.MethodPut, content+url.QueryEscape(asg+"/")+"&dir=1", nil); code != http.StatusOK {
		t.Fatalf("新建目录应 200，得 %d", code)
	}
	assertOneAudit(t, aud, audit.ActionWorkspaceDirCreate, "workspace_dir", asg+"/", map[string]any{"batch": "夜间复扫"})

	// 没写成的
	write(http.MethodPut, ".exec/x", "x", http.StatusBadRequest)
	write(http.MethodPost, "../x", "x", http.StatusBadRequest)
	write(http.MethodPost, "scratch/new.txt", "again", http.StatusConflict)
	assertNoAudit(t, aud, "没写成的")
}

// dirIDs：第一段是批次编号、第二段是任务编号；第一段不是编号就都不算（任务目录只在批次目录之下）。
func TestDirIDs(t *testing.T) {
	const asg, tk = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	for _, tc := range []struct {
		rel, wantAsg, wantTask string
	}{
		{asg + "/" + tk + "/out/a.txt", asg, tk},
		{asg + "/" + tk + "/", asg, tk},
		{asg, asg, ""},
		{asg + "/notes", asg, ""},
		{"notes/" + tk, "", ""},
		{"", "", ""},
		{"/" + asg + "/" + tk, asg, tk},
	} {
		if gotAsg, gotTask := dirIDs(tc.rel); gotAsg != tc.wantAsg || gotTask != tc.wantTask {
			t.Errorf("dirIDs(%q) = %q, %q，要 %q, %q", tc.rel, gotAsg, gotTask, tc.wantAsg, tc.wantTask)
		}
	}
}
