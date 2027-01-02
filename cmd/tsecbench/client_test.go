package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

func serve(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

// shrinkLoginRetry 把登录重试的间隔压到毫秒级：测试不真的等。
func shrinkLoginRetry(t *testing.T) {
	t.Helper()
	old := loginRetryWait
	loginRetryWait = time.Millisecond
	t.Cleanup(func() { loginRetryWait = old })
}

// TestLoginLiusha_Failures 验证登录的失败分支都报错：密码错误（401，不重试）、200 但无会话
// Cookie（不重试）。
func TestLoginLiusha_Failures(t *testing.T) {
	shrinkLoginRetry(t)
	cases := map[string]http.HandlerFunc{
		"密码错误": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusUnauthorized) },
		"无 Cookie": func(w http.ResponseWriter, r *http.Request) {
			http.SetCookie(w, &http.Cookie{Name: "other", Value: "x"})
		},
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			calls := 0
			url := serve(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				h(w, r)
			})
			if _, err := loginLiusha(t.Context(), url, "admin", "pw", nil); err == nil {
				t.Fatal("期望登录失败")
			}
			if calls != 1 {
				t.Fatalf("账号密码不符与无 Cookie 不该重试，实际请求 %d 次", calls)
			}
		})
	}
}

// TestLoginLiusha_RetriesTransientFailures 验证 liusha 暂时不可用（连不上、5xx）时隔一会儿再
// 试：一场评测跑几小时，开场一次抖动不该让整场作废；限流（429）不重试。
func TestLoginLiusha_RetriesTransientFailures(t *testing.T) {
	shrinkLoginRetry(t)
	for name, tc := range map[string]struct {
		failStatus int
		wantCalls  int
	}{
		"服务端 503": {http.StatusServiceUnavailable, loginAttempts},
		"限流 429":  {http.StatusTooManyRequests, 1},
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			url := serve(t, func(w http.ResponseWriter, _ *http.Request) {
				calls++
				w.WriteHeader(tc.failStatus)
			})
			if _, err := loginLiusha(t.Context(), url, "admin", "pw", nil); err == nil {
				t.Fatal("期望登录失败")
			}
			if calls != tc.wantCalls {
				t.Fatalf("请求 %d 次，应为 %d 次", calls, tc.wantCalls)
			}
		})
	}

	t.Run("连接中断后恢复", func(t *testing.T) {
		calls := 0
		url := serve(t, func(w http.ResponseWriter, _ *http.Request) {
			calls++
			if calls == 1 {
				dropConn(w)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: liushaSessionCookie, Value: "sess"})
			writeJSON(w, http.StatusOK, map[string]any{})
		})
		c, err := loginLiusha(t.Context(), url, "admin", "pw", nil)
		if err != nil || c == nil {
			t.Fatalf("第二次应登录成功：%v", err)
		}
		if calls != 2 {
			t.Fatalf("请求 %d 次，应为 2 次", calls)
		}
	})

	t.Run("一直连不上", func(t *testing.T) {
		if _, err := loginLiusha(t.Context(), "http://127.0.0.1:1", "a", "b", nil); err == nil {
			t.Fatal("期望连接失败")
		}
	})
}

// TestLiushaClient_CreateTaskErrors 验证建任务的失败分支：非 2xx 带上后端原因、未返回 task_id、
// 响应不是 JSON。
func TestLiushaClient_CreateTaskErrors(t *testing.T) {
	cases := []struct {
		name, body, wantSub string
		status              int
	}{
		{"后端拒绝", `{"error":"LLM 未配置"}`, "LLM 未配置", http.StatusBadRequest},
		{"无 task_id", `{"tasks":[]}`, "task_id", http.StatusCreated},
		{"非 JSON", `<html>`, "解析", http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			url := serve(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			c := &liushaClient{base: url, session: &http.Cookie{Name: liushaSessionCookie, Value: "s"}, client: http.DefaultClient}
			_, err := c.createTask(t.Context(), "t", "brief")
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("err=%v，期望包含 %q", err, tc.wantSub)
			}
		})
	}
}

