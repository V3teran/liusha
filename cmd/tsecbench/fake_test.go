package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// fakeStack 用一个 httptest 服务端同时扮演 TSecBench 答题 API 与 liusha API，
// 记录双方收到的调用，供求解流程测试断言。
type fakeStack struct {
	t   *testing.T
	srv *httptest.Server

	mu sync.Mutex
	// TSecBench 侧
	flags      map[string][]string // unique_code → 正确 flag 列表
	correct    map[string]map[string]bool
	starts     []string
	closes     []string
	submits    []string
	submitErr  func(flag string) (int, string) // 非 nil 且返回非 0 状态时以该业务错误响应
	startErr   func(call int) (int, string)    // 非 nil 且返回非 0 状态时以该业务错误响应（call 从 1 计）
	startHook  func(call int)                  // 非 nil 时每次 start 前调用（call 从 1 计），用于改变就绪状态
	containers []string
	challenges []challenge // 列题应答；空 = 没有题
	// liusha 侧
	goals      []string
	controls   []string
	nodesFn    func(call int) []graphNode
	statusFn   func(call int) string
	usageFn    func(call int) int
	nodeCall   int
	statusCall int
	usageCall  int
	logins     int
	// 托管模式：模型接入
	diag           diagnosis // 实测的应答（步骤、画像、建议都为空时按打通处理）
	diagStatus     int       // 非 0 时以该状态码拒绝实测
	diagFailures   int       // 头几次实测按「网关限流」应答，之后按 diag
	providers      map[string]providerBody
	pools          map[string][]poolMember
	diagnoses      []providerBody
	savedProviders []providerBody
	setPools       []string
	clearedPools   []string
	// 托管模式：开场清场
	activeTasks     []string       // 列进行中的任务时交回的编号
	taskListStatus  int            // 非 0 时列任务以该状态码失败
	taskListQueries []string       // 列任务请求的查询串
	controlStatus   map[string]int // 任务编号 → 控制指令的应答状态码（未登记 = 成功）
}

