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

// 沙盒池之前（0.21 及以前）与之后（0.22 起）包里 config.yaml 的写法：差的只是沙盒地址在哪。
const (
	configBeforeSandboxes = "api:\n  listen_addr: 0.0.0.0:8580\nproxy:\n  listen_addr: 0.0.0.0:8588\n" +
		"runner:\n  listen_addr: 0.0.0.0:8590\n  url: http://127.0.0.1:8590\nsandbox:\n  listen_addr: 127.0.0.1:8591\n  url: http://127.0.0.1:8591\n"
	configWithSandboxes = "api:\n  listen_addr: 0.0.0.0:8580\nproxy:\n  listen_addr: 0.0.0.0:8588\n" +
		"runner:\n  listen_addr: 0.0.0.0:8590\n  url: http://127.0.0.1:8590\nsandbox:\n  listen_addr: 127.0.0.1:8591\n" +
		"sandboxes:\n  main: http://127.0.0.1:8591\n"
)

// unpackPackage 按 package.sh 的摆法打一个只有 config.yaml 与 .env.example 的包并解开。
func unpackPackage(t *testing.T, dir, name, config string) *install {
	t.Helper()
	archive := filepath.Join(dir, name+".tar.gz")
	writeTarGz(t, archive, map[string]string{
		name + "/config.yaml":  config,
		name + "/.env.example": "LIUSHA_SANDBOX_TOKEN=\nLIUSHA_ADMIN_INITIAL_PASSWORD=\nLIUSHA_POSTGRES_URL=\nLIUSHA_REDIS_URL=\nLIUSHA_DATA_DIR=\n# 说明\n",
	})
	in, err := unpack(archive, filepath.Join(dir, name+"-out"))
	if err != nil {
		t.Fatal(err)
	}
	return in
}

// 上一版的包是沙盒池之前的写法：地址按池里的 main 读得到，挪端口时写它认得的 LIUSHA_SANDBOX_URL，
// 不写按名字覆盖的那一种。v0.22.0 发版时六个平台的升级冒烟都栽在这里——拿这一版的目光去读上一版
// 的 config.yaml，报「config.yaml 里没有沙盒池」。
func TestPreviousPackageBeforeSandboxes(t *testing.T) {
	in := unpackPackage(t, t.TempDir(), "liusha_0.21.1_linux_amd64", configBeforeSandboxes)
	ep, err := in.endpoints(20000)
	if err != nil {
		t.Fatal(err)
	}
	if ep.sandbox != "http://127.0.0.1:28591" || ep.api != "http://127.0.0.1:28580" {
		t.Errorf("挪过的地址：%+v", ep)
	}
	if _, err := in.writeEnv(envFill{postgres: "postgres://u@h:1/db", redis: "redis://h:2/0", dataDir: "/tmp/d", portOffset: 20000}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(in.envFile())
	if err != nil {
		t.Fatal(err)
	}
	if env := string(b); !strings.Contains(env, "LIUSHA_SANDBOX_URL=http://127.0.0.1:28591\n") || strings.Contains(env, "LIUSHA_SANDBOXES_") {
		t.Errorf(".env 里应只写上一版认得的沙盒地址变量：\n%s", env)
	}
}

// 既没有沙盒池也没有 sandbox.url 的配置读不出沙盒地址：报错里点明两处。
func TestNoSandboxAddress(t *testing.T) {
	in := unpackPackage(t, t.TempDir(), "liusha_9.9.9_linux_amd64",
		"api:\n  listen_addr: 0.0.0.0:8580\nproxy:\n  listen_addr: 0.0.0.0:8588\nrunner:\n  listen_addr: 0.0.0.0:8590\n  url: http://127.0.0.1:8590\nsandbox:\n  listen_addr: 127.0.0.1:8591\n")
	if _, err := in.endpoints(0); err == nil || !strings.Contains(err.Error(), "sandbox.url") {
		t.Errorf("没有沙盒地址应报错并点明 sandbox.url，实际 %v", err)
	}
}

// 沿用上一版的 .env：密钥、连接串、数据目录原样带过来；挪端口写的地址整段换成新包认的变量名
// （LIUSHA_SANDBOX_URL → LIUSHA_SANDBOXES_MAIN），其余地址各留一行；不挪端口就一行地址都不留。
func TestCarryEnvSwapsAddressOverrides(t *testing.T) {
	dir := t.TempDir()
	old := unpackPackage(t, dir, "liusha_0.21.1_linux_amd64", configBeforeSandboxes)
	if _, err := old.writeEnv(envFill{postgres: "postgres://u@h:1/db", redis: "redis://h:2/0", dataDir: "/tmp/d", portOffset: 20000}); err != nil {
		t.Fatal(err)
	}
	oldEnv, err := os.ReadFile(old.envFile())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(oldEnv), "LIUSHA_SANDBOX_URL=") {
		t.Fatalf("上一版的 .env 里应有 LIUSHA_SANDBOX_URL：\n%s", oldEnv)
	}

	next := unpackPackage(t, dir, "liusha_0.22.0_linux_amd64", configWithSandboxes)
	if err := next.carryEnv(old, 20000); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(next.envFile())
	if err != nil {
		t.Fatal(err)
	}
	env := string(b)
	for _, want := range []string{
		"LIUSHA_SANDBOXES_MAIN=http://127.0.0.1:28591\n",
		"LIUSHA_API_LISTEN_ADDR=0.0.0.0:28580\n", "LIUSHA_PROXY_LISTEN_ADDR=0.0.0.0:28588\n",
		"LIUSHA_RUNNER_LISTEN_ADDR=0.0.0.0:28590\n", "LIUSHA_RUNNER_URL=http://127.0.0.1:28590\n",
		"LIUSHA_SANDBOX_LISTEN_ADDR=127.0.0.1:28591\n",
	} {
		if !strings.Contains(env, want) {
			t.Errorf("新 .env 里应有 %q：\n%s", want, env)
		}
	}
	if strings.Contains(env, "LIUSHA_SANDBOX_URL=") {
		t.Errorf("旧名的沙盒地址不应带进新版（新版不认，也不报错）：\n%s", env)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(oldEnv)), "\n") {
		if addressLine.MatchString(line) {
			continue
		}
		if !strings.Contains(env, line+"\n") {
			t.Errorf("上一版 .env 里的 %q 没有原样带过来", line)
		}
	}
	for _, key := range []string{"LIUSHA_SANDBOX_TOKEN=", "LIUSHA_API_LISTEN_ADDR=", "LIUSHA_RUNNER_URL="} {
		if n := strings.Count(env, key); n != 1 {
			t.Errorf("%s 出现了 %d 次", key, n)
		}
	}

	third := unpackPackage(t, dir, "liusha_9.9.9_linux_amd64", configWithSandboxes)
	if err := third.carryEnv(old, 0); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(third.envFile()); err != nil {
		t.Fatal(err)
	} else {
		for _, line := range strings.Split(string(b), "\n") {
			if addressLine.MatchString(line) {
				t.Errorf("不挪端口时不应留地址行：%q", line)
			}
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
