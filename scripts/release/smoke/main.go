// smoke 拿发布压缩包照 deployments/README「二进制」一节装一遍、用一遍：发版流程在上传之前对每个平台的包各跑
// 一遍（release.yml），有一项不过就不上传、镜像也不推送。
//
//	go run ./scripts/release/smoke -mode fresh   -pkg <新包> -version <新版本> -postgres <URL> -redis <URL>
//	go run ./scripts/release/smoke -mode upgrade -pkg <新包> -version <新版本> \
//	    -prev-pkg <上一版包> -prev-version <上一版版本> -postgres <URL> -redis <URL>
//
//	fresh    全新安装：新包解压到空目录，照包里的 .env.example 填出 .env，接一个空库启动（serve 启动时迁移、
//	         首次启动建管理员）→ 登录、核对各组件都通、包里程序的架构与包名相符 → 正常停止。
//	upgrade  上一版升级：上一版的包先从空库装起、登录、建一个场景，正常停止；换上新包（程序、config.yaml、
//	         .env.example 取新包里的，.env 沿用——挪端口写的地址换成新包认的变量名——数据目录沿用）再启动：
//	         升级前登录的会话仍然有效、建的场景原样还在、版本已是新版 → 正常停止。新版若新增了必须在 .env
//	         里填的项，这一步不过：升级说明要写明，这里的填写也要补上。上一版的包按它自己的配置写法读
//	         （沙盒池之前的 sandbox.url 也认），不拿这一版的目光去读上一版的 config.yaml。
//
// 启停照各平台的部署说明：Linux、macOS 直接运行 serve、停止发 SIGTERM；Windows 注册成服务、经服务控制管理器
// 启停（要管理员权限）。正常停止 = 收尾后以退出码 0 结束。
//
// -postgres 是冒烟专用的 PostgreSQL（要带 pgvector；会被迁移并写入，不要指向有数据的库），-redis 是冒烟专用的
// Redis（用库号隔开即可），两种情形各用各的。本机同时开着别的实例时，-port-offset 把四个组件的端口整体挪开
// （写进 .env，与部署方改端口是同一个做法）。包是 scripts/release/package.sh 的产物，在哪个平台跑就给哪个
// 平台的包；-arch 说这个包该是哪个架构的，机器架构与它不同时必须显式给（Apple 芯片上跑 Intel 包就是），包里的
// 程序对不上就不算过——转译让错的架构照样跑得起来，只看跑没跑通查不出来。liusha 在这里是黑盒：只经命令行、
// HTTP 与部署文件打交道，不引用本仓的业务包。
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// 等启动的上限取得宽：程序自己退出的话当场就知道，只有挂住不退才会等满。等停止的上限盖过 runner 排空
// （runner.drain_timeout_seconds 缺省 30 秒）与各层收尾。
const (
	readyTimeout = 5 * time.Minute
	stopTimeout  = 2 * time.Minute
)

// 升级前建的场景：升级后它原样还在，才算升级没有丢数据。
const (
	scenarioCode = "smoke-upgrade"
	scenarioBody = "升级冒烟：这一段正文是上一版写进去的，升级后应当原样还在。"
)

type options struct {
	mode, pkg, version, prevPkg, prevVersion, postgres, redis string
	arch                                                      string
	portOffset                                                int
}

func main() {
	var o options
	flag.StringVar(&o.mode, "mode", "", "fresh（全新安装）或 upgrade（上一版升级）")
	flag.StringVar(&o.pkg, "pkg", "", "新包（.tar.gz / .zip）")
	flag.StringVar(&o.version, "version", "", "新包的版本号（liusha version 应当打印的）")
	flag.StringVar(&o.prevPkg, "prev-pkg", "", "upgrade：上一版的包")
	flag.StringVar(&o.prevVersion, "prev-version", "", "upgrade：上一版的版本号")
	flag.StringVar(&o.postgres, "postgres", "", "冒烟专用的 PostgreSQL 连接串（要带 pgvector）")
	flag.StringVar(&o.redis, "redis", "", "冒烟专用的 Redis 地址")
	flag.StringVar(&o.arch, "arch", runtime.GOARCH, "包应当对应哪个架构（GOARCH 写法），缺省本机")
	flag.IntVar(&o.portOffset, "port-offset", 0, "四个组件的端口整体挪开多少（本机另开着实例时用）")
	flag.Parse()
	if err := o.validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		flag.Usage()
		os.Exit(2)
	}
	work, err := os.MkdirTemp("", "liusha-release-smoke-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "建工作目录：", err)
		os.Exit(2)
	}
	r := &run{opts: o, work: work, data: filepath.Join(work, "data")}
	code := r.main()
	r.cleanup()
	os.Exit(code)
}

