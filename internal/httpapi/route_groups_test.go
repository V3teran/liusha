package httpapi

import (
	"io"
	"os"
	"testing"

	"github.com/V3teran/liusha/internal/workspace"
)

// emptyWorkspace 是空工作区。
type emptyWorkspace struct{}

func (emptyWorkspace) Tree() ([]workspace.Entry, error) { return nil, nil }
func (emptyWorkspace) Read(string) (workspace.FileContent, error) {
	return workspace.FileContent{}, os.ErrNotExist
}
func (emptyWorkspace) Write(string, []byte) error  { return nil }
func (emptyWorkspace) Create(string, []byte) error { return nil }
func (emptyWorkspace) Mkdir(string) error          { return nil }
func (emptyWorkspace) Delete(string) error         { return nil }
func (emptyWorkspace) OpenFile(string) (*os.File, os.FileInfo, error) {
	return nil, nil, os.ErrNotExist
}
func (emptyWorkspace) ZipTo(string, io.Writer) error { return nil }

// 工作区路由由工作区依赖自己守卫：注入了工作区就有路由（与是否装配漏洞台账无关），
// 没注入就没有路由——不注册一组调用即 500 的路由。
func TestWorkspaceRoutes_GuardedByWorkspaces(t *testing.T) {
	srv := newTestServer(t, Deps{Workspaces: emptyWorkspace{}})
	defer srv.Close()
	resp := doReq(t, "GET", srv.URL+"/api/workspaces/tree", "")
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("注入工作区后应有路由，得 %d", resp.StatusCode)
	}

	srv2 := newTestServer(t, Deps{Findings: &fakeFindings{}})
	defer srv2.Close()
	resp = doReq(t, "GET", srv2.URL+"/api/workspaces/tree", "")
	_ = resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("没注入工作区不应注册路由，得 %d", resp.StatusCode)
	}
}