// TestLiushaClient_CreateTaskRejectsSplit 验证一个 brief 建出多个任务时（brief 含换行被按行拆）
// 报错，并把建出的任务全部终止——否则未被跟踪的任务会在后台持续消耗 LLM 额度。
func TestLiushaClient_CreateTaskRejectsSplit(t *testing.T) {
	var stopped []string
	url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/tasks":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"tasks":[{"task_id":"a"},{"task_id":"b"}]}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/control"):
			stopped = append(stopped, strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/tasks/"), "/control"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	c := &liushaClient{base: url, session: &http.Cookie{Name: liushaSessionCookie, Value: "s"}, client: http.DefaultClient}
	_, err := c.createTask(t.Context(), "t", "brief")
	if err == nil || !strings.Contains(err.Error(), "2 个任务") {
		t.Fatalf("err=%v，期望报告建出了 2 个任务", err)
	}
	if !slices.Equal(stopped, []string{"a", "b"}) {
		t.Fatalf("应停止全部建出的任务，实际停止 %v", stopped)
	}
}

// TestLiushaClient_FindingsPaginatesDedupesAndSorts 验证读漏洞台账：翻页取全、按顺序号去重
// （接口按创建时间倒序分页，翻页期间新写入的行会把后面的行挤到下一页）、最后按顺序号升序。
func TestLiushaClient_FindingsPaginatesDedupesAndSorts(t *testing.T) {
	const total = findingPageSize + 40
	var pages []string
	url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("task") != "task-1" || q.Get("size") != strconv.Itoa(findingPageSize) {
			t.Errorf("查询串不对：%s", r.URL.RawQuery)
		}
		page, _ := strconv.Atoi(q.Get("page"))
		pages = append(pages, q.Get("page"))
		// 倒序分页：第一页是序号最大的 200 条；第二页多带一条第一页末尾的行（翻页期间被
		// 新写入的行挤动）。
		lo, hi := total-(page-1)*findingPageSize, total-page*findingPageSize
		lo, hi = max(lo, 1), max(hi, 1)
		var rows []findingRow
		for seq := lo; seq >= hi; seq-- {
			rows = append(rows, findingRow{Seq: int64(seq), Class: findingClassFlag, Summary: "s"})
		}
		if page == 2 {
			rows = append(rows, findingRow{Seq: int64(lo + 1), Class: findingClassFlag, Summary: "s"})
		}
		writeJSON(w, http.StatusOK, map[string]any{"total": total, "page": page, "size": findingPageSize, "findings": rows})
	})
	c := &liushaClient{base: url, session: &http.Cookie{Name: liushaSessionCookie, Value: "s"}, client: http.DefaultClient}
	rows, err := c.findings(t.Context(), "task-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != total {
		t.Fatalf("取回 %d 行，应为 %d 行（去重后）", len(rows), total)
	}
	for i, r := range rows {
		if r.Seq != int64(i+1) {
			t.Fatalf("第 %d 行 seq=%d，应按顺序号升序", i, r.Seq)
		}
	}
	if !slices.Equal(pages, []string{"1", "2"}) {
		t.Fatalf("应翻两页，实际 %v", pages)
	}
}

// TestLiushaClient_ReqWithinHonorsTimeout 验证每次调用自带时限：时限到即失败，且不取消父上下文。
func TestLiushaClient_ReqWithinHonorsTimeout(t *testing.T) {
	url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	c := &liushaClient{base: url, session: &http.Cookie{Name: liushaSessionCookie, Value: "s"}, client: http.DefaultClient}
	start := time.Now()
	err := c.reqWithin(t.Context(), 30*time.Millisecond, http.MethodGet, "/api/tasks/x", nil, nil)
	if err == nil {
		t.Fatal("到时限应失败")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("时限没生效，耗时 %s", d)
	}
	if t.Context().Err() != nil {
		t.Fatal("调用时限不应取消父上下文")
	}
	var re *requestError
	if !errors.As(err, &re) {
		t.Fatalf("到时限是请求没拿到完整响应，err=%v", err)
	}
}

