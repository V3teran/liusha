//go:build !windows

package server

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/V3teran/liusha/internal/sandbox"
)

// 命令在 $OUTPUT_DIR 里留下的非普通文件（命名管道、符号链接）不是产物：收编时打开命名管道
// 会阻塞在没有写方的读上，命令收尾永远等不到（命令超时管不到这一段）；符号链接会被跟随，
// 把产物目录之外的文件当附件交出去。两者都不进 out/——工作区读取时同样会被它们卡住或带偏。
func TestHandleExec_SpecialFilesAreNotProducts(t *testing.T) {
	h := newHarness(t)

	done := make(chan sandbox.ExecResult, 1)
	go func() {
		done <- h.exec(t, `mkfifo "$OUTPUT_DIR/pipe" && ln -s /etc/hosts "$OUTPUT_DIR/link" && echo ok > "$OUTPUT_DIR/real.txt"`)
	}()
	var res sandbox.ExecResult
	select {
	case res = <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("命令收尾被产物目录里的命名管道卡住")
	}

	if got := fileNames(res); !slices.Equal(got, []string{"real.txt"}) {
		t.Fatalf("只有普通文件是产物，得 %v", got)
	}
	out := filepath.Join(h.root, "asg", "task", "out")
	for _, name := range []string{"pipe", "link"} {
		if _, err := os.Lstat(filepath.Join(out, name)); err == nil {
			t.Errorf("%s 不应移入 out/", name)
		}
	}
	if !slices.ContainsFunc(res.Warnings, func(w string) bool { return strings.Contains(w, "pipe") }) {
		t.Errorf("跳过的非普通文件应在 warning 里说明，得 %v", res.Warnings)
	}
}
