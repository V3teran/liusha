//go:build integration

// Package systest 在测试进程里起整套 liusha：api + runner + 真实沙盒服务 + 统一假模型，
// 依赖真实的 PostgreSQL（internal/dbtest 的共享容器）与 Redis（进程内 miniredis）。
//
// 场景经真实的 HTTP API 驱动（登录、配模型、下发、等状态），模型侧的应答用 llmtest
// 的 Step 按角色给出；「发请求、等状态、查库」的小工具都在 Stack 上。场景在包内的
// *_integration_test.go。
package systest

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/app/api"
	"github.com/V3teran/liusha/internal/app/runner"
	"github.com/V3teran/liusha/internal/config"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/llmtest"
	"github.com/V3teran/liusha/internal/sandbox/sandboxtest"
	"github.com/V3teran/liusha/internal/sandbox/server"
)

// adminPassword 是这套栈的初始管理员密码（首装引导用它建 admin）。
const adminPassword = "systest-admin-pass" // #nosec G101 // 本测试进程独占的本地栈，密码随用例生灭

// Stack 是一套在测试进程里跑起来的 liusha。组件随测试结束停止（ctx 随 t 取消）。
type Stack struct {
	// Base 是 api 的地址（http://127.0.0.1:端口）。
	Base string
	// Model 是统一假模型：换脚本、断言调用次数都经它。
	Model *llmtest.Model
	// Pool 直连这套栈的 PostgreSQL（dbtest 的共享容器里本用例自己的库）。
	Pool *pgxpool.Pool

	client *http.Client // 登录之后的会话

	mu           sync.Mutex
	compErr      []error            // 组件提前退出的错误；断言时顺带报出来
	redis        string             // miniredis 地址（队列与 Stream 都在这套 Redis 上）
	cfg          config.AppConfig   // 这套栈的配置（重启 runner 复用）
	runnerCancel context.CancelFunc // 当前 runner 的取消函数
	runnerDone   chan struct{}      // 当前 runner 的退出信号
}

// ConfigMutator 是场景对这套栈配置的局部改写（如把恢复阈值调小、把攒批窗口调短）。
type ConfigMutator func(*config.AppConfig)

// Start 起整套组件并等到 api 可用。组件的 ctx 是 t.Context()：测试结束即按生产停机
// 顺序收尾（runner 排空在途、api 关 http server、沙盒最后停）。
func Start(t *testing.T, mutators ...ConfigMutator) *Stack {
	t.Helper()

	pool := dbtest.NewPgPool(t)
	mr := miniredis.RunT(t)
	model := llmtest.New()
	model.Server(t)

	// 一台真实沙盒：任务钉在它上面执行命令、落产物。Shell 按生产装配同一口径解析
	// （internal/app/sandbox 的 resolveShell 首分支）：PATH 中的 sh。
	shell, err := exec.LookPath("sh")
	require.NoError(t, err, "PATH 中应有 sh（沙盒执行命令用）")
	sbx := server.New(server.Config{Token: sandboxtest.Token, WorkspaceDir: t.TempDir(), Shell: shell})
	sbxHTTP := httptest.NewServer(sbx.Handler())
	t.Cleanup(func() { _ = sbx.Close() })
	t.Cleanup(sbxHTTP.Close)

	cfg := config.AppConfig{
		DataDir: t.TempDir(),
		API: config.APIConfig{
			ListenAddr:             freePort(t),
			CookieSecure:           false,
			ShutdownTimeoutSeconds: 5,
		},
		Admin:    config.AdminConfig{InitialPassword: adminPassword},
		Postgres: config.PostgresConfig{URL: pool.Config().ConnString(), MaxConns: 5, ConnectTimeoutSeconds: 10},
		Redis:    config.RedisConfig{URL: "redis://" + mr.Addr(), PoolSize: 5},
		LLM:      config.LLMConfig{EncryptionKey: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"},
		Runner: config.RunnerConfig{
			ListenAddr:                 freePort(t),
			Concurrency:                1,
			ActionParallelism:          1,
			VerificationParallelism:    1,
			MonitorIntervalSeconds:     3600, // 例行巡查不打扰冒烟；收尾复核照常发生
			RespondConcurrency:         1,
			AskWaitSeconds:             2,
			DrainTimeoutSeconds:        5,
			RunRecoveryIntervalSeconds: 5,
			RunRecoveryTimeoutSeconds:  120,
			RunRecoveryMaxAttempts:     2,
		},
		Runtime: config.RuntimeConfig{
			StepLLMTimeoutSeconds:  120,
			StepToolTimeoutSeconds: 30,
			ToolOutputWindowBytes:  65536,
		},
		Compaction: config.CompactionConfig{PlannerContextRatio: 0.5, ExecutorContextRatio: 0.5, EvaluatorContextRatio: 0.5, MonitorContextRatio: 0.5},
		Sandbox:    config.SandboxConfig{Token: sandboxtest.Token},
		Sandboxes:  map[string]string{"main": sbxHTTP.URL},
	}
	for _, m := range mutators {
		m(&cfg)
	}

	ctx := t.Context()
	st := &Stack{Model: model, Pool: pool, redis: mr.Addr(), cfg: cfg}
	go func() {
		if err := api.Run(ctx, cfg, "systest"); err != nil && ctx.Err() == nil {
			st.componentError(err)
		}
	}()
	st.Base = "http://" + cfg.API.ListenAddr
	st.waitAPI(t)
	st.StartRunner(t)
	return st
}

// StartRunner 起一份 runner（多副本场景再起一份、停机续跑场景重启时都用它），
// 复用本栈的配置——同一个 Postgres、Redis、沙盒池。
func (s *Stack) StartRunner(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	s.mu.Lock()
	s.runnerCancel = cancel
	s.runnerDone = done
	s.mu.Unlock()
	go func() {
		defer close(done)
		if err := runner.Run(ctx, s.cfg); err != nil && ctx.Err() == nil {
			s.componentError(err)
		}
	}()
}

// StopRunner 按生产停机顺序停掉当前 runner（排空在途，宽限 5 秒）并等它退出。
func (s *Stack) StopRunner(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	cancel, done := s.runnerCancel, s.runnerDone
	s.mu.Unlock()
	require.NotNil(t, cancel, "没有在跑的 runner")
	cancel()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("runner 停机 15 秒内没有退出（排空超时）")
	}
}

