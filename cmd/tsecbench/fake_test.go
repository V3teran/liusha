package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// fakeChallenge 是平台替身里一道题的状态。
type fakeChallenge struct {
	challenge
	flags   []string
	correct map[string]bool
	status  string
	addr    []string
	// pendingStarts 是还要几次 start 才就绪（模拟容器停在 pending）。
	pendingStarts int
	// stopLeft 是还要几次列题才从停止中落定（文档没规定，默认下一次列题落定）。
	stopLeft int
	points   int // 每个 flag 的分值
}

// fakeStack 用一个 httptest 服务端同时扮演 TSecBench 答题 API 与 liusha API，记录双方收到的
// 调用，供求解流程测试断言。
//
// 平台侧按文档实现状态机：同时活跃的题数有上限（超限 start 回 invalid_state）、启停幂等、
// 停止中的题在列题时落定、重复提交正确 flag 回 duplicate、任务结束后所有接口回 invalid_state、
// 令牌无效回 task_not_found。文档没有规定的两处替身按保守假设实现并在测试里注明：
// stop_pending 仍占活跃名额；start 对 pending / stop_pending 的题回 200 但不给地址。
//
// liusha 侧按真实端点的形状应答（建任务按行拆 brief、列任务可按名称搜、漏洞台账按顺序号
// 倒序分页），并留出故障注入点。
type fakeStack struct {
	t   *testing.T
	srv *httptest.Server

	mu sync.Mutex

	// ===== TSecBench 侧 =====
	maxActive    int // 同时活跃的题数上限（文档：3）
	ch           map[string]*fakeChallenge
	order        []string // 列题顺序
	badToken     bool     // 令牌无效：所有接口回 task_not_found
	ended        bool     // 跑分任务已结束：所有接口回 invalid_state
	endedMessage string   // 任务结束时平台给的 message（措辞任意）
	addrs        []string // 新靶场的地址
	startMessage string   // 活跃题达上限时 start 的 message（措辞任意）
	startNoAddr  bool     // start 成功但响应里不带地址
	stopSettle   int      // 关闭后还要几次列题才落定（0 = 一次）
	hideComplete bool     // 列题不报告通关（提交响应说全部答对、列题迟迟不记）
	lists        int
	starts       int
	closes       int
	submits      int
	startLog     []string
	closeLog     []string
	submitLog    []string
	// fault 让某类调用第 call 次以给定的（状态码, 业务码）失败；业务码为空时回不带错误体的裸
	// 状态（网关错误页）；(0, "") 照常。
	fault func(op string, call int) (int, string)
	// drop 让某类调用第 call 次「效果照做、响应掐断」：模拟超时或连接中断——服务端已经处理，
	// 客户端没拿到结果。
	drop func(op string, call int) bool
	// hang 让某类调用第 call 次挂住不响应（直到客户端放弃）。
	hang func(op string, call int) bool
	// garbage 让某类调用第 call 次回 200、响应体却不是约定的 JSON（效果不落）：结果未知。
	garbage        func(op string, call int) bool
	closeEmptyBody bool // close 回 200 但没有响应体
	closeRefuses   int  // 头几次 close 回 200、closed=false（平台明说没关掉），靶场状态不变
	// trace 记录两侧关键动作的先后（"start:web_01"、"close:web_01"、"submit:flag{abc}"、"task"、
	// "control:t-1:stop"），供测试断言次序。在替身的锁内调用，钩子里不要再调替身的方法。
	trace func(event string)

	// ===== liusha 侧 =====
	goals               []string
	controls            []string
	controlStatus       map[string]int    // 任务编号 → 控制指令的应答状态码（未登记 = 成功）
	controlFailures     map[string]int    // 任务编号 → 控制指令还要失败几次（500）
	created             map[string]string // 建出的任务：编号 → 批次名称
	stopped             map[string]bool   // 已被停掉的任务
	taskEnded           map[string]bool   // 已自然结束的任务（列任务时不列）
	createDrop          bool              // 建任务「效果照做、响应掐断」
	createFailures      int               // 头几次建任务直接失败（没建出来），状态码取 createFailureStatus
	createFailureStatus int               // 0 = 503
	nextTaskID          int
	findingsFn          func(taskID string, call int) []findingRow
	findingsStatus      func(call int) int // 非 nil 且返回非 0 时台账读取以该状态码失败
	findingsCall        int
	statusFn            func(taskID string, call int) taskStatusResp
	statusCall          int
	// runFn 定制存活 run 的应答；nil 时按任务状态推导：任务在跑就有一轮活着的 run、心跳持续
	// 续约，被停掉或已结束之后 run 落定（与真实端点同一形状：只有 pending / running 才算存活）。
	runFn   func(taskID string, call int) *runInfo
	runCall int
	logins  int
	// 托管模式：开场清场
	activeTasks      []string // 上一轮遗留的进行中任务
	activeTitles     map[string]string
	taskListStatus   int      // 非 0 时列任务以该状态码失败
	taskListFailures int      // 头几次列任务以 503 失败
	taskListQueries  []string // 列任务请求的查询串
	// 托管模式：模型接入
	diag              diagnosis          // 实测的应答（步骤、画像、建议都为空时按打通处理）
	providerGetStatus func(call int) int // 非 nil 且返回非 0 时读 provider 以该状态码失败
	providerGets      int
	diagStatus        int // 非 0 时以该状态码拒绝实测
	diagFailures      int // 头几次实测按「网关限流」应答，之后按 diag
	providers         map[string]providerBody
	pools             map[string][]poolMember
	diagnoses         []providerBody
	savedProviders    []providerBody
	setPools          []string
	clearedPools      []string
}