func (o *options) validate() error {
	switch o.mode {
	case "fresh":
		if o.prevPkg != "" || o.prevVersion != "" {
			return fmt.Errorf("fresh 不收 -prev-pkg / -prev-version")
		}
	case "upgrade":
		if o.prevPkg == "" || o.prevVersion == "" {
			return fmt.Errorf("upgrade 要给 -prev-pkg 与 -prev-version")
		}
	default:
		return fmt.Errorf("-mode 只能是 fresh 或 upgrade")
	}
	for name, v := range map[string]string{"-pkg": o.pkg, "-version": o.version, "-postgres": o.postgres, "-redis": o.redis} {
		if v == "" {
			return fmt.Errorf("缺少 %s", name)
		}
	}
	for _, p := range []string{o.pkg, o.prevPkg} {
		if p == "" {
			continue
		}
		if _, err := os.Stat(p); err != nil {
			return fmt.Errorf("找不到压缩包：%w", err)
		}
	}
	return nil
}

// run 是一次冒烟：工作目录、数据目录、当前阶段与结果。
type run struct {
	opts       options
	work, data string

	phase    string
	pkg      *install  // 当前装着的包
	server   *instance // 当前运行着的 serve，没有为 nil
	starts   int       // 第几次启动（Windows 上用来给服务起名）
	ep       endpoints
	api      *apiClient
	password string

	pass, fail int
	lastOK     bool
	failed     []string
	skipped    []string
}

func (r *run) main() int {
	if r.opts.mode == "fresh" {
		r.phase = "全新安装"
		fmt.Printf("==== 全新安装：%s（%s）\n", filepath.Base(r.opts.pkg), r.opts.version)
		if !r.installFresh(r.opts.pkg, "package") {
			return r.report()
		}
		r.expect("包的内容", r.checkLayout)
		if r.lastOK {
			r.expect("程序的目标架构", r.checkArch)
		}
		if r.lastOK {
			r.expect("启动", r.start)
		}
		if r.lastOK {
			r.verify(r.opts.version, "pentest", "ctf")
			r.expect("正常停止", r.stop)
		}
		return r.report()
	}

	r.phase = "升级前"
	fmt.Printf("==== 升级前：上一版 %s（%s）从空库装起\n", filepath.Base(r.opts.prevPkg), r.opts.prevVersion)
	if !r.installFresh(r.opts.prevPkg, "previous") {
		return r.report()
	}
	r.expect("上一版包的内容", r.checkLayout)
	if r.lastOK {
		r.expect("上一版的架构", r.checkArch)
	}
	if r.lastOK {
		r.expect("上一版的版本", func() (string, error) { return r.checkVersion(r.opts.prevVersion) })
	}
	if r.lastOK {
		r.expect("上一版启动", r.start)
	}
	if r.lastOK {
		r.expect("登录", r.login)
		r.expect("建一个场景", r.seedScenario)
		r.expect("正常停止", r.stop)
	}
	if r.fail > 0 {
		r.skipped = append(r.skipped, "升级后：升级前有失败项，换上新包这一步没有跑")
		return r.report()
	}

	r.phase = "升级后"
	fmt.Printf("\n==== 升级后：换上新包 %s（%s），.env 与数据目录沿用\n", filepath.Base(r.opts.pkg), r.opts.version)
	oldSession := r.api // 升级前登录的那一个会话，换包之后拿它再试
	previous := r.pkg
	next, err := unpack(r.opts.pkg, filepath.Join(r.work, "package"))
	if err != nil {
		r.record("解压新包", "", err)
		return r.report()
	}
	if err := next.carryEnv(previous, r.opts.portOffset); err != nil {
		r.record("沿用 .env", "", err)
		return r.report()
	}
	r.pkg = next
	r.expect("新包的内容", r.checkLayout)
	if r.lastOK {
		r.expect("新包的架构", r.checkArch)
	}
	if r.lastOK {
		r.expect("启动（数据库迁移在这一步跑）", r.start)
	}
	if r.lastOK {
		r.verify(r.opts.version, "pentest", "ctf", scenarioCode)
		r.expect("升级前登录的会话", func() (string, error) { return oldSession.checkSession() })
		r.expect("升级前建的场景", r.checkScenarioBody)
		r.expect("正常停止", r.stop)
	}
	return r.report()
}