func newFakeStack(t *testing.T) *fakeStack {
	t.Helper()
	f := &fakeStack{
		t:          t,
		flags:      map[string][]string{},
		correct:    map[string]map[string]bool{},
		containers: []string{"10.0.1.2:8080"},
		nodesFn:    func(int) []graphNode { return nil },
		statusFn:   func(int) string { return "active" },
		usageFn:    func(call int) int { return call }, // 默认持续有活动
		providers:  map[string]providerBody{},
		pools:      map[string][]poolMember{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	mux.HandleFunc("GET /openapi/v1/challenges", f.handleChallenges)
	mux.HandleFunc("POST /openapi/v1/challenges/start", f.handleStart)
	mux.HandleFunc("POST /openapi/v1/challenges/submit", f.handleSubmit)
	mux.HandleFunc("POST /openapi/v1/challenges/close", f.handleClose)
	mux.HandleFunc("POST /api/auth/login", f.handleLogin)
	mux.HandleFunc("POST /api/tasks", f.handleCreateTask)
	mux.HandleFunc("GET /api/tasks", f.handleListTasks)
	mux.HandleFunc("GET /api/tasks/{id}", f.handleStatus)
	mux.HandleFunc("GET /api/tasks/{id}/usage", f.handleUsage)
	mux.HandleFunc("GET /api/tasks/{id}/exploration/graph", f.handleGraph)
	mux.HandleFunc("POST /api/tasks/{id}/control", f.handleControl)
	mux.HandleFunc("POST /api/models/providers/diagnose", f.handleDiagnose)
	mux.HandleFunc("GET /api/models/providers/{code}", f.handleGetProvider)
	mux.HandleFunc("POST /api/models/providers", f.handleCreateProvider)
	mux.HandleFunc("PUT /api/models/providers/{code}", f.handleUpdateProvider)
	mux.HandleFunc("GET /api/models/pools", f.handleListPools)
	mux.HandleFunc("PUT /api/models/pools/{role}", f.handleSetPool)
	mux.HandleFunc("DELETE /api/models/pools/{role}", f.handleClearPool)
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeBenchErr(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]any{"code": code, "message": code, "detail": map[string]any{}})
}

func (f *fakeStack) handleStart(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	code := r.URL.Query().Get("unique_code")
	f.starts = append(f.starts, code)
	if f.startHook != nil {
		f.startHook(len(f.starts))
	}
	if f.startErr != nil {
		if status, ecode := f.startErr(len(f.starts)); status != 0 {
			writeBenchErr(w, status, ecode)
			return
		}
	}
	writeJSON(w, http.StatusOK, startResp{UniqueCode: code, ContainerAddr: f.containers})
}

func (f *fakeStack) handleClose(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	code := r.URL.Query().Get("unique_code")
	f.closes = append(f.closes, code)
	writeJSON(w, http.StatusOK, closeResp{UniqueCode: code, Closed: true})
}

func (f *fakeStack) handleSubmit(w http.ResponseWriter, r *http.Request) {
	var body struct {
		UniqueCode string `json:"unique_code"`
		Flag       string `json:"flag"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeBenchErr(w, http.StatusUnprocessableEntity, "bad_body")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.submits = append(f.submits, body.Flag)
	if f.submitErr != nil {
		if status, code := f.submitErr(body.Flag); status != 0 {
			writeBenchErr(w, status, code)
			return
		}
	}
	got := f.correct[body.UniqueCode]
	if got == nil {
		got = map[string]bool{}
		f.correct[body.UniqueCode] = got
	}
	if got[body.Flag] {
		writeBenchErr(w, http.StatusConflict, codeDuplicate)
		return
	}
	want := f.flags[body.UniqueCode]
	ok := false
	for _, fl := range want {
		if fl == body.Flag {
			ok = true
		}
	}
	if ok {
		got[body.Flag] = true
	}
	writeJSON(w, http.StatusOK, submitResp{
		Correct: ok, Awarded: map[bool]int{true: 10}[ok], CumulativeScore: 10 * len(got),
		CorrectFlagCount: len(got), TotalFlagCount: len(want),
	})
}

func (f *fakeStack) handleLogin(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.logins++
	f.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: liushaSessionCookie, Value: "sess"})
	writeJSON(w, http.StatusOK, map[string]any{})
}

// requireSession 校验 liusha 请求带上了登录下发的会话 Cookie。
func (f *fakeStack) requireSession(w http.ResponseWriter, r *http.Request) bool {
	if ck, err := r.Cookie(liushaSessionCookie); err != nil || ck.Value != "sess" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "未登录"})
		return false
	}
	return true
}

func (f *fakeStack) handleCreateTask(w http.ResponseWriter, r *http.Request) {
	if !f.requireSession(w, r) {
		return
	}
	var body struct {
		Briefs []string `json:"briefs"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	// 与真实端点同一契约（httpapi.normalizeBriefs）：brief 按行拆、每行一个任务。
	// fake 若不拆，多行 goal 被拆成多个任务的缺陷就测不出来。
	var lines []string
	for _, b := range body.Briefs {
		for _, line := range strings.Split(b, "\n") {
			if line = strings.TrimSpace(line); line != "" {
				lines = append(lines, line)
			}
		}
	}
	tasks := make([]map[string]string, 0, len(lines))
	f.mu.Lock()
	for i, line := range lines {
		f.goals = append(f.goals, line)
		tasks = append(tasks, map[string]string{"task_id": fmt.Sprintf("t-%d", i+1)})
	}
	f.mu.Unlock()
	writeJSON(w, http.StatusCreated, map[string]any{"tasks": tasks})
}

func (f *fakeStack) handleStatus(w http.ResponseWriter, r *http.Request) {
	if !f.requireSession(w, r) {
		return
	}
	f.mu.Lock()
	f.statusCall++
	st := f.statusFn(f.statusCall)
	f.mu.Unlock()
	writeJSON(w, http.StatusOK, taskStatusResp{Status: st})
}

func (f *fakeStack) handleUsage(w http.ResponseWriter, r *http.Request) {
	if !f.requireSession(w, r) {
		return
	}
	f.mu.Lock()
	f.usageCall++
	n := f.usageFn(f.usageCall)
	f.mu.Unlock()
	writeJSON(w, http.StatusOK, usageResp{LLMInvocationCount: n})
}

func (f *fakeStack) handleGraph(w http.ResponseWriter, r *http.Request) {
	if !f.requireSession(w, r) {
		return
	}
	f.mu.Lock()
	f.nodeCall++
	nodes := f.nodesFn(f.nodeCall)
	f.mu.Unlock()
	writeJSON(w, http.StatusOK, graphResp{Nodes: nodes})
}

func (f *fakeStack) handleControl(w http.ResponseWriter, r *http.Request) {
	if !f.requireSession(w, r) {
		return
	}
	raw, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.controls = append(f.controls, r.PathValue("id")+":"+strings.TrimSpace(string(raw)))
	status := f.controlStatus[r.PathValue("id")]
	f.mu.Unlock()
	if status != 0 {
		writeJSON(w, status, map[string]string{"error": "控制指令被拒绝"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

// handleListTasks 是 GET /api/tasks：按真实端点的形状交回任务摘要行。
func (f *fakeStack) handleListTasks(w http.ResponseWriter, r *http.Request) {
	if !f.requireSession(w, r) {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.taskListQueries = append(f.taskListQueries, r.URL.RawQuery)
	if f.taskListStatus != 0 {
		writeJSON(w, f.taskListStatus, map[string]string{"error": "列任务失败"})
		return
	}
	items := make([]map[string]string, 0, len(f.activeTasks))
	for _, id := range f.activeTasks {
		items = append(items, map[string]string{"id": id, "status": "active"})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items), "page": 1, "size": activeTaskPageSize})
}

// taskListCalls 交出列任务请求的查询串。
func (f *fakeStack) taskListCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.taskListQueries...)
}

// handleChallenges 是 GET /openapi/v1/challenges：列题（托管模式的整轮流程从它开始）。
func (f *fakeStack) handleChallenges(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	writeJSON(w, http.StatusOK, f.challenges)
}

// ===== 模型接入（与 liusha 的 /api/models 同一组契约）=====

func (f *fakeStack) handleDiagnose(w http.ResponseWriter, r *http.Request) {
	if !f.requireSession(w, r) {
		return
	}
	var body providerBody
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.diagnoses = append(f.diagnoses, body)
	if f.diagStatus != 0 {
		writeJSON(w, f.diagStatus, map[string]string{"error": "实测被拒绝"})
		return
	}
	if f.diagFailures > 0 {
		f.diagFailures--
		writeJSON(w, http.StatusOK, diagnosis{Steps: []diagnosisStep{
			{Key: "endpoint", Status: "ok"},
			{Key: "auth", Status: "ok"},
			{Key: "model", Status: "fail", Detail: "触发限流或额度不足（429）"},
			{Key: "tools", Status: "skip"},
		}})
		return
	}
	d := f.diag
	if d.Steps == nil && d.Profile == nil && d.Suggestion == nil {
		// 没特意布置：按「打通、协商出 bearer 与 max_tokens、支持工具调用」应答。
		tools := true
		d = diagnosis{
			OK:      true,
			BaseURL: body.BaseURL,
			Profile: &diagnosisProfile{AuthScheme: "bearer", OutputLimitParam: "max_tokens", SupportsTools: &tools},
			Steps: []diagnosisStep{
				{Key: "endpoint", Status: "ok"}, {Key: "auth", Status: "ok"},
				{Key: "model", Status: "ok"}, {Key: "tools", Status: "ok"},
			},
		}
	}
	writeJSON(w, http.StatusOK, d)
}

func (f *fakeStack) handleGetProvider(w http.ResponseWriter, r *http.Request) {
	if !f.requireSession(w, r) {
		return
	}
	f.mu.Lock()
	_, ok := f.providers[r.PathValue("code")]
	f.mu.Unlock()
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "资源不存在"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"provider": map[string]any{"code": r.PathValue("code")}})
}

func (f *fakeStack) handleCreateProvider(w http.ResponseWriter, r *http.Request) {
	if !f.requireSession(w, r) {
		return
	}
	var body providerBody
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	defer f.mu.Unlock()
	if body.Code == "" || f.providers[body.Code].Code != "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "标识已存在"})
		return
	}
	f.providers[body.Code] = body
	f.savedProviders = append(f.savedProviders, body)
	writeJSON(w, http.StatusOK, map[string]any{"provider": map[string]any{"code": body.Code}})
}