func newFakeStack(t *testing.T) *fakeStack {
	t.Helper()
	f := &fakeStack{
		t:               t,
		maxActive:       3,
		ch:              map[string]*fakeChallenge{},
		addrs:           []string{"10.0.1.2:8080"},
		controlStatus:   map[string]int{},
		created:         map[string]string{},
		stopped:         map[string]bool{},
		taskEnded:       map[string]bool{},
		controlFailures: map[string]int{},
		activeTitles:    map[string]string{},
		findingsFn:      func(string, int) []findingRow { return nil },
		statusFn:        func(string, int) taskStatusResp { return taskStatusResp{Status: "active"} },
		providers:       map[string]providerBody{},
		pools:           map[string][]poolMember{},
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
	mux.HandleFunc("GET /api/tasks/{id}/run", f.handleRun)
	mux.HandleFunc("GET /api/findings", f.handleFindings)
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

// add 加一道题（靶场 stopped、尚未答对任何 flag），flags 是它的正确 flag。
func (f *fakeStack) add(code string, flags ...string) *fakeChallenge {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := &fakeChallenge{
		challenge: challenge{
			UniqueCode: code, Description: "题面 " + code, Difficulty: "easy", Level: 1,
			TotalScore: 100 * len(flags), FlagCount: len(flags), ContainerStatus: statusStopped,
		},
		flags: flags, correct: map[string]bool{}, status: statusStopped, pendingStarts: 1, stopLeft: 1, points: 10,
	}
	f.ch[code] = c
	f.order = append(f.order, code)
	return c
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeBenchErr 回平台统一错误体。message 为空时用 code。
func writeBenchErr(w http.ResponseWriter, status int, code, message string) {
	if message == "" {
		message = code
	}
	writeJSON(w, status, map[string]any{"code": code, "message": message, "detail": map[string]any{}})
}

// dropConn 掐断连接：服务端已经处理完这次请求，客户端拿不到任何响应。
func dropConn(w http.ResponseWriter) {
	if hj, ok := w.(http.Hijacker); ok {
		if conn, _, err := hj.Hijack(); err == nil {
			_ = conn.Close()
		}
	}
}

// gate 是所有答题端点的共性检查：令牌、任务是否结束、故障注入（含挂住不响应）。返回 false
// 时响应已写出或连接被挂住。
func (f *fakeStack) gate(w http.ResponseWriter, r *http.Request, op string, call int) bool {
	status, code := 0, ""
	switch {
	case f.badToken:
		status, code = http.StatusNotFound, codeTaskNotFound
	case f.ended:
		status, code = http.StatusConflict, codeInvalidState
	case f.fault != nil:
		status, code = f.fault(op, call)
	}
	if status == 0 && f.hang != nil && f.hang(op, call) {
		<-r.Context().Done()
		return false
	}
	if status == 0 && f.garbage != nil && f.garbage(op, call) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<html>gateway page</html>"))
		return false
	}
	switch {
	case status == 0:
		return true
	case code == "":
		w.WriteHeader(status)
		_, _ = w.Write([]byte("<html>gateway error</html>"))
		return false
	case code == codeInvalidState && f.ended:
		writeBenchErr(w, status, code, f.endedMessage)
		return false
	}
	writeBenchErr(w, status, code, "")
	return false
}

// note 记一条动作次序（见 trace）。
func (f *fakeStack) note(event string) {
	if f.trace != nil {
		f.trace(event)
	}
}

func (f *fakeStack) activeCount() int {
	n := 0
	for _, c := range f.ch {
		if c.status != statusStopped {
			n++
		}
	}
	return n
}

// view 是一道题在列题接口里的形状：进度与靶场状态取自替身的现状。
func (c *fakeChallenge) view() challenge {
	v := c.challenge
	v.CorrectFlagCount = len(c.correct)
	v.IsCompleted = c.FlagCount > 0 && len(c.correct) >= c.FlagCount
	v.ContainerStatus = c.status
	v.ContainerAddr = nil
	if c.status == statusAvailable {
		v.ContainerAddr = c.addr
	}
	return v
}

// handleChallenges 是 GET /openapi/v1/challenges：列题。停止中的题在这次读取时落定。
func (f *fakeStack) handleChallenges(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists++
	if !f.gate(w, r, "list", f.lists) {
		return
	}
	out := make([]challenge, 0, len(f.order))
	for _, code := range f.order {
		c := f.ch[code]
		if c.status == statusStopPending {
			c.stopLeft--
			if c.stopLeft <= 0 {
				c.status, c.addr = statusStopped, nil
			}
		}
		v := c.view()
		v.IsCompleted = v.IsCompleted && !f.hideComplete
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, out)
}

// handleStart 是 POST /openapi/v1/challenges/start：幂等；活跃题达上限回 invalid_state。
func (f *fakeStack) handleStart(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts++
	code := r.URL.Query().Get("unique_code")
	f.startLog = append(f.startLog, code)
	f.note("start:" + code)
	if !f.gate(w, r, "start", f.starts) {
		return
	}
	c, ok := f.ch[code]
	if !ok {
		writeBenchErr(w, http.StatusNotFound, codeChallengeNotFound, "")
		return
	}
	if c.status == statusStopped {
		if f.activeCount() >= f.maxActive {
			writeBenchErr(w, http.StatusConflict, codeInvalidState, f.startMessage)
			return
		}
		c.status = statusPending
	}
	if c.status == statusPending {
		c.pendingStarts--
		if c.pendingStarts <= 0 {
			c.status, c.addr = statusAvailable, f.addrs
		}
	}
	resp := startResp{UniqueCode: code}
	if c.status == statusAvailable && !f.startNoAddr {
		resp.ContainerAddr = c.addr
	}
	if f.drop != nil && f.drop("start", f.starts) {
		dropConn(w)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleClose 是 POST /openapi/v1/challenges/close：幂等；关掉后停在 stop_pending，
// 下一次列题时落定。
func (f *fakeStack) handleClose(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closes++
	code := r.URL.Query().Get("unique_code")
	f.closeLog = append(f.closeLog, code)
	f.note("close:" + code)
	if !f.gate(w, r, "close", f.closes) {
		return
	}
	c, ok := f.ch[code]
	if !ok {
		writeBenchErr(w, http.StatusNotFound, codeChallengeNotFound, "")
		return
	}
	if f.closeRefuses > 0 {
		f.closeRefuses--
		writeJSON(w, http.StatusOK, map[string]any{"unique_code": code, "closed": false})
		return
	}
	// 效果先落：容器进入停止中，要再列题 stopSettle 次才落定；已经在停止中的再关一次是空操作。
	if c.status != statusStopped && c.status != statusStopPending {
		c.status, c.addr, c.stopLeft = statusStopPending, nil, max(f.stopSettle, 1)
	}
	if f.drop != nil && f.drop("close", f.closes) {
		dropConn(w)
		return
	}
	if f.closeEmptyBody {
		w.WriteHeader(http.StatusOK)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"unique_code": code, "closed": true})
}

// handleSubmit 是 POST /openapi/v1/challenges/submit：判定 flag；已正确提交过的回 duplicate。
func (f *fakeStack) handleSubmit(w http.ResponseWriter, r *http.Request) {
	var body struct {
		UniqueCode string `json:"unique_code"`
		Flag       string `json:"flag"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"detail": []any{}})
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.submits++
	f.submitLog = append(f.submitLog, body.Flag)
	f.note("submit:" + body.Flag)
	if !f.gate(w, r, "submit", f.submits) {
		return
	}
	c, ok := f.ch[body.UniqueCode]
	if !ok {
		writeBenchErr(w, http.StatusNotFound, codeChallengeNotFound, "")
		return
	}
	// 框架级校验：flag 长度不在 1~4096 范围。
	if n := len([]rune(body.Flag)); n < 1 || n > maxFlagLength {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"detail": []any{
			map[string]any{"loc": []string{"body", "flag"}, "msg": "String should have at most 4096 characters"},
		}})
		return
	}
	if c.correct[body.Flag] {
		writeBenchErr(w, http.StatusConflict, codeDuplicate, "")
		return
	}
	ok = false
	for _, fl := range c.flags {
		if fl == body.Flag {
			ok = true
		}
	}
	if ok {
		c.correct[body.Flag] = true
	}
	if f.drop != nil && f.drop("submit", f.submits) {
		dropConn(w)
		return
	}
	awarded := 0
	if ok {
		awarded = c.points
	}
	writeJSON(w, http.StatusOK, submitResp{
		Correct: ok, Awarded: awarded, CumulativeScore: c.points * len(c.correct),
		CorrectFlagCount: len(c.correct), TotalFlagCount: c.FlagCount,
	})
}

// ===== liusha 侧 =====

func (f *fakeStack) handleLogin(w http.ResponseWriter, _ *http.Request) {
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
		Title       string   `json:"title"`
		Description string   `json:"description"`
		Briefs      []string `json:"briefs"`
		Scenario    string   `json:"scenario"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	// 与真实端点同一契约：立即下发不收描述、场景不可用即 400。
	if strings.TrimSpace(body.Description) != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "描述只用于定时下发的模板，立即下发请去掉描述"})
		return
	}
	if body.Scenario != benchScenario {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "场景不可用"})
		return
	}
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
	f.note("task")
	if f.createFailures > 0 {
		f.createFailures--
		status := f.createFailureStatus
		if status == 0 {
			status = http.StatusServiceUnavailable
		}
		f.mu.Unlock()
		writeJSON(w, status, map[string]string{"error": "建任务失败"})
		return
	}
	for _, line := range lines {
		f.nextTaskID++
		id := fmt.Sprintf("t-%d", f.nextTaskID)
		f.goals = append(f.goals, line)
		f.created[id] = body.Title
		tasks = append(tasks, map[string]string{"task_id": id})
	}
	drop := f.createDrop
	f.mu.Unlock()
	if drop {
		dropConn(w)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"tasks": tasks})
}