// installFresh 解压一个包并照部署说明填出 .env（新的随机密钥与管理员密码、冒烟专用的库、数据目录）。
func (r *run) installFresh(archive, dir string) bool {
	in, err := unpack(archive, filepath.Join(r.work, dir))
	if err == nil {
		r.password, err = in.writeEnv(envFill{postgres: r.opts.postgres, redis: r.opts.redis, dataDir: r.data, portOffset: r.opts.portOffset})
	}
	if err != nil {
		r.record("准备安装目录", "", err)
		return false
	}
	r.pkg = in
	return true
}

// verify 是装好、启动之后的一遍核对：ver 是应当报出的版本，scenarios 是场景清单里应当有的编号。
func (r *run) verify(ver string, scenarios ...string) {
	r.expect("程序版本", func() (string, error) { return r.checkVersion(ver) })
	r.expect("控制台首页", r.api.checkConsole)
	r.expect("健康检查", r.api.checkHealthz)
	r.expect("未登录时接口被拒", r.api.checkUnauthorized)
	r.expect("登录", r.login)
	r.expect("接口报出的版本", func() (string, error) { return r.api.checkVersion(ver) })
	r.expect("场景清单", func() (string, error) { return r.api.checkScenarios(scenarios...) })
	r.expect("出厂审批规则", r.api.checkApprovalRules)
	r.expect("沙盒给出了工具可用性", r.api.checkTools)
	r.expect("代理状态", r.api.checkProxyStatus)
	r.expect("runner 与沙盒的健康检查", r.checkComponents)
	r.expect("代理在监听", r.checkProxyPort)
}

// expect 跑一项检查：检查函数说明它看到的情形，返回错误即不通过；结论记在 lastOK。
func (r *run) expect(name string, check func() (string, error)) {
	seen, err := check()
	r.record(name, seen, err)
}

func (r *run) record(name, seen string, err error) {
	if err == nil {
		r.pass++
		r.lastOK = true
		fmt.Printf("  ✓ %s：%s\n", name, seen)
		return
	}
	r.fail++
	r.lastOK = false
	fmt.Printf("  ✗ %s：%v\n", name, err)
	r.failed = append(r.failed, fmt.Sprintf("%s · %s：%v", r.phase, name, err))
}

// report 汇总，失败时带上程序的输出与日志末尾；返回退出码。
func (r *run) report() int {
	fmt.Printf("\n==== 冒烟结果（%s）：%d 项通过，%d 项失败\n", r.opts.mode, r.pass, r.fail)
	for _, f := range r.failed {
		fmt.Println("FAIL    " + f)
	}
	for _, s := range r.skipped {
		fmt.Println("skipped " + s)
	}
	if r.fail > 0 {
		r.diagnose()
		return 1
	}
	fmt.Printf("\n发布包冒烟通过（%d 项）\n", r.pass)
	return 0
}

// diagnose 打印失败现场：运行时自己的报错（标准错误）与日志的末尾。
func (r *run) diagnose() {
	fmt.Println("\n==== 失败现场（程序报错与日志的末尾）")
	files, _ := filepath.Glob(filepath.Join(r.work, "serve-*.err"))
	files = append(files, filepath.Join(r.data, "logs", "serve.log"))
	for _, f := range files {
		b, err := os.ReadFile(f) // #nosec G304 // 冒烟自己的工作目录
		if err != nil || len(b) == 0 {
			continue
		}
		fmt.Println("--- " + f)
		lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
		if len(lines) > 30 {
			lines = lines[len(lines)-30:]
		}
		for _, l := range lines {
			if len(l) > 400 {
				l = l[:400] + "…"
			}
			fmt.Println(l)
		}
	}
}

// cleanup 结束还在运行的 serve（失败兜底），删掉工作目录。
func (r *run) cleanup() {
	if r.server != nil {
		r.server.kill()
		r.server = nil
	}
	_ = os.RemoveAll(r.work)
}
