package proxy

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/andybalholm/brotli"
	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/config"
	"github.com/V3teran/liusha/internal/filter"
)

// 共用：构造一台带 fake publisher 的 Server（不监听，只验构造与生命周期）。
func newTestServer(t *testing.T, listenAddr, certDir string, cfg config.ProxyConfig) (*Server, *fakePublisher) {
	t.Helper()
	pub := newFakePublisher()
	srv, err := NewServer(ServerDeps{
		Filter:     filter.NewTrafficFilter(cfg),
		Publisher:  pub,
		Cfg:        cfg,
		ListenAddr: listenAddr,
		CertDir:    certDir,
		Source:     "external",
		Logger:     zerolog.Nop(),
	})
	if err != nil {
		t.Fatalf("NewServer 失败: %v", err)
	}
	return srv, pub
}

func TestNewServer_RequiresListenAddrAndCertDir(t *testing.T) {
	f := filter.NewTrafficFilter(defaultCfg())
	pub := &fakePublisher{}
	for _, deps := range []ServerDeps{
		{Filter: f, Publisher: pub, CertDir: t.TempDir(), Source: "external"},
		{Filter: f, Publisher: pub, ListenAddr: "127.0.0.1:0", Source: "external"},
	} {
		if _, err := NewServer(deps); err == nil {
			t.Fatalf("缺监听地址或证书目录应报错: %+v", deps)
		}
	}
}

func TestNewServer_CertDirCreated(t *testing.T) {
	tmp := filepath.Join(t.TempDir(), "nested-not-exist-yet")
	srv, _ := newTestServer(t, "127.0.0.1:0", tmp, defaultCfg())
	if srv.certDir != tmp {
		t.Fatalf("certDir 期望 %q, 实际 %q", tmp, srv.certDir)
	}
	for _, name := range []string{"cacert.pem", "cakey.pem"} {
		path := filepath.Join(tmp, name)
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("证书文件 %s 应已生成: %v", path, err)
		}
	}
}

func TestNewServer_NilDeps(t *testing.T) {
	tmp := t.TempDir()
	if _, err := NewServer(ServerDeps{Filter: nil, Publisher: nil, CertDir: tmp}); err == nil {
		t.Fatal("Filter / Publisher 必填，应返回错误")
	}
}

func TestDecompressIfEncoded_BoundedOutput(t *testing.T) {
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write(bytes.Repeat([]byte{0}, 8<<20)) // 8 MiB 零字节压缩后仅数 KB
	_ = zw.Close()

	out, _, err := decompressIfEncoded(gz.Bytes(), "gzip", 1024)
	if err != nil {
		t.Fatalf("decompress: %v", err)
	}
	if len(out) != 1024 {
		t.Fatalf("解压输出应被钳到 1024 字节，实际 %d", len(out))
	}
}

func TestDecompressIfEncoded_DecodesSupportedEncodings(t *testing.T) {
	plain := []byte(`<html><body>hello, decoded body</body></html>`)
	encoders := map[string]func(io.Writer) io.WriteCloser{
		"gzip": func(w io.Writer) io.WriteCloser { return gzip.NewWriter(w) },
		"deflate": func(w io.Writer) io.WriteCloser {
			fw, _ := flate.NewWriter(w, flate.DefaultCompression)
			return fw
		},
		"br": func(w io.Writer) io.WriteCloser { return brotli.NewWriter(w) },
	}
	for encoding, newWriter := range encoders {
		t.Run(encoding, func(t *testing.T) {
			var buf bytes.Buffer
			w := newWriter(&buf)
			if _, err := w.Write(plain); err != nil {
				t.Fatalf("压缩: %v", err)
			}
			if err := w.Close(); err != nil {
				t.Fatalf("压缩收尾: %v", err)
			}

			out, ok, err := decompressIfEncoded(buf.Bytes(), encoding, 1<<20)
			if err != nil {
				t.Fatalf("decompress: %v", err)
			}
			if !ok {
				t.Fatalf("%s 正文应被解开（ok=true）", encoding)
			}
			if !bytes.Equal(out, plain) {
				t.Fatalf("解压结果应为原明文，实际 %q", out)
			}
		})
	}
}

func TestDecompressIfEncoded_BrotliBoundedOutput(t *testing.T) {
	var buf bytes.Buffer
	bw := brotli.NewWriter(&buf)
	_, _ = bw.Write(bytes.Repeat([]byte{0}, 8<<20)) // 8 MiB 零字节压缩后仅数十字节
	_ = bw.Close()

	out, ok, err := decompressIfEncoded(buf.Bytes(), "br", 1024)
	if err != nil {
		t.Fatalf("decompress: %v", err)
	}
	if !ok {
		t.Fatal("br 正文应被解开（ok=true）")
	}
	if len(out) != 1024 {
		t.Fatalf("解压输出应被钳到 1024 字节，实际 %d", len(out))
	}
}

func TestDecompressIfEncoded_CorruptBrotli(t *testing.T) {
	corrupt := []byte{0xff, 0xff, 0xff, 0xff}
	out, ok, err := decompressIfEncoded(corrupt, "br", 1024)
	if err == nil || ok {
		t.Fatalf("损坏的 br 正文应报错且 ok=false，得 ok=%v err=%v", ok, err)
	}
	if !bytes.Equal(out, corrupt) {
		t.Fatalf("解不开时应交还原字节，实际 %q", out)
	}
}

func TestServer_RunCancellation(t *testing.T) {
	tmp := t.TempDir()
	srv, _ := newTestServer(t, "127.0.0.1:0", tmp, defaultCfg())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := srv.Run(ctx)
	if err == nil {
		t.Fatal("ctx 已取消, Run 应返回错误")
	}
}

func TestSnapshot_RequestRawKeepsEncoding(t *testing.T) {
	s := &TrafficSnapshot{Method: "POST", URI: "/u", Host: "x", RequestHeaders: map[string]string{"content-encoding": "gzip"}, RequestBody: []byte{0x1f, 0x8b}}
	if !strings.Contains(string(s.RequestRaw()), "Content-Encoding: gzip\r\n") {
		t.Fatalf("请求报文应保留编码头:\n%s", s.RequestRaw())
	}
}

// 停止过的 Server 不再服务：Stop 可重复调用，之后的 Serve 关掉交来的监听器、直接返回。
func TestServer_StoppedServerDoesNotServeAgain(t *testing.T) {
	srv, addr := startProxy(t, defaultCfg(), newFakePublisher())
	resp, err := http.Get("http://" + addr + "/") // 确认已在服务：非代理请求回 400
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	srv.Stop()
	srv.Stop() // 可重复调用
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Serve(context.Background(), ln); err != nil {
		t.Fatalf("已停止的 Server 再 Serve 应直接返回: %v", err)
	}
	if _, err := ln.Accept(); err == nil {
		t.Fatal("不再服务时应关掉交来的监听器")
	}
}

// 没有在服务时 Stop 立即返回。
func TestServer_StopWithoutServe(t *testing.T) {
	srv, _ := newTestServer(t, "127.0.0.1:0", t.TempDir(), defaultCfg())
	srv.Stop()
}
