//go:build !windows

package workspace

import (
	"archive/zip"
	"bytes"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// 工作区内容来自沙盒，命令能在里面建命名管道：打开它的读会一直等写方，读、下载、归档的请求
// 就此挂住。文件面只认普通文件与目录。
func TestFifoDoesNotHangFileSurface(t *testing.T) {
	s := newTestStore(t)
	if err := s.Write("asg/t/out/ok.txt", []byte("ok")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(s.Root(), "asg", "t", "out", "pipe"), 0o640); err != nil {
		t.Fatal(err)
	}

	within := func(name string, fn func()) {
		t.Helper()
		done := make(chan struct{})
		go func() { fn(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s 被命名管道卡住", name)
		}
	}
	within("Read", func() {
		if _, err := s.Read("asg/t/out/pipe"); err == nil {
			t.Error("Read 应拒绝命名管道")
		}
	})
	within("OpenFile", func() {
		if f, _, err := s.OpenFile("asg/t/out/pipe"); err == nil {
			_ = f.Close()
			t.Error("OpenFile 应拒绝命名管道")
		}
	})
	within("ZipTo", func() {
		var buf bytes.Buffer
		if err := s.ZipTo("asg/t", &buf); err != nil {
			t.Errorf("ZipTo: %v", err)
			return
		}
		zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
		if err != nil {
			t.Error(err)
			return
		}
		for _, f := range zr.File {
			if strings.HasSuffix(f.Name, "pipe") {
				t.Errorf("归档不应包含命名管道: %s", f.Name)
			}
		}
	})
}
