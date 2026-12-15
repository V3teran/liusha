package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// install 是解开的一个发布包（压缩包里唯一的顶层目录）。
type install struct {
	dir string
}

// packageFiles 是发布包里应当有的文件（package.sh 打进去的）。
func packageFiles() []string {
	return []string{exeName(), "config.yaml", ".env.example", "LICENSE", "THIRD_PARTY_NOTICES"}
}

func exeName() string {
	if runtime.GOOS == "windows" {
		return "liusha.exe"
	}
	return "liusha"
}

func (in *install) exe() string     { return filepath.Join(in.dir, exeName()) }
func (in *install) envFile() string { return filepath.Join(in.dir, ".env") }

// unpack 把 .tar.gz / .zip 解到 dest，要求里面只有一个顶层目录。条目路径越出 dest 的拒绝。
func unpack(archive, dest string) (*install, error) {
	if err := os.MkdirAll(dest, 0o750); err != nil {
		return nil, err
	}
	var err error
	switch {
	case strings.HasSuffix(archive, ".tar.gz"):
		err = untar(archive, dest)
	case strings.HasSuffix(archive, ".zip"):
		err = unzip(archive, dest)
	default:
		return nil, fmt.Errorf("不认识的压缩包：%s（只认 .tar.gz 与 .zip）", archive)
	}
	if err != nil {
		return nil, fmt.Errorf("解压 %s：%w", filepath.Base(archive), err)
	}
	entries, err := os.ReadDir(dest)
	if err != nil {
		return nil, err
	}
	if len(entries) != 1 || !entries[0].IsDir() {
		return nil, fmt.Errorf("压缩包里应当只有一个顶层目录：%s", filepath.Base(archive))
	}
	return &install{dir: filepath.Join(dest, entries[0].Name())}, nil
}

// target 把条目名换成 dest 下的路径；绝对路径、带 .. 的拒绝。
func target(dest, name string) (string, error) {
	clean := path.Clean(strings.ReplaceAll(name, `\`, "/"))
	if path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("条目路径越界：%s", name)
	}
	return filepath.Join(dest, filepath.FromSlash(clean)), nil
}

func untar(archive, dest string) error {
	f, err := os.Open(archive) // #nosec G304 // 命令行给的发布包
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		to, err := target(dest, h.Name)
		if err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(to, 0o750)
		case tar.TypeReg:
			err = writeEntry(to, tr, os.FileMode(h.Mode).Perm()) // #nosec G115 // tar 头里的权限位
		default:
			err = fmt.Errorf("发布包里不该有这种条目：%s", h.Name)
		}
		if err != nil {
			return err
		}
	}
}

func unzip(archive, dest string) error {
	zr, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer func() { _ = zr.Close() }()
	for _, f := range zr.File {
		to, err := target(dest, f.Name)
		if err != nil {
			return err
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(to, 0o750); err != nil {
				return err
			}
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		err = writeEntry(to, rc, f.Mode().Perm())
		_ = rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// writeEntry 写出一个文件；发布包是自己打的、大小有数，不设上限。
func writeEntry(to string, r io.Reader, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(to), 0o750); err != nil {
		return err
	}
	w, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm) // #nosec G304 // 解压目标已校验不越界
	if err != nil {
		return err
	}
	if _, err := io.Copy(w, r); err != nil { // #nosec G110 // 自己打的发布包
		_ = w.Close()
		return err
	}
	return w.Close()
}

// addressLine 认 .env 里挪端口写进去的地址行：哪一版的包都从这几类变量里出（沙盒地址 0.21 及以前是
// LIUSHA_SANDBOX_URL，0.22 起按沙盒名 LIUSHA_SANDBOXES_<名字>）。
var addressLine = regexp.MustCompile(`^(LIUSHA_(API|PROXY|RUNNER|SANDBOX)_LISTEN_ADDR|LIUSHA_RUNNER_URL|LIUSHA_SANDBOX_URL|LIUSHA_SANDBOXES_[A-Z0-9_]+)=`)

// carryEnv 沿用上一版的 .env：密钥、连接串、数据目录原样带过来；挪端口写的地址整段换成新包自己的。
// 不换的话新版不认旧名（LIUSHA_SANDBOX_URL 对 0.22 不是配置键：不报错，也不生效），沙盒地址悄悄退回
// config.yaml 里的值，挪过端口的冒烟就打不到沙盒。部署方升级时同理，见部署说明「从 0.21 升级」。
func (in *install) carryEnv(from *install, portOffset int) error {
	b, err := os.ReadFile(from.envFile()) // #nosec G304 // 冒烟自己的安装目录
	if err != nil {
		return err
	}
	var lines []string
	for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if !addressLine.MatchString(strings.TrimSpace(line)) {
			lines = append(lines, line)
		}
	}
	if portOffset != 0 {
		overrides, err := in.addressOverrides(portOffset)
		if err != nil {
			return err
		}
		for _, v := range overrides {
			lines = append(lines, v[0]+"="+v[1])
		}
	}
	return os.WriteFile(in.envFile(), []byte(strings.Join(lines, "\n")+"\n"), 0o600) // #nosec G703 // 冒烟自己的安装目录
}

// envFill 是照部署说明要在 .env 里填的东西。
type envFill struct {
	postgres, redis, dataDir string
	portOffset               int
}

// writeEnv 照部署说明填 .env：包里的 .env.example 去掉要填的几项，再接上填好的值（新的随机密钥与管理员
// 密码、冒烟专用的库、数据目录；挪端口时再加上四个组件的地址）。返回管理员密码。
func (in *install) writeEnv(fill envFill) (string, error) {
	template, err := os.ReadFile(filepath.Join(in.dir, ".env.example")) // #nosec G304 // 解开的发布包
	if err != nil {
		return "", err
	}
	password := randomHex(16)
	values := [][2]string{
		{"LIUSHA_SANDBOX_TOKEN", randomHex(32)},
		{"LIUSHA_LLM_ENCRYPTION_KEY", randomHex(32)},
		{"LIUSHA_ADMIN_INITIAL_PASSWORD", password},
		{"LIUSHA_POSTGRES_URL", quote(fill.postgres)},
		{"LIUSHA_REDIS_URL", quote(fill.redis)},
		{"LIUSHA_DATA_DIR", quote(filepath.ToSlash(fill.dataDir))},
	}
	if fill.portOffset != 0 {
		overrides, err := in.addressOverrides(fill.portOffset)
		if err != nil {
			return "", err
		}
		values = append(values, overrides...)
	}
	keys := make([]string, len(values))
	for i, v := range values {
		keys[i] = regexp.QuoteMeta(v[0])
	}
	filled := regexp.MustCompile(`^#?(` + strings.Join(keys, "|") + `)=`)
	var b strings.Builder
	for _, line := range strings.Split(strings.TrimRight(string(template), "\n"), "\n") {
		if !filled.MatchString(strings.TrimSpace(line)) {
			b.WriteString(line + "\n")
		}
	}
	for _, v := range values {
		b.WriteString(v[0] + "=" + v[1] + "\n")
	}
	return password, os.WriteFile(in.envFile(), []byte(b.String()), 0o600)
}

// quote 写成单引号值（.env 里原样读出，连接串里的 ? & 不用转义）。
func quote(s string) string { return "'" + s + "'" }

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // 系统随机源不可用，没法继续
	}
	return hex.EncodeToString(b)
}

