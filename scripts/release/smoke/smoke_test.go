package main

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTargetRejectsEntriesOutsideDest(t *testing.T) {
	dest := t.TempDir()
	for _, name := range []string{"../evil", "/etc/passwd", `..\evil`, "a/../../evil"} {
		if _, err := target(dest, name); err == nil {
			t.Errorf("%q 应当被拒绝", name)
		}
	}
	got, err := target(dest, "liusha_1.0.0_linux_amd64/config.yaml")
	if err != nil || got != filepath.Join(dest, "liusha_1.0.0_linux_amd64", "config.yaml") {
		t.Errorf("正常条目：%q %v", got, err)
	}
}

func TestLocalAddr(t *testing.T) {
	for in, want := range map[string]string{
		"0.0.0.0:8580":   "127.0.0.1:8580",
		"[::]:8588":      "127.0.0.1:8588",
		":8590":          "127.0.0.1:8590",
		"127.0.0.1:8591": "127.0.0.1:8591",
	} {
		if got := localAddr(in); got != want {
			t.Errorf("localAddr(%q) = %q，应为 %q", in, got, want)
		}
	}
}

// 解开一个按 package.sh 摆放的包，按包里的 config.yaml 挪端口，.env 照模板填：要填的几项不重复、其余原样保留。
func TestUnpackAndWriteEnv(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "liusha_9.9.9_linux_amd64.tar.gz")
	writeTarGz(t, archive, map[string]string{
		"liusha_9.9.9_linux_amd64/config.yaml": "api:\n  listen_addr: 0.0.0.0:8580\nproxy:\n  listen_addr: 0.0.0.0:8588\n" +
			"runner:\n  listen_addr: 0.0.0.0:8590\n  url: http://127.0.0.1:8590\nsandbox:\n  listen_addr: 127.0.0.1:8591\n" +
			"sandboxes:\n  main: http://127.0.0.1:8591\n  edge-2: http://127.0.0.1:9591\n",
		"liusha_9.9.9_linux_amd64/.env.example": "# 说明\nLIUSHA_SANDBOX_TOKEN=\nLIUSHA_ADMIN_INITIAL_PASSWORD=\n#LIUSHA_POSTGRES_URL=postgres://例子\n#LIUSHA_PROXY_PUBLIC_ADDR=x:1\n",
	})
	in, err := unpack(archive, filepath.Join(dir, "out"))
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(in.dir) != "liusha_9.9.9_linux_amd64" {
		t.Fatalf("顶层目录：%s", in.dir)
	}
	ep, err := in.endpoints(20000)
	if err != nil {
		t.Fatal(err)
	}
	if ep.api != "http://127.0.0.1:28580" || ep.proxy != "http://127.0.0.1:28588" || ep.runner != "http://127.0.0.1:28590" || ep.sandbox != "http://127.0.0.1:28591" {
		t.Errorf("挪过的地址：%+v", ep)
	}
	password, err := in.writeEnv(envFill{postgres: "postgres://u@h:1/db?sslmode=disable", redis: "redis://h:2/0", dataDir: "/tmp/d", portOffset: 20000})
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(in.envFile())
	if err != nil {
		t.Fatal(err)
	}
	env := string(b)
	for _, want := range []string{
		"# 说明\n", "#LIUSHA_PROXY_PUBLIC_ADDR=x:1\n",
		"LIUSHA_ADMIN_INITIAL_PASSWORD=" + password + "\n",
		"LIUSHA_POSTGRES_URL='postgres://u@h:1/db?sslmode=disable'\n",
		"LIUSHA_API_LISTEN_ADDR=0.0.0.0:28580\n", "LIUSHA_SANDBOXES_MAIN=http://127.0.0.1:28591\n",
		"LIUSHA_SANDBOXES_EDGE_2=http://127.0.0.1:29591\n",
	} {
		if !strings.Contains(env, want) {
			t.Errorf(".env 里应有 %q：\n%s", want, env)
		}
	}
	for _, key := range []string{"LIUSHA_SANDBOX_TOKEN=", "LIUSHA_ADMIN_INITIAL_PASSWORD=", "LIUSHA_POSTGRES_URL="} {
		if n := strings.Count(env, key); n != 1 {
			t.Errorf("%s 出现了 %d 次", key, n)
		}
	}
}

func writeTarGz(t *testing.T, path string, files map[string]string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []interface{ Close() error }{tw, gz, f} {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
