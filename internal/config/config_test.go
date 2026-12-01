package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// templatePath 是本包目录下的配置文件模板：发布压缩包与容器部署用的就是这份。
const templatePath = "config.yaml"

// editTemplate 对模板做一处文本替换后写到临时文件；old 必须恰好出现一次，防止模板改动后测试悄悄失效。
func editTemplate(t *testing.T, old, new string) string {
	t.Helper()
	b, err := os.ReadFile(templatePath)
	if err != nil {
		t.Fatal(err)
	}
	body := string(b)
	if n := strings.Count(body, old); n != 1 {
		t.Fatalf("模板中 %q 出现 %d 次，期望 1 次", old, n)
	}
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(strings.Replace(body, old, new, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// 仓库里的 config.yaml 本身必须能加载：它就是交给用户的那份。数据目录按当前用户主目录展开，
// 工作区、日志、证书目录都在它之下。
func TestLoad_Template(t *testing.T) {
	cfg, err := Load(templatePath)
	if err != nil {
		t.Fatalf("config.yaml 应可加载: %v", err)
	}
	// 可热改旋钮的出厂值钉在这里：系统设置页以它们为底，代码不内置第二份。
	if r := cfg.Runtime; r != (RuntimeConfig{StepLLMTimeoutSeconds: 300, StepToolTimeoutSeconds: 1800, ToolOutputWindowBytes: 65536}) {
		t.Fatalf("runtime 段出厂值不符: %+v", r)
	}
	if c := cfg.Compaction; c != (CompactionConfig{PlannerContextRatio: 0.6, ExecutorContextRatio: 0.5, EvaluatorContextRatio: 0.5, MonitorContextRatio: 0.5}) {
		t.Fatalf("compaction 段出厂值不符: %+v", c)
	}
	// 僵尸判定阈值跟着存活心跳的粒度走：心跳每 30 秒续约一次，120 秒即连续四次没有续约。
	if cfg.Runner.RunRecoveryTimeoutSeconds != 120 {
		t.Fatalf("runner.run_recovery_timeout_seconds 出厂值 = %d，期望 120", cfg.Runner.RunRecoveryTimeoutSeconds)
	}
	// 任务数的出厂值与缺省账户的在途上限相称：一个任务约占 3–4 个名额，缺省账户跑 3 个任务
	// 即占满，再多只会让调用排到预算的一半而放弃（动作重做）。账户上限改动时这里要一并复核。
	if cfg.API.ListenAddr != "0.0.0.0:8580" || cfg.Runner.Concurrency != 3 || cfg.Runner.URL != "http://127.0.0.1:8590" {
		t.Fatalf("取值与 config.yaml 不符: api=%q concurrency=%d runner.url=%q", cfg.API.ListenAddr, cfg.Runner.Concurrency, cfg.Runner.URL)
	}
	// 出厂只信回环上的反代：直连部署（二进制、单镜像）里客户端自己写的 X-Forwarded-For 一律不采信。
	if !slices.Equal(cfg.API.TrustedProxies, []string{"127.0.0.0/8", "::1/128"}) {
		t.Fatalf("api.trusted_proxies 出厂值 = %v，期望只含回环", cfg.API.TrustedProxies)
	}
	// 并发相关的出厂值钉在这里：它们是实测得出的（见 config.yaml 的注释），改动必须是有意为之。
	if c := cfg.LLM; c.AccountConcurrency != 4 {
		t.Fatalf("llm.account_concurrency 出厂值 = %d，期望 4", c.AccountConcurrency)
	}
	if r := cfg.Runner; r.ActionParallelism != 4 || r.VerificationParallelism != 3 || r.MonitorIntervalSeconds != 360 {
		t.Fatalf("任务宽度与监察间隔的出厂值不符: action=%d verification=%d monitor=%ds",
			r.ActionParallelism, r.VerificationParallelism, r.MonitorIntervalSeconds)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(home, "data", "liusha")
	if cfg.DataDir != dataDir {
		t.Fatalf("data_dir = %q，期望 %q", cfg.DataDir, dataDir)
	}
	for got, want := range map[string]string{
		cfg.WorkspaceDir(): filepath.Join(dataDir, "workspace"),
		cfg.LogDir():       filepath.Join(dataDir, "logs"),
		cfg.CertDir():      filepath.Join(dataDir, "certs"),
	} {
		if got != want {
			t.Fatalf("数据子目录 = %q，期望 %q", got, want)
		}
	}
	// 密钥在模板里一律留空，经环境变量注入。
	for key, v := range map[string]string{
		"postgres.url": cfg.Postgres.URL, "redis.url": cfg.Redis.URL, "sandbox.token": cfg.Sandbox.Token,
		"llm.encryption_key": cfg.LLM.EncryptionKey, "admin.initial_password": cfg.Admin.InitialPassword,
	} {
		if v != "" && os.Getenv("LIUSHA_"+strings.ToUpper(strings.ReplaceAll(key, ".", "_"))) == "" {
			t.Fatalf("模板里的密钥 %s 应留空，got %q", key, v)
		}
	}
}

// 没有配置文件就不启动：程序不内置任何配置。
func TestLoad_FileRequired(t *testing.T) {
	if _, err := Load(""); err == nil || !strings.Contains(err.Error(), "未指定配置文件") {
		t.Fatalf("未指定配置文件应报错，got %v", err)
	}
	missing := filepath.Join(t.TempDir(), "nope.yaml")
	if _, err := Load(missing); err == nil || !strings.Contains(err.Error(), "nope.yaml") {
		t.Fatalf("配置文件不存在应报错并指出路径，got %v", err)
	}
}

// 缺键直接报错并列出缺的键，不拿任何值顶替。
func TestLoad_MissingKeyFails(t *testing.T) {
	for _, c := range []struct{ line, key string }{
		{"  concurrency: 3                     # 同时执行的任务数\n", "runner.concurrency"},
		{"  cookie_secure: false", "api.cookie_secure"},
		{"  level: info                        # debug / info / warn / error\n", "log.level"},
		{"data_dir: ~/data/liusha\n", "data_dir"},
		// 可热改的旋钮同样必须在这里给出出厂值：缺了就拒绝启动，不拿代码里的数顶替。
		{"  step_llm_timeout_seconds: 300", "runtime.step_llm_timeout_seconds"},
		{"  executor_context_ratio: 0.5\n", "compaction.executor_context_ratio"},
	} {
		p := editTemplate(t, c.line, "")
		_, err := Load(p)
		if err == nil || !strings.Contains(err.Error(), "缺少键") || !strings.Contains(err.Error(), c.key) {
			t.Fatalf("缺 %s 应报错并列出该键，got %v", c.key, err)
		}
	}
}

// 写了值为空（yaml 的 null）等同于没写这个键。
func TestLoad_NullValueIsMissing(t *testing.T) {
	p := editTemplate(t, `  callback_host: ""`, "  callback_host:")
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "sandbox.callback_host") {
		t.Fatalf("值为空的键应按缺键报错，got %v", err)
	}
}

// 不认识的键（拼错、已删除的旧键）报错，不静默忽略。
func TestLoad_UnknownKeyFails(t *testing.T) {
	for _, c := range []struct{ old, new, key string }{
		{"  concurrency: 3", "  concurency: 3\n  concurrency: 3", "concurency"},
		// 已删除的键：LLM 种子、内部约定、改名前的旧键。
		{"data_dir: ~/data/liusha\n", "data_dir: ~/data/liusha\nproviders:\n  main: {type: openai_chat_completions}\n", "providers"},
		{"  stream_max_len: 100000", "  stream_name: x\n  stream_max_len: 100000", "stream_name"},
		{"  concurrency: 3", "  asynq_concurrency: 3\n  concurrency: 3", "asynq_concurrency"},
		// 已改名的键：单步 LLM 看门狗从 runner 段挪到 runtime 段（与设置页的字段同名）。
		{"  concurrency: 3", "  step_llm_timeout_seconds: 300\n  concurrency: 3", "step_llm_timeout_seconds"},
	} {
		p := editTemplate(t, c.old, c.new)
		if _, err := Load(p); err == nil || !strings.Contains(err.Error(), c.key) {
			t.Fatalf("未知键 %s 应报错并指出该键，got %v", c.key, err)
		}
	}
}

// 没有意义的取值报错，不替换成别的值。
func TestLoad_InvalidValueFails(t *testing.T) {
	for _, c := range []struct{ old, new, key string }{
		{"  concurrency: 3", "  concurrency: 0", "runner.concurrency"},
		{"  level: info", "  level: verbose", "log.level"},
		{"  format: json", "  format: text", "log.format"},
		{"  max_size_bytes: 104857600", "  max_size_bytes: 1000", "log.max_size_bytes"},
		{"  pool_size: 20", "  pool_size: 0", "redis.pool_size"},
		{"  account_concurrency: 4", "  account_concurrency: -1", "llm.account_concurrency"},
		{"  action_parallelism: 4", "  action_parallelism: 0", "runner.action_parallelism"},
		{"  verification_parallelism: 3", "  verification_parallelism: 0", "runner.verification_parallelism"},
		{"  monitor_interval_seconds: 360", "  monitor_interval_seconds: 0", "runner.monitor_interval_seconds"},
		{"  min_conns: 2", "  min_conns: 50", "postgres.min_conns"},
		{"  run_recovery_timeout_seconds: 120", "  run_recovery_timeout_seconds: 60", "runner.run_recovery_timeout_seconds"},
		{"  step_tool_timeout_seconds: 1800", "  step_tool_timeout_seconds: 0", "runtime.step_tool_timeout_seconds"},
		{"  tool_output_window_bytes: 65536", "  tool_output_window_bytes: 0", "runtime.tool_output_window_bytes"},
		{"  tool_output_window_bytes: 65536", "  tool_output_window_bytes: 100001", "runtime.tool_output_window_bytes"},
		{"  planner_context_ratio: 0.6", "  planner_context_ratio: 0.95", "compaction.planner_context_ratio"},
		{"  evaluator_context_ratio: 0.5", "  evaluator_context_ratio: 0", "compaction.evaluator_context_ratio"},
		{"    max_429: 4", "    max_429: 5", "llm.retry.backoff_429_seconds"},
		{"  public_addr: \"\"", "  public_addr: \"58588\"", "proxy.public_addr"},
		{"  public_addr: \"\"", "  public_addr: \":70000\"", "proxy.public_addr"},
		// 检索后端：地址须是带主机的 http(s) 地址；只有密钥没有地址，检索不会启用
		{"  url: \"\"                            # 搜索接口地址", "  url: \"search.internal:8080\"       # 搜索接口地址", "web_search.url"},
		{"  url: \"\"                            # 搜索接口地址", "  url: \"ftp://search.internal\"      # 搜索接口地址", "web_search.url"},
		{"  api_key: \"\"                        # 密钥（LIUSHA_WEB_SEARCH_API_KEY）", "  api_key: \"k\"                       # 密钥（LIUSHA_WEB_SEARCH_API_KEY）", "web_search.api_key"},
		// 鉴权头名由部署方填：写错了启动时就报出，而不是等到每次检索都失败、原因埋在工具输出里
		{"  auth_header: \"\"                    # 鉴权头名，留空 = Authorization", "  auth_header: \"bad:name\"", "web_search.auth_header"},
		{"  auth_header: \"\"                    # 鉴权头名，留空 = Authorization", "  auth_header: \"bad header\"", "web_search.auth_header"},
		// 反代名单写错了启动时就报出：否则 ClientIP 的采信范围与部署方以为的不一样
		{"  trusted_proxies: [\"127.0.0.0/8\", \"::1/128\"]", "  trusted_proxies: [nginx]", "api.trusted_proxies"},
		{"  trusted_proxies: [\"127.0.0.0/8\", \"::1/128\"]", "  trusted_proxies: [10.0.0.0/33]", "api.trusted_proxies"},
		// 相对路径依赖进程工作目录：以服务方式运行时不可靠，拒绝。
		{"data_dir: ~/data/liusha", "data_dir: data/liusha", "data_dir"},
	} {
		p := editTemplate(t, c.old, c.new)
		if _, err := Load(p); err == nil || !strings.Contains(err.Error(), c.key) {
			t.Fatalf("%s 取值无效应报错，got %v", c.key, err)
		}
	}
}

// 文件里的每个键都能被 LIUSHA_<键> 环境变量覆盖（含密钥与数据目录）；值为空串的环境变量不覆盖。
// proxy.public_addr 可写「主机:端口」或只写「:端口」。
func TestLoad_ProxyPublicAddr(t *testing.T) {
	for _, v := range []string{"10.0.0.5:58588", ":58588", "proxy.example.com:58588", "[::1]:8588"} {
		t.Setenv("LIUSHA_PROXY_PUBLIC_ADDR", v)
		cfg, err := Load(templatePath)
		if err != nil || cfg.Proxy.PublicAddr != v {
			t.Fatalf("public_addr=%q 应可加载，got %q err=%v", v, cfg.Proxy.PublicAddr, err)
		}
	}
}

// 网页检索后端：模板里不启用（地址为空）；地址、鉴权头名与密钥都能由环境变量给，给了即启用。
func TestLoad_WebSearch(t *testing.T) {
	cfg, err := Load(templatePath)
	if err != nil || cfg.WebSearch.URL != "" || cfg.WebSearch.AuthHeader != "" || cfg.WebSearch.APIKey != "" {
		t.Fatalf("模板应不启用检索，got %+v err=%v", cfg.WebSearch, err)
	}
	const endpoint = "http://search.internal:8080/search?format=json"
	t.Setenv("LIUSHA_WEB_SEARCH_URL", endpoint)
	t.Setenv("LIUSHA_WEB_SEARCH_AUTH_HEADER", "X-Subscription-Token")
	t.Setenv("LIUSHA_WEB_SEARCH_API_KEY", "k")
	cfg, err = Load(templatePath)
	want := WebSearchConfig{URL: endpoint, AuthHeader: "X-Subscription-Token", APIKey: "k"}
	if err != nil || cfg.WebSearch != want {
		t.Fatalf("检索后端应可由环境变量接入，got %+v want %+v err=%v", cfg.WebSearch, want, err)
	}
}

// 配了密钥或鉴权头名却没有地址，几乎一定是漏填了地址：拒绝启动，而不是静默不启用。
func TestLoad_WebSearchKeyWithoutURLRejected(t *testing.T) {
	for _, env := range []string{"LIUSHA_WEB_SEARCH_API_KEY", "LIUSHA_WEB_SEARCH_AUTH_HEADER"} {
		t.Setenv(env, "k")
		_, err := Load(templatePath)
		if err == nil {
			t.Fatalf("%s 配了但没有地址：应拒绝启动并指出漏填", env)
		}
		t.Setenv(env, "")
	}
}

func TestLoad_EnvOverridesFile(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("LIUSHA_DATA_DIR", dataDir)
	t.Setenv("LIUSHA_SANDBOX_URL", "http://sandbox:8591")
	t.Setenv("LIUSHA_RUNNER_CONCURRENCY", "16")
	t.Setenv("LIUSHA_POSTGRES_URL", "postgres://u:p@db:5432/liusha")
	t.Setenv("LIUSHA_REDIS_URL", "redis://:p@redis:6379/0")
	t.Setenv("LIUSHA_LLM_ENCRYPTION_KEY", "ab")
	t.Setenv("LIUSHA_ADMIN_INITIAL_PASSWORD", "changeme-admin")
	t.Setenv("LIUSHA_RUNNER_URL", "")
	cfg, err := Load(templatePath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DataDir != dataDir || cfg.Sandbox.URL != "http://sandbox:8591" || cfg.Runner.Concurrency != 16 ||
		cfg.Postgres.URL != "postgres://u:p@db:5432/liusha" || cfg.Redis.URL != "redis://:p@redis:6379/0" ||
		cfg.LLM.EncryptionKey != "ab" || cfg.Admin.InitialPassword != "changeme-admin" {
		t.Fatalf("环境变量未覆盖: %+v", cfg)
	}
	if cfg.Runner.URL != "http://127.0.0.1:8590" {
		t.Fatalf("值为空串的环境变量不应覆盖文件，runner.url = %q", cfg.Runner.URL)
	}
}

// 名单类的键也能由环境变量给：逗号分隔（多镜像部署经 compose 把 nginx 所在网段交给 api）；
// 单个 IP 与 CIDR 都认。
func TestLoad_TrustedProxiesFromEnv(t *testing.T) {
	t.Setenv("LIUSHA_API_TRUSTED_PROXIES", "172.30.80.0/24,10.1.2.3")
	cfg, err := Load(templatePath)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"172.30.80.0/24", "10.1.2.3"}; !slices.Equal(cfg.API.TrustedProxies, want) {
		t.Fatalf("api.trusted_proxies = %v，期望 %v", cfg.API.TrustedProxies, want)
	}
}

// browser_python 写空串表示本机惯用名；写了就按写的用。
func TestLoad_BrowserPython(t *testing.T) {
	cfg, err := Load(templatePath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Sandbox.BrowserPython != "python3" && cfg.Sandbox.BrowserPython != "python" {
		t.Fatalf("browser_python 空串应解析为本机惯用名，got %q", cfg.Sandbox.BrowserPython)
	}
	t.Setenv("LIUSHA_SANDBOX_BROWSER_PYTHON", "/opt/venv/bin/python")
	if cfg, err = Load(templatePath); err != nil || cfg.Sandbox.BrowserPython != "/opt/venv/bin/python" {
		t.Fatalf("显式 browser_python 应原样使用: %q %v", cfg.Sandbox.BrowserPython, err)
	}
}