// layout 是包里 config.yaml 写的组件地址（与程序读的是同一份）。沙盒是池：包里那份只有一台
// （main），按它挪端口，健康检查也打这一台。
//
// 上一版的包可能是沙盒池之前的写法（0.21 及以前只有 sandbox.url 一台）：读的时候认两种，
// 单台的那一种按池里的 main 对待（升级前建立的任务都钉在它上面）；写 .env 时按包自己的写法
// 用它认得的变量名。
type layout struct {
	API struct {
		ListenAddr string `yaml:"listen_addr"`
	} `yaml:"api"`
	Proxy struct {
		ListenAddr string `yaml:"listen_addr"`
	} `yaml:"proxy"`
	Runner struct {
		ListenAddr string `yaml:"listen_addr"`
		URL        string `yaml:"url"`
	} `yaml:"runner"`
	Sandbox struct {
		ListenAddr string `yaml:"listen_addr"`
		URL        string `yaml:"url"` // 沙盒池之前的写法：只有这一台
	} `yaml:"sandbox"`
	// Sandboxes 是沙盒池：沙盒名 → 访问地址（池里的每一台都要挪）。
	Sandboxes map[string]string `yaml:"sandboxes"`
	// single 报告这份配置是沙盒池之前的写法（沙盒地址写在 sandbox.url，没有 sandboxes）。
	single bool
}

// endpoints 是从本机访问各组件的地址。
type endpoints struct {
	api, proxy, runner, sandbox string
}

func (in *install) layout(offset int) (layout, error) {
	var l layout
	b, err := os.ReadFile(filepath.Join(in.dir, "config.yaml")) // #nosec G304 // 解开的发布包
	if err != nil {
		return l, err
	}
	if err := yaml.Unmarshal(b, &l); err != nil {
		return l, fmt.Errorf("读 config.yaml：%w", err)
	}
	for _, p := range []*string{&l.API.ListenAddr, &l.Proxy.ListenAddr, &l.Runner.ListenAddr, &l.Sandbox.ListenAddr} {
		if *p, err = shiftAddr(*p, offset); err != nil {
			return l, err
		}
	}
	if l.Runner.URL, err = shiftURL(l.Runner.URL, offset); err != nil {
		return l, err
	}
	for name, u := range l.Sandboxes {
		if l.Sandboxes[name], err = shiftURL(u, offset); err != nil {
			return l, err
		}
	}
	if len(l.Sandboxes) == 0 && l.Sandbox.URL != "" {
		if l.Sandbox.URL, err = shiftURL(l.Sandbox.URL, offset); err != nil {
			return l, err
		}
		l.Sandboxes, l.single = map[string]string{"main": l.Sandbox.URL}, true
	}
	return l, nil
}

