package web

import (
	"bytes"
	"io/fs"
	"testing"
)

func TestAssetsMatchBuild(t *testing.T) {
	b, err := fs.ReadFile(Assets(), "index.html")
	if err != nil {
		t.Fatal(err)
	}
	if len(b) == 0 {
		t.Fatal("首页不应为空")
	}
	if hasApp := bytes.Contains(b, []byte(`id="root"`)); hasApp != Embedded {
		t.Fatalf("首页包含控制台根节点：%t，Embedded：%t", hasApp, Embedded)
	}
}