// handleUpdateProvider 与真实端点一致：只改已存在的那一行，不借 PUT 新建。
func (f *fakeStack) handleUpdateProvider(w http.ResponseWriter, r *http.Request) {
	if !f.requireSession(w, r) {
		return
	}
	var body providerBody
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	defer f.mu.Unlock()
	code := r.PathValue("code")
	if f.providers[code].Code == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "资源不存在"})
		return
	}
	body.Code = code
	f.providers[code] = body
	f.savedProviders = append(f.savedProviders, body)
	writeJSON(w, http.StatusOK, map[string]any{"provider": map[string]any{"code": code}})
}

func (f *fakeStack) handleListPools(w http.ResponseWriter, r *http.Request) {
	if !f.requireSession(w, r) {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := poolsResp{}
	for _, role := range []string{"planner", "executor", "evaluator", "monitor", "compaction", "distill", "assistant", defaultPoolRole} {
		out.Pools = append(out.Pools, pool{Role: role, Members: f.pools[role]})
	}
	writeJSON(w, http.StatusOK, out)
}

func (f *fakeStack) handleSetPool(w http.ResponseWriter, r *http.Request) {
	if !f.requireSession(w, r) {
		return
	}
	var body struct {
		Members []poolMember `json:"members"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	defer f.mu.Unlock()
	role := r.PathValue("role")
	f.pools[role] = body.Members
	f.setPools = append(f.setPools, role)
	writeJSON(w, http.StatusOK, map[string]any{"pool": pool{Role: role, Members: body.Members}})
}

func (f *fakeStack) handleClearPool(w http.ResponseWriter, r *http.Request) {
	if !f.requireSession(w, r) {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	role := r.PathValue("role")
	delete(f.pools, role)
	f.clearedPools = append(f.clearedPools, role)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// modelCalls 交出模型接入这一段的调用记录。
func (f *fakeStack) modelCalls() (diagnoses, saved []providerBody, set, cleared []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := func(s []providerBody) []providerBody { return append([]providerBody(nil), s...) }
	cp2 := func(s []string) []string { return append([]string(nil), s...) }
	return cp(f.diagnoses), cp(f.savedProviders), cp2(f.setPools), cp2(f.clearedPools)
}

// poolOf 读回某个角色当前的模型池成员。
func (f *fakeStack) poolOf(role string) []poolMember {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]poolMember(nil), f.pools[role]...)
}

// newSolver 构造指向假服务端的求解器；轮询间隔压到毫秒级让测试快速收敛。
func (f *fakeStack) newSolver() *solver {
	f.t.Helper()
	lc, err := loginLiusha(f.t.Context(), f.srv.URL, "admin", "pw", nil)
	if err != nil {
		f.t.Fatalf("登录假 liusha: %v", err)
	}
	ex, err := newFlagExtractor("")
	if err != nil {
		f.t.Fatalf("构造提取器: %v", err)
	}
	return &solver{
		bench:            newBenchClient(f.srv.URL, "tok", nil),
		liusha:           lc,
		extractor:        ex,
		logger:           zerolog.Nop(),
		pollInterval:     time.Millisecond,
		deadlineStandard: 5 * time.Second, deadlineExtended: 5 * time.Second, deadlineDeep: 5 * time.Second,
		convergeWait: 5 * time.Millisecond,
		convergePoll: time.Millisecond,
	}
}

func (f *fakeStack) snapshot() (starts, closes, submits, controls, goals []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := func(s []string) []string { return append([]string(nil), s...) }
	return cp(f.starts), cp(f.closes), cp(f.submits), cp(f.controls), cp(f.goals)
}