// sandboxURL 是池里 main 那一台的地址（升级前建立的任务钉在它上面；包里的池只有它）。没有 main
// 时取字典序第一台，没有池也没有 sandbox.url 则报错——冒烟要打一台沙盒的健康检查。
func (l layout) sandboxURL() (string, error) {
	if u, ok := l.Sandboxes["main"]; ok {
		return u, nil
	}
	if len(l.Sandboxes) == 0 {
		return "", errors.New("config.yaml 里没有沙盒的地址（sandboxes 或 sandbox.url）")
	}
	return l.Sandboxes[slices.Min(slices.Collect(maps.Keys(l.Sandboxes)))], nil
}

// addressOverrides 是挪端口时写进 .env 的地址（配置键的环境变量覆盖，部署方改端口也是这么写）。
func (in *install) addressOverrides(offset int) ([][2]string, error) {
	l, err := in.layout(offset)
	if err != nil {
		return nil, err
	}
	out := [][2]string{
		{"LIUSHA_API_LISTEN_ADDR", l.API.ListenAddr},
		{"LIUSHA_PROXY_LISTEN_ADDR", l.Proxy.ListenAddr},
		{"LIUSHA_RUNNER_LISTEN_ADDR", l.Runner.ListenAddr},
		{"LIUSHA_RUNNER_URL", l.Runner.URL},
		{"LIUSHA_SANDBOX_LISTEN_ADDR", l.Sandbox.ListenAddr},
	}
	if l.single {
		// 沙盒池之前的包只认 sandbox.url 这一个键（LIUSHA_SANDBOX_URL），不认按名字覆盖的那一种。
		return append(out, [2]string{"LIUSHA_SANDBOX_URL", l.Sandboxes["main"]}), nil
	}
	// 沙盒池按台逐个写覆盖：LIUSHA_SANDBOXES_<名字大写>
	for _, name := range slices.Sorted(maps.Keys(l.Sandboxes)) {
		out = append(out, [2]string{"LIUSHA_SANDBOXES_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_")), l.Sandboxes[name]})
	}
	return out, nil
}

func (in *install) endpoints(offset int) (endpoints, error) {
	l, err := in.layout(offset)
	if err != nil {
		return endpoints{}, err
	}
	sb, err := l.sandboxURL()
	if err != nil {
		return endpoints{}, err
	}
	return endpoints{
		api:     "http://" + localAddr(l.API.ListenAddr),
		proxy:   "http://" + localAddr(l.Proxy.ListenAddr),
		runner:  strings.TrimRight(l.Runner.URL, "/"),
		sandbox: strings.TrimRight(sb, "/"),
	}, nil
}

func shiftAddr(addr string, offset int) (string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("config.yaml 里的地址 %q：%w", addr, err)
	}
	p, err := strconv.Atoi(port)
	if err != nil {
		return "", fmt.Errorf("config.yaml 里的端口 %q：%w", addr, err)
	}
	return net.JoinHostPort(host, strconv.Itoa(p+offset)), nil
}

func shiftURL(raw string, offset int) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("config.yaml 里的地址 %q：%w", raw, err)
	}
	if u.Host, err = shiftAddr(u.Host, offset); err != nil {
		return "", err
	}
	return u.String(), nil
}

// localAddr 把监听地址换成从本机访问的地址：「所有网卡」（0.0.0.0、::、空主机）换成 127.0.0.1。
func localAddr(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return listen
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}

// checkLayout 核对包里该有的文件都在、程序可执行。
func (r *run) checkLayout() (string, error) {
	for _, f := range packageFiles() {
		st, err := os.Stat(filepath.Join(r.pkg.dir, f))
		if err != nil {
			return "", fmt.Errorf("包里缺 %s", f)
		}
		if f == exeName() && runtime.GOOS != "windows" && st.Mode().Perm()&0o111 == 0 {
			return "", fmt.Errorf("包里的 %s 不可执行", f)
		}
	}
	return strings.Join(packageFiles(), "、") + " 都在", nil
}

// checkVersion 核对 liusha version 打印的版本。
func (r *run) checkVersion(want string) (string, error) {
	out, err := exec.Command(r.pkg.exe(), "version").CombinedOutput() // #nosec G204 // 解开的发布包里的程序
	got := strings.TrimSpace(string(out))
	if err != nil {
		return "", fmt.Errorf("liusha version 跑不起来：%w %s", err, got)
	}
	if got != want {
		return "", fmt.Errorf("打印的是「%s」，应为「%s」", got, want)
	}
	return got, nil
}