// RestartRunner 停掉当前 runner 再起一份（停机续跑场景用）。
func (s *Stack) RestartRunner(t *testing.T) {
	t.Helper()
	s.StopRunner(t)
	s.StartRunner(t)
}

func (s *Stack) componentError(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.compErr = append(s.compErr, err)
}

// failures 报告组件提前退出过的错误（没有则为空）。
func (s *Stack) failures() []error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]error(nil), s.compErr...)
}

// Login 用初始管理员登录，之后的 Do 都带着这份会话。
func (s *Stack) Login(t *testing.T) {
	t.Helper()
	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	s.client = &http.Client{Jar: jar}
	code, _ := s.Do(t, "POST", "/api/auth/login", map[string]any{"username": "admin", "password": adminPassword})
	require.Equal(t, 200, code, "首装引导建的 admin 应能登录")
}

// Do 发一个带会话的 JSON 请求，返回状态码与解码后的响应体。
func (s *Stack) Do(t *testing.T, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var rdr *strings.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		rdr = strings.NewReader(string(raw))
	} else {
		rdr = strings.NewReader("")
	}
	req, err := http.NewRequest(method, s.Base+path, rdr)
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// WaitTaskStatus 轮询任务状态直到终态（completed/aborted）或超时，返回最终状态。
// 不在这里失败：调用方先拿到现场（模型调用、脚本应答清单）再断言。
func (s *Stack) WaitTaskStatus(t *testing.T, id string, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		code, body := s.Do(t, "GET", "/api/tasks/"+id, nil)
		require.Equal(t, 200, code)
		status, _ := body["status"].(string)
		if status == "completed" || status == "aborted" {
			return status
		}
		if time.Now().After(deadline) {
			return status
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func (s *Stack) waitAPI(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	var lastErr error
	for {
		resp, err := http.Get(s.Base + "/healthz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == 200 {
				return
			}
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) {
			t.Fatalf("api 30 秒内没有就绪: %v；组件错误: %v", lastErr, s.failures())
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

// RedisAddr 暴露这套栈的 Redis 地址（代理捕获场景直接往 Stream 投快照）。
func (s *Stack) RedisAddr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.redis
}

// ConfigureRoles 给每个角色建一个假模型 provider 并配成单成员池（地址带角色后缀，
// llmtest 按它认出调用替谁发的）。缺省池故意不配：没覆盖到的角色 loudly 失败。
func (s *Stack) ConfigureRoles(t *testing.T, roles ...llm.CallRole) {
	t.Helper()
	for _, role := range roles {
		provider := fmt.Sprintf("fake-%s", role)
		code, body := s.Do(t, "POST", "/api/models/providers", map[string]any{
			"code": provider, "type": llm.ProviderTypeOpenAIChatCompletions,
			"base_url": s.Model.Server(t).URL + "/" + string(role), "default_model": "llmtest-model",
			"api_key": "llmtest-key", "context_window": 200000, "max_tokens": 4096,
			"supports_tools": true, "enabled": true, "display_name": "系统测试假模型·" + string(role),
		})
		require.Equal(t, 200, code, "建 provider %s: %v", role, body)
		code, body = s.Do(t, "PUT", "/api/models/pools/"+string(role), map[string]any{
			"members": []map[string]any{{"provider_code": provider, "tier": 1}},
		})
		require.Equal(t, 200, code, "配 %s 模型池: %v", role, body)
	}
}

// Dispatch 下发一批任务，返回（批次编号，首个任务编号）。
func (s *Stack) Dispatch(t *testing.T, title string, briefs ...string) (string, string) {
	t.Helper()
	code, body := s.Do(t, "POST", "/api/tasks", map[string]any{
		"title": title, "briefs": briefs,
	})
	require.Equal(t, 201, code, "下发任务: %v", body)
	assignmentID, _ := body["assignment_id"].(string)
	require.NotEmpty(t, assignmentID, "响应应带批次编号: %v", body)
	var id string
	require.NoError(t, s.Pool.QueryRow(t.Context(),
		`SELECT id FROM task WHERE assignment_id=$1`, assignmentID).Scan(&id), "任务已随批次建出")
	return assignmentID, id
}