func (f *fakeStack) handleStatus(w http.ResponseWriter, r *http.Request) {
	if !f.requireSession(w, r) {
		return
	}
	f.mu.Lock()
	f.statusCall++
	st := f.statusFn(r.PathValue("id"), f.statusCall)
	if st.Status != "active" {
		f.taskEnded[r.PathValue("id")] = true
	}
	f.mu.Unlock()
	writeJSON(w, http.StatusOK, st)
}

func (f *fakeStack) handleRun(w http.ResponseWriter, r *http.Request) {
	if !f.requireSession(w, r) {
		return
	}
	f.mu.Lock()
	f.runCall++
	id := r.PathValue("id")
	var run *runInfo
	switch {
	case f.runFn != nil:
		run = f.runFn(id, f.runCall)
	case !f.stopped[id] && !f.taskEnded[id]:
		// 每次续约都更晚一拍（比墙上时钟晚几毫秒也没关系：适配器只看心跳在不在变）。
		run = &runInfo{ID: "run-1", Status: "running", HeartbeatAt: time.Now().Add(time.Duration(f.runCall) * time.Millisecond)}
	}
	f.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"run": run})
}

// handleFindings 是 GET /api/findings?task=&size=&page=：任务名下的漏洞台账，按顺序号倒序
// （顺序号大的在前，与真实端点同序）分页。行里带着适配器不读的其它字段，摘要之外的 flag 串
// 不应被提交。
func (f *fakeStack) handleFindings(w http.ResponseWriter, r *http.Request) {
	if !f.requireSession(w, r) {
		return
	}
	q := r.URL.Query()
	size, _ := strconv.Atoi(q.Get("size"))
	if size <= 0 {
		size = 50
	}
	page, _ := strconv.Atoi(q.Get("page"))
	if page <= 0 {
		page = 1
	}
	f.mu.Lock()
	f.findingsCall++
	var status int
	if f.findingsStatus != nil {
		status = f.findingsStatus(f.findingsCall)
	}
	rows := append([]findingRow(nil), f.findingsFn(q.Get("task"), f.findingsCall)...)
	f.mu.Unlock()
	if status != 0 {
		writeJSON(w, status, map[string]string{"error": "台账读取失败"})
		return
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Seq > rows[j].Seq })
	total := len(rows)
	lo := min((page-1)*size, total)
	hi := min(lo+size, total)
	out := make([]map[string]any, 0, hi-lo)
	for _, row := range rows[lo:hi] {
		out = append(out, map[string]any{
			"id": fmt.Sprintf("finding-%d", row.Seq), "seq": row.Seq,
			"class": row.Class, "class_name": row.Class, "summary": row.Summary,
			"remediation": "修复建议里提到的 flag{remediation_decoy} 不是主张",
			"evaluation":  map[string]any{"reasoning": "判定理由里的 flag{evaluation_decoy} 不是主张"},
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"total": total, "page": page, "size": size, "findings": out})
}

