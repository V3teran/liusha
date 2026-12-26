package web

import (
	"io/fs"
	"testing"
)

// 未带 webdist 标签时嵌的是占位页：Embedded=false，Assets 返回可读的占位内容。
func TestPlaceholderAssets(t *testing.T) {
	if Embedded {
		t.Fatal("不带 webdist 构建时 Embedded 应为 false")
	}
	assets := Assets()
	b, err := fs.ReadFile(assets, "index.html")
	if err != nil {
		t.Fatalf("占位页应可读: %v", err)
	}
	if len(b) == 0 {
		t.Fatal("占位页不应为空")
	}
}