// TestLiushaDiagnoseTimeoutExceedsServerBudget liusha 侧一次测试连接的预算是 90 秒（要协商地址与
// 鉴权方式，再发对话与工具调用两次请求）；适配器的时限必须比它长，否则必然客户端先超时。
func TestLiushaDiagnoseTimeoutExceedsServerBudget(t *testing.T) {
	if liushaDiagnoseTimeout <= 90*time.Second {
		t.Fatalf("模型实测的客户端时限 %s 不应短于服务端的 90 秒预算", liushaDiagnoseTimeout)
	}
}

// TestBenchClient_NonBusinessError 验证非统一错误体的非 2xx（如网关 HTML、422）返回带状态码的
// 裸状态错误。
func TestBenchClient_NonBusinessError(t *testing.T) {
	url := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("<html>bad gateway</html>"))
	})
	_, err := newBenchClient(url, "tok", nil).listChallenges(t.Context())
	if err == nil || !strings.Contains(err.Error(), "HTTP 502") {
		t.Fatalf("err=%v", err)
	}
	var be *benchError
	if errors.As(err, &be) {
		t.Fatalf("不应解析为业务错误：%v", be)
	}
	if !hasStatus(err, http.StatusBadGateway) {
		t.Fatalf("应带状态码：%v", err)
	}
}

// TestBenchClient_ListChallenges 验证列题响应被解码。
func TestBenchClient_ListChallenges(t *testing.T) {
	url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/openapi/v1/challenges" {
			t.Errorf("path=%s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`[{"unique_code":"web_01","difficulty":"easy","flag_count":1,"container_status":"stopped"}]`))
	})
	chs, err := newBenchClient(url+"/", "tok", nil).listChallenges(t.Context())
	if err != nil || len(chs) != 1 || chs[0].UniqueCode != "web_01" || chs[0].FlagCount != 1 {
		t.Fatalf("chs=%+v err=%v", chs, err)
	}
}

// TestBenchError_Retriable 验证可重试错误码的判定。
func TestBenchError_Retriable(t *testing.T) {
	for code, want := range map[string]bool{
		codeResourceUnavailable: true, codeInternalError: true, codeDuplicate: false, codeTaskNotFound: false,
	} {
		if got := (&benchError{Code: code}).retriable(); got != want {
			t.Errorf("%s retriable=%v, want %v", code, got, want)
		}
	}
	if !strings.Contains((&benchError{HTTPStatus: 503, Code: "x", Message: "m"}).Error(), "503") {
		t.Error("Error() 应带 HTTP 状态码")
	}
}

// TestVPNPrecheck 验证 VPN 预检只在 200 且 status=ok 时通过。
func TestVPNPrecheck(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		wantOK bool
	}{
		{"连通", http.StatusOK, `{"client_ip":"10.8.0.2","status":"ok"}`, true},
		{"状态异常", http.StatusOK, `{"status":"down"}`, false},
		{"非 200", http.StatusForbidden, `{"status":"ok"}`, false},
		{"非 JSON（不是靶场网关）", http.StatusOK, `<html>`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			url := serve(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			err := vpnPrecheck(t.Context(), http.DefaultClient, url)
			if (err == nil) != tc.wantOK {
				t.Fatalf("err=%v, wantOK=%v", err, tc.wantOK)
			}
		})
	}
	if err := vpnPrecheck(t.Context(), &http.Client{Timeout: time.Second}, "http://127.0.0.1:1"); err == nil {
		t.Fatal("不可达时应失败")
	}
}

// TestReleaseLeftovers 验证释放上一轮遗留的靶场：容器不在 stopped 的题（启动中、已就绪、停止中）
// 都要关；已经是 stopped 的不动。关闭失败（503）会重试到成功。
func TestReleaseLeftovers(t *testing.T) {
	f := newFakeStack(t)
	for _, code := range []string{"a", "b", "c", "d", "e"} {
		f.add(code, "flag{x}")
	}
	f.mutate("a", func(c *fakeChallenge) { c.status = statusAvailable })
	f.mutate("c", func(c *fakeChallenge) { c.status = statusPending })
	f.mutate("d", func(c *fakeChallenge) { c.status = statusStopPending })
	f.mutate("e", func(c *fakeChallenge) { c.status = statusAvailable })
	f.fault = func(op string, call int) (int, string) {
		if op == "close" && call == 2 {
			return http.StatusServiceUnavailable, codeResourceUnavailable
		}
		return 0, ""
	}
	s := f.newSolver()
	if err := releaseLeftovers(t.Context(), s, zerolog.Nop(), f.views()); err != nil {
		t.Fatalf("releaseLeftovers: %v", err)
	}
	if _, closes, _, _, _ := f.snapshot(); !slices.Equal(closes, []string{"a", "c", "c", "d", "e"}) {
		t.Fatalf("closes=%v", closes)
	}
}