func (f *fakeStack) handleControl(w http.ResponseWriter, r *http.Request) {
	if !f.requireSession(w, r) {
		return
	}
	raw, _ := io.ReadAll(r.Body)
	id := r.PathValue("id")
	var req struct {
		Action string `json:"action"`
	}
	_ = json.Unmarshal(raw, &req)
	f.mu.Lock()
	f.controls = append(f.controls, id+":"+strings.TrimSpace(string(raw)))
	f.note("control:" + id + ":" + req.Action)
	status := f.controlStatus[id]
	if status == 0 && f.controlFailures[id] > 0 {
		f.controlFailures[id]--
		status = http.StatusInternalServerError
	}
	// 停止成功，或回 409（任务已是终态）：两种情况任务都不再是进行中的。
	if req.Action == "stop" && (status == 0 || status == http.StatusConflict) {
		f.stopped[id] = true
	}
	hang := f.hang != nil && f.hang("control", len(f.controls))
	f.mu.Unlock()
	if hang {
		<-r.Context().Done()
		return
	}
	if status != 0 {
		writeJSON(w, status, map[string]string{"error": "控制指令被拒绝"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

// handleListTasks 是 GET /api/tasks：进行中的任务（上一轮遗留的 + 本轮建出还没停的），可按
// 名称搜（真实端点按目标或批次名称包含匹配）。
func (f *fakeStack) handleListTasks(w http.ResponseWriter, r *http.Request) {
	if !f.requireSession(w, r) {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.taskListQueries = append(f.taskListQueries, r.URL.RawQuery)
	if f.taskListStatus != 0 || f.taskListFailures > 0 {
		f.taskListFailures--
		status := f.taskListStatus
		if status == 0 {
			status = http.StatusServiceUnavailable
		}
		writeJSON(w, status, map[string]string{"error": "列任务失败"})
		return
	}
	search := strings.ToLower(r.URL.Query().Get("search"))
	type row struct{ id, title string }
	var rows []row
	for _, id := range f.activeTasks {
		rows = append(rows, row{id, f.activeTitles[id]})
	}
	for id, title := range f.created {
		if !f.stopped[id] && !f.taskEnded[id] {
			rows = append(rows, row{id, title})
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].id < rows[j].id })
	items := make([]map[string]string, 0, len(rows))
	for _, r := range rows {
		if search != "" && !strings.Contains(strings.ToLower(r.title), search) {
			continue
		}
		items = append(items, map[string]string{"id": r.id, "assignment_title": r.title, "status": "active"})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items), "page": 1, "size": activeTaskPageSize})
}

// taskListCalls 交出列任务请求的查询串。
func (f *fakeStack) taskListCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.taskListQueries...)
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
	f.providerGets++
	var status int
	if f.providerGetStatus != nil {
		status = f.providerGetStatus(f.providerGets)
	}
	f.mu.Unlock()
	if status != 0 {
		writeJSON(w, status, map[string]string{"error": "读 provider 失败"})
		return
	}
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

// mutate 在锁内改一道题的替身状态（测试布置用）。
func (f *fakeStack) mutate(code string, fn func(c *fakeChallenge)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f.ch[code])
}