// TestReleaseLeftovers_FatalStops 验证 token 失效 / 任务结束时释放遗留靶场立即终止整场。
func TestReleaseLeftovers_FatalStops(t *testing.T) {
	f := newFakeStack(t)
	f.add("a", "flag{x}")
	f.mutate("a", func(c *fakeChallenge) { c.status = statusAvailable })
	f.badToken = true
	err := releaseLeftovers(t.Context(), f.newSolver(), zerolog.Nop(), f.views())
	if !isFatal(err) {
		t.Fatalf("err=%v", err)
	}
}

// TestLoadConfig 验证必填项校验、缺省值与并发上限钳制。
func TestLoadConfig(t *testing.T) {
	set := func(t *testing.T, kv map[string]string) {
		t.Helper()
		for _, k := range []string{"BENCHMARK_BASE_URL", "BENCHMARK_TOKEN", "LIUSHA_TSB_PASS",
			"LIUSHA_ADMIN_INITIAL_PASSWORD", "LIUSHA_TSB_CONCURRENCY", "LIUSHA_TSB_POLL_SECONDS"} {
			t.Setenv(k, kv[k])
		}
	}
	full := map[string]string{"BENCHMARK_BASE_URL": "https://b", "BENCHMARK_TOKEN": "tok", "LIUSHA_ADMIN_INITIAL_PASSWORD": "pw"}

	for _, missing := range []string{"BENCHMARK_BASE_URL", "BENCHMARK_TOKEN", "LIUSHA_ADMIN_INITIAL_PASSWORD"} {
		t.Run("缺 "+missing, func(t *testing.T) {
			kv := map[string]string{}
			for k, v := range full {
				if k != missing {
					kv[k] = v
				}
			}
			set(t, kv)
			if _, err := loadConfig(); err == nil {
				t.Fatalf("缺 %s 应报错", missing)
			}
		})
	}

	t.Run("缺省值", func(t *testing.T) {
		set(t, full)
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.concurrency != 3 || cfg.liushaBase != "http://127.0.0.1:8580" || cfg.liushaPass != "pw" ||
			cfg.pollInterval != 20*time.Second || cfg.probeURL != defaultProbeURL {
			t.Fatalf("cfg=%+v", cfg)
		}
	})

	for in, want := range map[string]int{"9": 3, "0": 1, "2": 2, "abc": 3} {
		t.Run("并发 "+in, func(t *testing.T) {
			kv := map[string]string{"LIUSHA_TSB_CONCURRENCY": in}
			for k, v := range full {
				kv[k] = v
			}
			set(t, kv)
			cfg, err := loadConfig()
			if err != nil || cfg.concurrency != want {
				t.Fatalf("concurrency=%d, want %d (err=%v)", cfg.concurrency, want, err)
			}
		})
	}
}

// TestLiushaClient_CreateTaskUsesCTFScenario 验证跑分任务以 ctf 场景下发（flag 回报规约在场景里）。
func TestLiushaClient_CreateTaskUsesCTFScenario(t *testing.T) {
	var got map[string]any
	url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"tasks":[{"task_id":"a"}]}`))
	})
	c := &liushaClient{base: url, session: &http.Cookie{Name: liushaSessionCookie, Value: "s"}, client: http.DefaultClient}
	if _, err := c.createTask(t.Context(), "t", "brief"); err != nil {
		t.Fatal(err)
	}
	if got["scenario"] != "ctf" {
		t.Fatalf("应以 ctf 场景下发，请求体 %v", got)
	}
}