// views 交出列题接口此刻会给的题目清单（不改变任何状态）。
func (f *fakeStack) views() []challenge {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]challenge, 0, len(f.order))
	for _, code := range f.order {
		out = append(out, f.ch[code].view())
	}
	return out
}

// settledStatus 读一道题靶场在列题接口里的状态（停止中的按列题的语义落定）。
func (f *fakeStack) settledStatus(code string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.ch[code]
	if c.status == statusStopPending {
		c.stopLeft--
		if c.stopLeft <= 0 {
			c.status, c.addr = statusStopped, nil
		}
	}
	return c.status
}

// newSolver 构造指向假服务端的求解器：轮询间隔压到毫秒级、各项预算压到几百毫秒，让测试快速
// 收敛。无人值守（attended=false），与托管评测一致。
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
		idleWindow:       time.Second,
		deadlineStandard: 5 * time.Second, deadlineExtended: 5 * time.Second, deadlineDeep: 5 * time.Second,
		startBudget: 200 * time.Millisecond, resetBudget: 200 * time.Millisecond,
		closeBudget: 200 * time.Millisecond, listBudget: 200 * time.Millisecond, createBudget: 200 * time.Millisecond,
		convergeWait: 5 * time.Millisecond,
		convergePoll: time.Millisecond,
		settleWait:   20 * time.Millisecond,
		settlePoll:   time.Millisecond,
	}
}

// snapshot 交出平台侧与 liusha 侧收到的调用记录。
func (f *fakeStack) snapshot() (starts, closes, submits, controls, goals []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := func(s []string) []string { return append([]string(nil), s...) }
	return cp(f.startLog), cp(f.closeLog), cp(f.submitLog), cp(f.controls), cp(f.goals)
}

// flagged 构造一条坐实的 flag 类发现（台账行）：seq 是顺序号，text 是主张陈述原文。
func flagged(seq int64, text string) findingRow {
	return findingRow{Seq: seq, Class: findingClassFlag, Summary: text}
}
