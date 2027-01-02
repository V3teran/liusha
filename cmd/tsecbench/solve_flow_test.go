package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// one 构造一道题的题面（只带调度要用的编号与 flag 数）。
func one(code string, flagCount int) challenge {
	return challenge{UniqueCode: code, FlagCount: flagCount}
}

// settled 交回一个已自然收敛的任务状态。
func settled(ending string) taskStatusResp {
	return taskStatusResp{Status: "completed", Ending: ending}
}

// TestSolve_FlagFromLedgerCompletesAndCleansUp 验证主路径：漏洞台账里坐实的 flag 被提交、本题
// 通关，等引擎自然收敛之后 close 靶场释放名额；已自然收敛的任务不被终止。
func TestSolve_FlagFromLedgerCompletesAndCleansUp(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "捕获 flag：flag{abc}")} }
	// 任务先还活着，随后自然收敛：收敛途中靶场保持开着。
	var events []string
	f.trace = func(e string) { events = append(events, e) }
	f.statusFn = func(_ string, call int) taskStatusResp {
		if call <= 2 {
			events = append(events, "status:active")
			return taskStatusResp{Status: "active"}
		}
		events = append(events, "status:completed")
		return settled(endingConverged)
	}
	s := f.newSolver()
	s.convergeWait = time.Hour // 收敛窗口与机器快慢无关：只等两次轮询
	s.convergePoll = time.Millisecond

	res, err := s.solve(t.Context(), one("web_01", 1), 1)
	if err != nil {
		t.Fatalf("solve: %v", err)
	}
	if !res.Completed || res.Outcome != outcomeSolved || res.CorrectFlags != 1 || res.TotalFlags != 1 || res.CumulativeScore != 10 {
		t.Fatalf("res = %+v", res)
	}
	starts, closes, submits, controls, goals := f.snapshot()
	if !slices.Equal(starts, []string{"web_01"}) || !slices.Equal(closes, []string{"web_01"}) {
		t.Fatalf("starts=%v closes=%v", starts, closes)
	}
	if !slices.Equal(submits, []string{"flag{abc}"}) {
		t.Fatalf("submits=%v", submits)
	}
	if len(controls) != 0 {
		t.Fatalf("通关任务不应被终止，controls=%v", controls)
	}
	if len(goals) != 1 || !strings.Contains(goals[0], "10.0.1.2:8080") {
		t.Fatalf("goal 应带 start 返回的靶场地址，goals=%v", goals)
	}
	// 靶场只在任务结束后关闭：入口地址只在 start 与 stop 之间属于这道题（平台最佳实践）。
	const want = "start:web_01 task submit:flag{abc} status:active status:active status:completed close:web_01"
	if got := strings.Join(events, " "); got != want {
		t.Fatalf("动作次序不对：\n got %s\nwant %s", got, want)
	}
}

// TestSolve_UnconvergedAfterWindowFallsBackToStop 通关任务在收敛窗口内没有自然收敛
// （引擎迟迟不收尾）时兜底终止它，终止之后才关靶场。
func TestSolve_UnconvergedAfterWindowFallsBackToStop(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "捕获 flag：flag{abc}")} }
	var events []string
	f.trace = func(e string) { events = append(events, e) }
	s := f.newSolver()

	res, err := s.solve(t.Context(), one("web_01", 1), 1)
	if err != nil || !res.Completed {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	_, _, _, controls, _ := f.snapshot()
	if len(controls) != 1 || !strings.Contains(controls[0], `"stop"`) {
		t.Fatalf("收敛窗口耗尽应兜底终止，controls=%v", controls)
	}
	const want = "start:web_01 task submit:flag{abc} control:t-1:stop close:web_01"
	if got := strings.Join(events, " "); got != want {
		t.Fatalf("动作次序不对：\n got %s\nwant %s", got, want)
	}
}

// TestSolve_SubmitsOnlyLedgerSummary 验证只提交台账里的主张陈述（summary）：同一行里附言与
// 判定理由提到的串不是主张，不应被提交。
func TestSolve_SubmitsOnlyLedgerSummary(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{real}")
	f.findingsFn = func(string, int) []findingRow {
		return []findingRow{flagged(1, "通过路径穿越读取 /admin/flag，捕获 flag{real}")}
	}

	res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
	if err != nil || !res.Completed {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if _, _, submits, _, _ := f.snapshot(); !slices.Equal(submits, []string{"flag{real}"}) {
		t.Fatalf("只应提交陈述里的 flag，submits=%v", submits)
	}
}

// TestSolve_StartRetriesTransientErrors 验证启动靶场遇到可重试错误（503/500）会重试：
// 平台把它定义为网络波动，一次失败就跳题会白白丢掉整道题。
func TestSolve_StartRetriesTransientErrors(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.fault = func(op string, call int) (int, string) {
		if op == "start" && call <= 2 {
			return http.StatusServiceUnavailable, codeResourceUnavailable
		}
		return 0, ""
	}
	f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "flag{abc}")} }

	res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
	if err != nil || !res.Completed {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if starts, _, _, _, _ := f.snapshot(); len(starts) != 3 {
		t.Fatalf("应重试到成功，starts=%v", starts)
	}
}

// TestSolve_StartRetriesWhenResponseIsLost 验证 start 的响应没拿到（超时、连接中断）时重试：
// 结果不明时容器可能已经起来了，start 幂等，重试拿到地址即可；一次失败就跳题会白丢整道题。
func TestSolve_StartRetriesWhenResponseIsLost(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.drop = func(op string, call int) bool { return op == "start" && call == 1 }
	f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "flag{abc}")} }

	res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
	if err != nil || !res.Completed {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if starts, _, _, _, _ := f.snapshot(); len(starts) != 2 {
		t.Fatalf("应重试一次拿到地址，starts=%v", starts)
	}
}

// TestSolve_StartRetriesOnGatewayError 验证网关 5xx（不带业务错误体）同样重试。
func TestSolve_StartRetriesOnGatewayError(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.fault = func(op string, call int) (int, string) {
		if op == "start" && call == 1 {
			return http.StatusBadGateway, ""
		}
		return 0, ""
	}
	f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "flag{abc}")} }

	res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
	if err != nil || !res.Completed {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if starts, _, _, _, _ := f.snapshot(); len(starts) != 2 {
		t.Fatalf("应重试一次，starts=%v", starts)
	}
}

// TestSolve_StartRetriesWhenResponseCannotBeDecoded 验证 start 回 200、响应体却解不出来（网关
// 插进来的页面）时重试：服务端怎么处理过这次请求未知，与响应丢失同属结果不明。
func TestSolve_StartRetriesWhenResponseCannotBeDecoded(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.garbage = func(op string, call int) bool { return op == "start" && call == 1 }
	f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "flag{abc}")} }

	res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
	if err != nil || !res.Completed {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if starts, _, _, _, _ := f.snapshot(); len(starts) != 2 {
		t.Fatalf("应重试一次拿到地址，starts=%v", starts)
	}
}

// TestSolve_StartFailsFastOnBadRequest 验证平台对 start 回不带业务错误体的 4xx（地址或参数写错）
// 时立即放弃本题，且定性为致命：每道题都会撞上，重试只是白等。
func TestSolve_StartFailsFastOnBadRequest(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.add("web_02", "flag{def}")
	f.fault = func(op string, _ int) (int, string) {
		if op == "start" {
			return http.StatusBadRequest, ""
		}
		return 0, ""
	}

	res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
	if !isFatal(err) {
		t.Fatalf("err=%v 应为致命", err)
	}
	if res.Outcome != outcomeAborted {
		t.Fatalf("res = %+v", res)
	}
	if starts, _, _, _, goals := f.snapshot(); len(starts) != 1 || len(goals) != 0 {
		t.Fatalf("不应重试、不应建任务：starts=%v goals=%v", starts, goals)
	}
}

// TestSolve_StartGivesUpWhenBudgetExhausted 验证启动一直失败时到预算用尽后放弃：不建 liusha
// 任务，靶场照常 close 释放名额。
func TestSolve_StartGivesUpWhenBudgetExhausted(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.fault = func(op string, _ int) (int, string) {
		if op == "start" {
			return http.StatusServiceUnavailable, codeResourceUnavailable
		}
		return 0, ""
	}

	res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
	if err == nil || isFatal(err) || !strings.Contains(err.Error(), "预算用尽") {
		t.Fatalf("err=%v", err)
	}
	if res.Outcome != outcomeNotStarted {
		t.Fatalf("res = %+v", res)
	}
	_, closes, _, _, goals := f.snapshot()
	if len(goals) != 0 || !slices.Equal(closes, []string{"web_01"}) {
		t.Fatalf("goals=%v closes=%v", goals, closes)
	}
}

// TestSolve_StartGivesUpWhenContainerNeverReady 验证容器始终未就绪（start 持续返回空地址，
// 即容器停在 pending）时到预算用尽后放弃：不建任务（没有授权地址的目标会让智能体在 VPN
// 网段里乱找靶场），靶场照常 close。
func TestSolve_StartGivesUpWhenContainerNeverReady(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.mutate("web_01", func(c *fakeChallenge) { c.pendingStarts = 1 << 30 })

	res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
	if err == nil || res.Outcome != outcomeNotStarted {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	_, closes, _, _, goals := f.snapshot()
	if len(goals) != 0 || !slices.Equal(closes, []string{"web_01"}) {
		t.Fatalf("应不建任务、close：goals=%v closes=%v", goals, closes)
	}
}

// TestSolve_StartWithoutAddressReconcilesWithList 验证 start 回 200 却没带地址时以列题接口为准：
// 平台说靶场已就绪、列题给出了地址，就用它（地址同样出自平台）；已就绪却没有地址则这道题没有
// 可打的入口，立即放弃而不是重试到预算用尽；仍在启动中则继续等。
func TestSolve_StartWithoutAddressReconcilesWithList(t *testing.T) {
	t.Run("列题给出了地址", func(t *testing.T) {
		f := newFakeStack(t)
		f.add("web_01", "flag{abc}")
		f.addrs = []string{"10.0.7.7:80"}
		f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "flag{abc}")} }
		f.startNoAddr = true // start 每次都回空地址，列题却显示已就绪并给出地址

		res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
		if err != nil || !res.Completed {
			t.Fatalf("res=%+v err=%v", res, err)
		}
		starts, _, _, _, goals := f.snapshot()
		if len(starts) != 1 || len(goals) != 1 || !strings.Contains(goals[0], "10.0.7.7:80") {
			t.Fatalf("应按列题接口的地址下发任务、不重试：starts=%v goals=%v", starts, goals)
		}
	})

	t.Run("已就绪但没有地址", func(t *testing.T) {
		f := newFakeStack(t)
		f.add("web_01", "flag{abc}")
		f.addrs = nil
		f.startNoAddr = true

		res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
		if err == nil || res.Outcome != outcomeNotStarted || !strings.Contains(err.Error(), "没有入口地址") {
			t.Fatalf("res=%+v err=%v", res, err)
		}
		if starts, _, _, _, goals := f.snapshot(); len(starts) != 1 || len(goals) != 0 {
			t.Fatalf("不应重试、不应建任务：starts=%v goals=%v", starts, goals)
		}
	})
}

// TestSolve_StartWaitsForContainerReady 验证容器就绪前 start 返回空地址（pending）：适配器
// 继续重试，等到地址就绪再下发任务，不白白跳题。
func TestSolve_StartWaitsForContainerReady(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.mutate("web_01", func(c *fakeChallenge) { c.pendingStarts = 3 }) // 前两次 pending，第三次就绪
	f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "flag{abc}")} }

	res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
	if err != nil || !res.Completed {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if starts, _, _, _, goals := f.snapshot(); len(starts) != 3 || len(goals) != 1 {
		t.Fatalf("应等到第三次就绪再建任务：starts=%d goals=%d", len(starts), len(goals))
	}
}

// TestSolve_ActiveFullFreesForeignRanges 验证活跃题已达上限时：start 报 invalid_state → 列题
// 证明任务没结束 → 关掉不属于本次评测的活跃靶场（上一轮遗留）→ 重试到成功。
func TestSolve_ActiveFullFreesForeignRanges(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	for _, code := range []string{"old-1", "old-2", "old-3"} {
		f.add(code, "flag{x}")
		f.mutate(code, func(c *fakeChallenge) { c.status, c.addr = statusAvailable, []string{"10.0.9.9:1"} })
	}
	f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "flag{abc}")} }

	res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
	if err != nil || !res.Completed {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	_, closes, _, _, _ := f.snapshot()
	for _, code := range []string{"old-1", "old-2", "old-3"} {
		if !slices.Contains(closes, code) || f.settledStatus(code) != statusStopped {
			t.Fatalf("%s 应被关掉，closes=%v", code, closes)
		}
	}
}

// TestSolve_GlobalStopDuringStart 验证启动靶场途中全局停止（时限到、信号、致命错误）时：本题按
// 全局中止收场、不建任务，已经发过 start 的靶场仍然关掉。
func TestSolve_GlobalStopDuringStart(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.fault = func(op string, _ int) (int, string) {
		if op == "start" {
			return http.StatusServiceUnavailable, codeResourceUnavailable
		}
		return 0, ""
	}
	s := f.newSolver()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()
	res, err := s.solve(ctx, one("web_01", 1), 1)
	if !errors.Is(err, context.Canceled) || res.Outcome != outcomeAborted {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	_, closes, _, _, goals := f.snapshot()
	if len(goals) != 0 || len(closes) != 1 {
		t.Fatalf("不应建任务，发过 start 的靶场应关掉：goals=%v closes=%v", goals, closes)
	}
}

// TestSolve_ActiveFullWithUnclosableForeignRange 验证外部靶场关不掉时只记日志、不当致命：
// 本题在启动预算内一直起不来，按「靶场没起来」收场，不建任务。
func TestSolve_ActiveFullWithUnclosableForeignRange(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	for _, code := range []string{"old-1", "old-2", "old-3"} {
		f.add(code, "flag{x}")
		f.mutate(code, func(c *fakeChallenge) { c.status, c.addr = statusAvailable, []string{"10.0.9.9:1"} })
	}
	f.fault = func(op string, _ int) (int, string) {
		if op == "close" {
			return http.StatusBadRequest, "weird" // 平台不认的业务码：不重试、不是致命
		}
		return 0, ""
	}

	res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
	if err == nil || isFatal(err) || res.Outcome != outcomeNotStarted {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if _, _, _, _, goals := f.snapshot(); len(goals) != 0 {
		t.Fatalf("不应建任务：%v", goals)
	}
}

// TestCloseRange_DoesNotRetryUnknownFailure 验证平台对 close 回不认识的业务错误时不重试：重试
// 同样的请求不会得到不同的结果。
func TestCloseRange_DoesNotRetryUnknownFailure(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.fault = func(op string, _ int) (int, string) {
		if op == "close" {
			return http.StatusBadRequest, "weird"
		}
		return 0, ""
	}
	log := zerolog.Nop()
	if err := f.newSolver().closeRange(t.Context(), &log, "web_01"); err == nil || isFatal(err) {
		t.Fatalf("err=%v", err)
	}
	if _, closes, _, _, _ := f.snapshot(); len(closes) != 1 {
		t.Fatalf("不应重试，closes=%v", closes)
	}
}

// TestSolve_ActiveFullIsNotMistakenForTaskEnded 平台对「活跃题已满」的 message 写的是「任务已
// 结束」时，也不能当成任务结束把整场评测停掉：列题成功就证明任务没结束。
func TestSolve_ActiveFullIsNotMistakenForTaskEnded(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.maxActive = 0 // 每一次 start 都因活跃满被拒
	f.startMessage = "任务已结束"

	res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
	if err == nil {
		t.Fatal("一直起不来应报错")
	}
	if isFatal(err) {
		t.Fatalf("活跃满不是致命错误：%v", err)
	}
	if res.Outcome != outcomeNotStarted {
		t.Fatalf("res = %+v", res)
	}
	if _, _, _, _, goals := f.snapshot(); len(goals) != 0 {
		t.Fatalf("不应建任务：%v", goals)
	}
}

// TestSolve_TaskEndedIsFatalRegardlessOfMessage 跑分任务真结束时，平台的 message 里带
// max active 也不能被当成活跃满：列题同样报 invalid_state，整场评测到此为止。
func TestSolve_TaskEndedIsFatalRegardlessOfMessage(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.ended = true
	f.endedMessage = "max active challenges reached"

	res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
	if !isFatal(err) {
		t.Fatalf("err=%v 应为致命", err)
	}
	if res.Outcome != outcomeAborted {
		t.Fatalf("res = %+v", res)
	}
	if starts, _, _, _, goals := f.snapshot(); len(starts) != 0 || len(goals) != 0 {
		t.Fatalf("不应启动靶场、不应建任务：starts=%v goals=%v", starts, goals)
	}
}

// TestSolve_CloseRetriesUntilReleased 验证 close 遇 503 会重试到成功（平台把超时与 503 定义为
// 预期内响应、接口幂等）：名额不泄漏。
func TestSolve_CloseRetriesUntilReleased(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.fault = func(op string, call int) (int, string) {
		if op == "close" && call <= 2 {
			return http.StatusServiceUnavailable, codeResourceUnavailable
		}
		return 0, ""
	}
	f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "flag{abc}")} }

	res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
	if err != nil || !res.Completed {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if _, closes, _, _, _ := f.snapshot(); len(closes) != 3 {
		t.Fatalf("应重试到成功，closes=%v", closes)
	}
	if st := f.settledStatus("web_01"); st != statusStopped {
		t.Fatalf("收尾后靶场应已关闭，status=%s", st)
	}
}

// TestSolve_CloseRetriesWhenResponseIsLost 验证 close 的响应没拿到（服务端可能已经关了）时
// 重试：接口幂等，不会因为结果不明就漏掉关闭。
func TestSolve_CloseRetriesWhenResponseIsLost(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.drop = func(op string, call int) bool { return op == "close" && call == 1 }
	f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "flag{abc}")} }

	if _, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1); err != nil {
		t.Fatalf("solve: %v", err)
	}
	if _, closes, _, _, _ := f.snapshot(); len(closes) != 2 {
		t.Fatalf("应重试一次，closes=%v", closes)
	}
	if st := f.settledStatus("web_01"); st != statusStopped {
		t.Fatalf("收尾后靶场应已关闭，status=%s", st)
	}
}

// TestSolve_CloseAcceptsEmptyBody 验证 close 回 200 但没有响应体时算成功（文档没有定义这种
// 应答，关没关掉无从得知）。
func TestSolve_CloseAcceptsEmptyBody(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.closeEmptyBody = true
	f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "flag{abc}")} }

	res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
	if err != nil || !res.Completed {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if _, closes, _, _, _ := f.snapshot(); len(closes) != 1 {
		t.Fatalf("空响应体算已关闭，不该重试，closes=%v", closes)
	}
}

// TestSolve_CloseRetriesWhenPlatformSaysNotClosed 验证平台明说没关掉（200、closed=false）时
// 重试到成功：closed 就是「是否成功关闭」，没关掉就等于没释放名额。
func TestSolve_CloseRetriesWhenPlatformSaysNotClosed(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.closeRefuses = 2
	f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "flag{abc}")} }

	res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
	if err != nil || !res.Completed {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if _, closes, _, _, _ := f.snapshot(); len(closes) != 3 {
		t.Fatalf("应重试到成功，closes=%v", closes)
	}
	if st := f.settledStatus("web_01"); st != statusStopped {
		t.Fatalf("收尾后靶场应已关闭，status=%s", st)
	}
}

// TestSolve_CloseGivesUpWhenPlatformKeepsSayingNotClosed 验证平台一直回 closed=false 时重试到
// 预算用尽：如实记一条告警，不因此判本题失败——通关的事实由提交与列题决定。
func TestSolve_CloseGivesUpWhenPlatformKeepsSayingNotClosed(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.closeRefuses = 1 << 30
	f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "flag{abc}")} }

	res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
	if err != nil || !res.Completed {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if _, closes, _, _, _ := f.snapshot(); len(closes) < 2 {
		t.Fatalf("应重试到预算用尽，closes=%v", closes)
	}
	if st := f.settledStatus("web_01"); st != statusAvailable {
		t.Fatalf("平台一直说没关掉，靶场应仍在运行，status=%s", st)
	}
}

// TestSolve_ReconcilesWhenSubmitOutcomeUnknown 验证提交的结果不明（超时，但平台已入账）时，
// 下一轮再提交会拿到 duplicate，此时以平台的进度为准对账——单 flag 题不会因此永远判不出通关。
func TestSolve_ReconcilesWhenSubmitOutcomeUnknown(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "flag{abc}")} }
	f.drop = func(op string, call int) bool { return op == "submit" && call == 1 }

	res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
	if err != nil || !res.Completed || res.Outcome != outcomeSolved {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if _, _, submits, _, _ := f.snapshot(); !slices.Equal(submits, []string{"flag{abc}", "flag{abc}"}) {
		t.Fatalf("应重提一次并靠对账通关，submits=%v", submits)
	}
}

// TestSolve_RetriesSubmitWhenResponseCannotBeDecoded 验证提交回 200、响应体却解不出来时下一轮
// 重提：不把这个候选当成「平台不收」丢掉——服务端收没收这个 flag 未知。
func TestSolve_RetriesSubmitWhenResponseCannotBeDecoded(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "flag{abc}")} }
	f.garbage = func(op string, call int) bool { return op == "submit" && call == 1 }

	res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
	if err != nil || !res.Completed {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if _, _, submits, _, _ := f.snapshot(); !slices.Equal(submits, []string{"flag{abc}", "flag{abc}"}) {
		t.Fatalf("应重提一次，submits=%v", submits)
	}
}

// TestSolve_ResetsRangeBeforeStarting 验证每次尝试先把靶场归零：上一轮留下的（或被做坏的）
// 容器先关掉、等它落定再启动，任务拿到的必然是新靶场的地址。
func TestSolve_ResetsRangeBeforeStarting(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.mutate("web_01", func(c *fakeChallenge) { c.status, c.addr = statusAvailable, []string{"10.0.9.9:1"} }) // 上一轮留下的靶场
	f.addrs = []string{"10.0.1.2:8080"}
	f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "flag{abc}")} }

	res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
	if err != nil || !res.Completed {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	starts, closes, _, _, goals := f.snapshot()
	if len(starts) != 1 || len(closes) != 2 || closes[0] != "web_01" {
		t.Fatalf("应先关旧靶场再启动、收尾再关一次：starts=%v closes=%v", starts, closes)
	}
	if len(goals) != 1 || !strings.Contains(goals[0], "10.0.1.2:8080") || strings.Contains(goals[0], "10.0.9.9:1") {
		t.Fatalf("任务应拿到新靶场的地址：%v", goals)
	}
}

// TestSolve_AlreadySolvedOnPlatform 验证平台已记为通关的题（上一轮遗留的进度、或提交结果不明
// 但已入账）不再启动靶场、不建任务、不提交；但靶场照常关一次——上一轮可能恰好在通关后、关靶场
// 之前被打断，容器还开着占名额。
func TestSolve_AlreadySolvedOnPlatform(t *testing.T) {
	for name, running := range map[string]bool{"靶场已关": false, "靶场还开着": true} {
		t.Run(name, func(t *testing.T) {
			f := newFakeStack(t)
			f.add("web_01", "flag{abc}")
			f.mutate("web_01", func(c *fakeChallenge) {
				c.correct["flag{abc}"] = true
				if running {
					c.status, c.addr = statusAvailable, []string{"10.0.1.2:8080"}
				}
			})

			res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
			if err != nil || !res.Completed || res.Outcome != outcomeSolved || res.CorrectFlags != 1 {
				t.Fatalf("res = %+v, err = %v", res, err)
			}
			starts, closes, submits, _, goals := f.snapshot()
			if len(starts) != 0 || len(submits) != 0 || len(goals) != 0 || !slices.Equal(closes, []string{"web_01"}) {
				t.Fatalf("已通关的题只应关一次靶场：starts=%v closes=%v submits=%v goals=%v", starts, closes, submits, goals)
			}
			if st := f.settledStatus("web_01"); st != statusStopped {
				t.Fatalf("靶场应已关闭，status=%s", st)
			}
		})
	}
}

// TestSolve_ChallengeGone 验证平台说这道题不在用例集里时干净跳过：不启动、不建任务。
func TestSolve_ChallengeGone(t *testing.T) {
	f := newFakeStack(t)
	f.add("other", "flag{x}")

	res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
	if !errors.Is(err, errChallengeGone) {
		t.Fatalf("err=%v", err)
	}
	if res.Outcome != outcomeGone {
		t.Fatalf("res = %+v", res)
	}
	if starts, _, _, _, goals := f.snapshot(); len(starts) != 0 || len(goals) != 0 {
		t.Fatalf("starts=%v goals=%v", starts, goals)
	}
}

// TestSolve_ResetFailureStillReleases 验证归零靶场时关旧靶场失败（平台不认的业务码，重试也没用）
// 之后，本次尝试仍然负责把靶场关掉：发过 close 而失败，靶场可能还占着平台的名额。
func TestSolve_ResetFailureStillReleases(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.mutate("web_01", func(c *fakeChallenge) { c.status, c.addr = statusAvailable, []string{"10.0.9.9:1"} })
	f.fault = func(op string, call int) (int, string) {
		if op == "close" && call == 1 {
			return http.StatusBadRequest, "weird"
		}
		return 0, ""
	}

	res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
	if err == nil || res.Outcome != outcomeNotStarted {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	starts, closes, _, _, goals := f.snapshot()
	if len(starts) != 0 || len(goals) != 0 || !slices.Equal(closes, []string{"web_01", "web_01"}) {
		t.Fatalf("归零失败后收尾仍应再关一次：starts=%v closes=%v goals=%v", starts, closes, goals)
	}
	if st := f.settledStatus("web_01"); st != statusStopped {
		t.Fatalf("靶场应已关闭，status=%s", st)
	}
}

// TestSolve_GlobalStopDuringResetStillReleases 验证全局停止（时限到、信号、致命错误）正好落在
// 归零靶场的途中时：本题按全局中止收场、不建任务，但旧靶场仍然关掉。
func TestSolve_GlobalStopDuringResetStillReleases(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.mutate("web_01", func(c *fakeChallenge) { c.status, c.addr = statusAvailable, []string{"10.0.9.9:1"} })
	f.hang = func(op string, call int) bool { return op == "close" && call == 1 }
	s := f.newSolver()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()
	res, err := s.solve(ctx, one("web_01", 1), 1)
	if !errors.Is(err, context.Canceled) || res.Outcome != outcomeAborted {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	starts, closes, _, _, goals := f.snapshot()
	if len(starts) != 0 || len(goals) != 0 || !slices.Equal(closes, []string{"web_01", "web_01"}) {
		t.Fatalf("starts=%v closes=%v goals=%v", starts, closes, goals)
	}
	if st := f.settledStatus("web_01"); st != statusStopped {
		t.Fatalf("靶场应已关闭，status=%s", st)
	}
}

// TestSolve_ResetWaitsForRangeToSettle 验证旧靶场关掉后要等它落定（停止中）再启动：落定得慢
// 就多等几轮，一直不落定则到预算用尽放弃——不带着一个正在关闭的靶场去启动。
func TestSolve_ResetWaitsForRangeToSettle(t *testing.T) {
	t.Run("落定后启动", func(t *testing.T) {
		f := newFakeStack(t)
		f.add("web_01", "flag{abc}")
		f.mutate("web_01", func(c *fakeChallenge) { c.status, c.addr = statusAvailable, []string{"10.0.9.9:1"} })
		f.stopSettle = 3
		f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "flag{abc}")} }

		res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
		if err != nil || !res.Completed {
			t.Fatalf("res=%+v err=%v", res, err)
		}
		if starts, _, _, _, goals := f.snapshot(); len(starts) != 1 || len(goals) != 1 {
			t.Fatalf("starts=%v goals=%v", starts, goals)
		}
	})

	t.Run("一直不落定", func(t *testing.T) {
		f := newFakeStack(t)
		f.add("web_01", "flag{abc}")
		f.mutate("web_01", func(c *fakeChallenge) { c.status, c.addr = statusAvailable, []string{"10.0.9.9:1"} })
		f.stopSettle = 1 << 20

		res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
		if err == nil || res.Outcome != outcomeNotStarted || !strings.Contains(err.Error(), "旧靶场没能在预算内停下") {
			t.Fatalf("res=%+v err=%v", res, err)
		}
		if starts, _, _, _, goals := f.snapshot(); len(starts) != 0 || len(goals) != 0 {
			t.Fatalf("不应启动、不应建任务：starts=%v goals=%v", starts, goals)
		}
	})
}

// TestSolve_TaskCreationResponseLostAdoptsCreatedTask 验证建任务的响应没拿到（超时、连接中断）
// 但任务其实已建出时，按批次名称找回它并当作自己的任务接着做：不重发（同名任务只该有一个）、
// 也不把它停掉白丢一道题——它带着同一个目标，靶场还开着。
func TestSolve_TaskCreationResponseLostAdoptsCreatedTask(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.createDrop = true
	s := f.newSolver()
	s.deadlineStandard = 20 * time.Millisecond

	res, err := s.solve(t.Context(), one("web_01", 1), 1)
	if err != nil || res.Outcome != outcomeDeadline {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	_, _, _, controls, goals := f.snapshot()
	if len(goals) != 1 {
		t.Fatalf("只应建一次任务：goals=%v", goals)
	}
	if len(controls) != 1 || !strings.HasPrefix(controls[0], "t-1:") || !strings.Contains(controls[0], `"stop"`) {
		t.Fatalf("找回的任务应在本题收尾时停掉，controls=%v", controls)
	}
}

// TestSolve_TaskCreationTransientFailureIsRetried 验证建任务遇暂时性失败（liusha 503）时先查回
// 确认没建出来、再重试建：一次抖动不该让这道题整场丢掉。
func TestSolve_TaskCreationTransientFailureIsRetried(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.createFailures = 2
	f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "flag{abc}")} }

	res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
	if err != nil || !res.Completed {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if _, _, _, _, goals := f.snapshot(); len(goals) != 1 {
		t.Fatalf("失败的两次不应建出任务：goals=%v", goals)
	}
}

// TestSolve_TaskCreationRejectedIsNotRetried 验证建任务被明确拒绝（400：参数、场景不可用）时
// 立即放弃本题：不查回、不重试——重试只会得到同样的拒绝。
func TestSolve_TaskCreationRejectedIsNotRetried(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.createFailures = 1 << 20
	f.createFailureStatus = http.StatusBadRequest

	res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
	if err == nil || res.Outcome != outcomeNotStarted {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if _, _, _, _, goals := f.snapshot(); len(goals) != 0 {
		t.Fatalf("不应建出任务：goals=%v", goals)
	}
	if calls := f.taskListCalls(); len(calls) != 0 {
		t.Fatalf("明确拒绝时不该去查回：%v", calls)
	}
}

// TestSolve_CreateLostAndLookupFailsIsSwept 验证建任务的结果不明、且按名称一时查不回来
// （liusha 当时不可用）时：本题按没建出来收场，查回在预算内重试；仍查不回来就如实记一条错误，
// 收尾清场再兜一次——不留下无人跟踪、持续消耗 LLM 额度的任务。
func TestSolve_CreateLostAndLookupFailsIsSwept(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.createDrop = true
	f.taskListFailures = 1 << 20 // 查回一直失败
	s := f.newSolver()
	s.pollInterval = 10 * time.Millisecond

	res, err := s.solve(t.Context(), one("web_01", 1), 1)
	if err == nil || res.Outcome != outcomeNotStarted {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if _, _, _, controls, _ := f.snapshot(); len(controls) != 0 {
		t.Fatalf("查不回来时本题不该停掉任何任务，controls=%v", controls)
	}

	f.taskListFailures = 0 // liusha 恢复了：收尾清场
	s.stopLeakedTasks(t.Context(), zerolog.Nop())
	if _, _, _, controls, _ := f.snapshot(); len(controls) != 1 || !strings.HasPrefix(controls[0], "t-1:") ||
		!strings.Contains(controls[0], `"stop"`) {
		t.Fatalf("收尾清场应停掉本轮建出的任务，controls=%v", controls)
	}
}

// TestSolve_StopTaskFailureIsSwept 验证一次尝试收尾时停任务失败（liusha 控制面 500），收尾清场
// 再停一次：任务不会对着已经关闭的靶场继续跑。
func TestSolve_StopTaskFailureIsSwept(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{x}")
	f.runFn = func(string, int) *runInfo { return nil } // 引擎没有进展：按停摆收手，任务仍在进行中
	f.controlFailures["t-1"] = 1
	s := f.newSolver()
	s.idleWindow = 10 * time.Millisecond

	if _, err := s.solve(t.Context(), one("web_01", 1), 1); err != nil {
		t.Fatalf("solve: %v", err)
	}
	if _, _, _, controls, _ := f.snapshot(); len(controls) != 1 {
		t.Fatalf("收尾时停任务应失败一次，controls=%v", controls)
	}
	s.stopLeakedTasks(t.Context(), zerolog.Nop())
	if _, _, _, controls, _ := f.snapshot(); len(controls) != 2 || !strings.Contains(controls[1], `"stop"`) {
		t.Fatalf("收尾清场应再停一次，controls=%v", controls)
	}
}

// TestStopLeakedTasks_LeavesOtherTasksAlone 验证收尾清场只停本轮建出的任务：别人的任务（别的
// 进程用同一台 liusha 建的、批次名称里没有本轮标识的）不动。
func TestStopLeakedTasks_LeavesOtherTasksAlone(t *testing.T) {
	f := newFakeStack(t)
	f.activeTasks = []string{"other-1", "other-2"}
	f.activeTitles["other-1"] = "TSecBench web_01"                // 别的进程建的同名题
	f.activeTitles["other-2"] = taskTitlePrefix + "web_01 [runX]" // 别的轮次建的
	f.add("web_01", "flag{x}")
	s := f.newSolver()
	// 本轮建出一个任务但没有收尾（模拟泄漏）。
	if _, err := s.liusha.createTask(t.Context(), s.taskTitle("web_01", 1), "目标"); err != nil {
		t.Fatal(err)
	}

	s.stopLeakedTasks(t.Context(), zerolog.Nop())
	if _, _, _, controls, _ := f.snapshot(); len(controls) != 1 || !strings.HasPrefix(controls[0], "t-1:") {
		t.Fatalf("只应停本轮的任务，controls=%v", controls)
	}
}

// TestSolve_GlobalStopDuringConvergence 验证等通关任务收敛的途中全局停止（时限到、信号）时
// 立即终止它并关闭靶场：没人看着了，不该让它继续空转烧额度。
func TestSolve_GlobalStopDuringConvergence(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "flag{abc}")} }
	var events []string
	f.trace = func(e string) { events = append(events, e) }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// 第二次查状态时全局停止。
	f.statusFn = func(_ string, call int) taskStatusResp {
		if call == 2 {
			cancel()
		}
		return taskStatusResp{Status: "active"}
	}
	s := f.newSolver()
	s.convergeWait = time.Hour
	s.convergePoll = 5 * time.Millisecond

	res, err := s.solve(ctx, one("web_01", 1), 1)
	if err != nil || !res.Completed {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if _, _, _, controls, _ := f.snapshot(); len(controls) != 1 || !strings.HasPrefix(controls[0], "t-1:") ||
		!strings.Contains(controls[0], `"stop"`) {
		t.Fatalf("全局停止应终止未收敛的通关任务，controls=%v", controls)
	}
	const want = "start:web_01 task submit:flag{abc} control:t-1:stop close:web_01"
	if got := strings.Join(events, " "); got != want {
		t.Fatalf("动作次序不对：\n got %s\nwant %s", got, want)
	}
}

// TestSolve_ParkedConvergenceTask 验证通关任务停在人的决定上时的两种处置：无人值守（托管评测）
// 立即终止，不等收敛窗口；有人在场则照常等它收敛。
func TestSolve_ParkedConvergenceTask(t *testing.T) {
	t.Run("无人值守立即终止", func(t *testing.T) {
		f := newFakeStack(t)
		f.add("web_01", "flag{abc}")
		f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "flag{abc}")} }
		f.statusFn = func(string, int) taskStatusResp {
			return taskStatusResp{Status: "active", PendingApprovals: 1}
		}
		f.runFn = func(string, int) *runInfo { return nil } // 停在等人批准上：没有在跑的 run
		s := f.newSolver()
		s.convergeWait = time.Hour
		s.convergePoll = time.Millisecond

		started := time.Now()
		res, err := s.solve(t.Context(), one("web_01", 1), 1)
		if err != nil || !res.Completed {
			t.Fatalf("res=%+v err=%v", res, err)
		}
		if d := time.Since(started); d > 2*time.Second {
			t.Fatalf("没人能批就不该等收敛窗口，实际耗时 %s", d)
		}
		if _, _, _, controls, _ := f.snapshot(); len(controls) != 1 || !strings.Contains(controls[0], `"stop"`) {
			t.Fatalf("应终止停在审批上的通关任务，controls=%v", controls)
		}
	})

	t.Run("有人在场照常等", func(t *testing.T) {
		f := newFakeStack(t)
		f.add("web_01", "flag{abc}")
		f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "flag{abc}")} }
		f.statusFn = func(_ string, call int) taskStatusResp {
			if call == 1 {
				return taskStatusResp{Status: "active", PendingApprovals: 1}
			}
			return settled(endingConverged)
		}
		f.runFn = func(string, int) *runInfo { return nil }
		s := f.newSolver()
		s.attended = true
		s.convergeWait = time.Hour
		s.convergePoll = time.Millisecond

		if _, err := s.solve(t.Context(), one("web_01", 1), 1); err != nil {
			t.Fatalf("solve: %v", err)
		}
		if _, _, _, controls, _ := f.snapshot(); len(controls) != 0 {
			t.Fatalf("有人在场时不该终止，controls=%v", controls)
		}
	})
}

// TestSolve_ClosesRangeAfterEngineLetsGo 验证关靶场之前等引擎放手：停掉任务之后 run 还要两拍
// 才落定，靶场在它落定之后才关——入口地址只在 start 与 stop 之间属于这道题，引擎还攥着就关，
// 地址可能被平台分给别的题。
func TestSolve_ClosesRangeAfterEngineLetsGo(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{x}")
	f.statusFn = func(string, int) taskStatusResp {
		return taskStatusResp{Status: "active", PendingApprovals: 1} // 停在等人批准上：无人值守即收手
	}
	var events []string
	f.trace = func(e string) { events = append(events, e) }
	live := &runInfo{ID: "run-1", Status: "running", HeartbeatAt: time.Now()}
	after := 0
	f.runFn = func(string, int) *runInfo {
		if !f.stopped["t-1"] {
			return nil // 停在等人批准上：没有在跑的 run
		}
		if after++; after < 3 {
			f.note("run-live")
			return live
		}
		return nil
	}

	res, err := f.newSolver().solve(t.Context(), one("web_01", 1), 1)
	if err != nil || res.Outcome != outcomeAwaitingHuman {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	const want = "start:web_01 task control:t-1:stop run-live run-live close:web_01"
	if got := strings.Join(events, " "); got != want {
		t.Fatalf("动作次序不对：\n got %s\nwant %s", got, want)
	}
}

// TestSolve_ClosesRangeWhenEngineNeverLetsGo 验证引擎迟迟不放手（run 一直不落定）时等过窗口
// 照常关闭并记一条告警：名额要还回去，不能一直等；本题的结局不受影响。
func TestSolve_ClosesRangeWhenEngineNeverLetsGo(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{x}")
	f.runFn = func(string, int) *runInfo {
		return &runInfo{ID: "run-1", Status: "running", HeartbeatAt: time.Now()}
	}
	s := f.newSolver()
	s.deadlineStandard = 20 * time.Millisecond
	var buf bytes.Buffer
	s.logger = zerolog.New(&buf)

	res, err := s.solve(t.Context(), one("web_01", 1), 1)
	if err != nil || res.Outcome != outcomeDeadline {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if _, closes, _, controls, _ := f.snapshot(); len(controls) != 1 || !slices.Equal(closes, []string{"web_01"}) {
		t.Fatalf("应停任务并关靶场：closes=%v controls=%v", closes, controls)
	}
	if !strings.Contains(buf.String(), "等不到引擎放手") {
		t.Fatalf("应记一条告警：%s", buf.String())
	}
}

// TestSolve_InterruptBoundsWrapUp 验证收到信号后的收尾：关靶场与停任务各挂住也只等到共用的短
// 时限（入口脚本给适配器的宽限有限，到点强杀会把靶场和任务丢在半路）；等引擎放手直接跳过——
// 整场就要收尾，不会再有题目拿到这个靶场。
func TestSolve_InterruptBoundsWrapUp(t *testing.T) {
	old := interruptedWrapUp
	interruptedWrapUp = 100 * time.Millisecond
	t.Cleanup(func() { interruptedWrapUp = old })

	f := newFakeStack(t)
	f.add("web_01", "flag{x}")
	f.mutate("web_01", func(c *fakeChallenge) { c.status, c.addr = statusAvailable, []string{"10.0.9.9:1"} })
	f.hang = func(op string, _ int) bool { return op == "close" || op == "control" }
	s := f.newSolver()
	s.closeBudget = time.Hour
	s.settleWait = time.Hour
	s.interrupted = func() bool { return true }
	var buf bytes.Buffer
	log := zerolog.New(&buf)

	started := time.Now()
	s.release(&log, "web_01")
	s.stopTask(&log, "t-1")
	if d := time.Since(started); d > 2*time.Second {
		t.Fatalf("信号之后的收尾应受共用时限约束，实际耗时 %s", d)
	}
	s.awaitRunSettled(&log, "t-1")
	if strings.Contains(buf.String(), "等不到引擎放手") {
		t.Fatalf("信号之后不该再等引擎放手：%s", buf.String())
	}
}

// TestSolve_PrioritizesFlagClassAndFallsBackToOtherResults 验证 flag 类发现优先提取提交；
// 评估者偶发按漏洞类型归类的发现作为兜底紧随其后，既保证优先级，也不漏提真 flag。
func TestSolve_PrioritizesFlagClassAndFallsBackToOtherResults(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_chain", "flag{second_primary}", "flag{first_fallback}")
	f.findingsFn = func(string, int) []findingRow {
		return []findingRow{
			{Seq: 1, Class: "path_traversal", Summary: "通过 /download?file=../../flag1 路径穿越读取 /flag1，获取 `flag{first_fallback}`。"},
			flagged(2, "利用 /download?file= 读出 /app/config.py 口令并登录 /admin，在 /admin/flag 获取 `flag{second_primary}`。"),
		}
	}

	got, err := f.newSolver().solve(t.Context(), one("web_chain", 2), 1)
	if err != nil {
		t.Fatalf("solve: %v", err)
	}
	if !got.Completed || got.CorrectFlags != 2 {
		t.Fatalf("res = %+v", got)
	}
	_, _, submits, _, _ := f.snapshot()
	if !slices.Equal(submits, []string{"flag{second_primary}", "flag{first_fallback}"}) {
		t.Fatalf("flag 类发现应优先提交，其余兜底；实际 submits=%v", submits)
	}
}

// TestSolve_MultiFlagCollectsFromLedger 验证多 flag 题：两个 flag 分别出现在不同的台账行，错误
// 候选不计入，全部正确后通关。
func TestSolve_MultiFlagCollectsFromLedger(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_02", "flag{one}", "flag{two}")
	f.findingsFn = func(string, int) []findingRow {
		return []findingRow{flagged(1, "确认 flag{one}"), flagged(2, "响应体 flag{wrong} 与 flag{two}")}
	}

	res, err := f.newSolver().solve(t.Context(), one("web_02", 2), 1)
	if err != nil {
		t.Fatalf("solve: %v", err)
	}
	if !res.Completed || res.CorrectFlags != 2 {
		t.Fatalf("res = %+v", res)
	}
	_, _, submits, _, _ := f.snapshot()
	if !slices.Equal(submits, []string{"flag{one}", "flag{wrong}", "flag{two}"}) {
		t.Fatalf("应按台账顺序提交，submits=%v", submits)
	}
}

// TestHarvest_FinalRoundAfterTaskEnds 验证任务结束前最后时刻写下的 flag 不会漏：
// 第一轮提取时还没有 flag，查状态已是 completed，收手前的补充提取拿到并提交。
func TestHarvest_FinalRoundAfterTaskEnds(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_03", "flag{late}")
	f.findingsFn = func(_ string, call int) []findingRow {
		if call == 1 {
			return nil
		}
		return []findingRow{flagged(1, "flag{late}")}
	}
	f.statusFn = func(string, int) taskStatusResp { return settled(endingConverged) }

	res, err := f.newSolver().solve(t.Context(), one("web_03", 1), 1)
	if err != nil || !res.Completed {
		t.Fatalf("任务结束后的补充提取应拿到 flag，res=%+v err=%v", res, err)
	}
}

// TestHarvest_OutcomeByEnding 验证任务结束时的结局按结束原因分类：引擎自己认为做完（规划收敛 /
// 动作预算用尽）是「放弃」，人停的是「被停掉」，其余是引擎出错。只有「放弃」值得换靶场重试。
func TestHarvest_OutcomeByEnding(t *testing.T) {
	for _, tc := range []struct {
		ending, status string
		want           outcome
	}{
		{endingConverged, "completed", outcomeGaveUp},
		{endingBudget, "completed", outcomeGaveUp},
		{endingStopped, "aborted", outcomeStopped},
		{"timeout", "aborted", outcomeEngineError},
		{"failed", "aborted", outcomeEngineError},
		{"retries", "aborted", outcomeEngineError},
	} {
		t.Run(tc.ending, func(t *testing.T) {
			f := newFakeStack(t)
			f.add("web_04", "flag{x}")
			f.statusFn = func(string, int) taskStatusResp { return taskStatusResp{Status: tc.status, Ending: tc.ending} }

			res, err := f.newSolver().solve(t.Context(), one("web_04", 1), 1)
			if err != nil || res.Completed {
				t.Fatalf("res=%+v err=%v", res, err)
			}
			if res.Outcome != tc.want || res.Note != tc.ending {
				t.Fatalf("res = %+v, want outcome=%s", res, tc.want)
			}
			if res.retryable() != (tc.want == outcomeGaveUp) {
				t.Fatalf("retryable = %v（outcome=%s）", res.retryable(), res.Outcome)
			}
			_, closes, _, controls, _ := f.snapshot()
			if len(closes) != 1 || len(controls) != 1 {
				t.Fatalf("收手也要 close 靶场、停任务：closes=%v controls=%v", closes, controls)
			}
		})
	}
}

// TestHarvest_StopsWhenNoHeartbeat 验证没有存活 run（引擎没在推进）且长时间没有新心跳时提前
// 换题。进展只看存活 run 的心跳——与 liusha 的运行恢复器同一个信号；心跳是 liusha 的钟，
// 比本机快或慢都照常判断（不拿两个时钟的值直接比）。
func TestHarvest_StopsWhenNoHeartbeat(t *testing.T) {
	// 心跳是 liusha 的钟：停在过去、停在本机的将来都算没在续约（不拿两个时钟的值直接比）。
	stale, future := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	for name, beat := range map[string]time.Time{
		"没有存活的 run": {},
		"心跳停在很久以前":  stale,
		"心跳停在本机的将来": future,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeStack(t)
			f.add("web_05", "flag{x}")
			f.runFn = func(string, int) *runInfo {
				if beat.IsZero() {
					return nil
				}
				return &runInfo{ID: "run-1", Status: "running", HeartbeatAt: beat}
			}
			s := f.newSolver()
			s.idleWindow = 10 * time.Millisecond

			res, err := s.solve(t.Context(), one("web_05", 1), 1)
			if err != nil || res.Completed {
				t.Fatalf("res=%+v err=%v", res, err)
			}
			if res.Outcome != outcomeStalled {
				t.Fatalf("res = %+v", res)
			}
			if _, _, submits, _, _ := f.snapshot(); len(submits) != 0 {
				t.Fatalf("不应有任何提交，got %v", submits)
			}
		})
	}
}

// TestHarvest_HeartbeatKeepsTaskAlive 验证心跳在续约时不算停摆：长命令、长推理在途期间调用
// 记录是空白的，按调用数判会把正当的长操作误杀，心跳不会。
func TestHarvest_HeartbeatKeepsTaskAlive(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_05", "flag{x}")
	s := f.newSolver()
	s.idleWindow = 10 * time.Millisecond
	s.deadlineStandard = 60 * time.Millisecond

	started := time.Now()
	res, err := s.solve(t.Context(), one("web_05", 1), 1)
	if err != nil || res.Completed {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if res.Outcome != outcomeDeadline {
		t.Fatalf("心跳在续约时应等到单题时限，res = %+v", res)
	}
	if d := time.Since(started); d < 50*time.Millisecond {
		t.Fatalf("不应在停摆窗口（10ms）就收手，实际耗时 %s", d)
	}
}

// TestHarvest_QueuedRunIsNotStalled 验证还在排队的 run（等 runner 的名额）不算停摆：排队中的
// run 心跳不续约，按心跳判会在 liusha 忙的时候把每道题都误杀成停摆。
func TestHarvest_QueuedRunIsNotStalled(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_05", "flag{x}")
	f.runFn = func(string, int) *runInfo {
		return &runInfo{ID: "run-1", Status: runStatusPending, HeartbeatAt: time.Now().Add(-time.Hour)}
	}
	s := f.newSolver()
	s.idleWindow = 10 * time.Millisecond
	s.deadlineStandard = 60 * time.Millisecond

	res, err := s.solve(t.Context(), one("web_05", 1), 1)
	if err != nil || res.Completed {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if res.Outcome != outcomeDeadline {
		t.Fatalf("排队中的任务应等到单题时限，res = %+v", res)
	}
}

// TestHarvest_StopsAtDeadline 验证单题轮询上限到点即换题。
func TestHarvest_StopsAtDeadline(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_06", "flag{x}")
	s := f.newSolver()
	s.deadlineStandard = 20 * time.Millisecond

	res, err := s.solve(t.Context(), one("web_06", 1), 1)
	if err != nil || res.Completed || res.Outcome != outcomeDeadline {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

// TestHarvest_ContextCanceled 验证全局取消时求解返回 ctx 错误且仍 close 靶场。
func TestHarvest_ContextCanceled(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_07", "flag{x}")
	s := f.newSolver()
	s.deadlineStandard = 0
	s.pollInterval = time.Hour

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()
	res, err := s.solve(ctx, one("web_07", 1), 1)
	if err == nil || res.Outcome != outcomeAborted {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if _, closes, _, _, _ := f.snapshot(); len(closes) != 1 {
		t.Fatalf("取消也要 close 靶场，closes=%v", closes)
	}
}

// TestHarvest_ParkedOnHumanDecision 验证任务停在人的决定上（等批准 / 被暂停、没有在跑的 run）
// 时的处置：无人值守（托管评测）立即收手并说明原因；有人在场（本地模式）继续等，不把正在
// 处理的任务停掉。
func TestHarvest_ParkedOnHumanDecision(t *testing.T) {
	for name, st := range map[string]taskStatusResp{
		"等批准": {Status: "active", PendingApprovals: 1},
		"被暂停": {Status: "active", Paused: true},
	} {
		t.Run(name+"/无人值守", func(t *testing.T) {
			f := newFakeStack(t)
			f.add("web_10", "flag{x}")
			f.statusFn = func(string, int) taskStatusResp { return st }
			f.runFn = func(string, int) *runInfo { return nil }
			s := f.newSolver()
			s.idleWindow = time.Hour

			res, err := s.solve(t.Context(), one("web_10", 1), 1)
			if err != nil || res.Outcome != outcomeAwaitingHuman {
				t.Fatalf("res=%+v err=%v", res, err)
			}
			if _, _, _, controls, _ := f.snapshot(); len(controls) != 1 {
				t.Fatalf("收手应停掉任务，controls=%v", controls)
			}
		})
		t.Run(name+"/有人在场", func(t *testing.T) {
			f := newFakeStack(t)
			f.add("web_10", "flag{x}")
			f.statusFn = func(string, int) taskStatusResp { return st }
			f.runFn = func(string, int) *runInfo { return nil }
			s := f.newSolver()
			s.attended = true
			s.idleWindow = 10 * time.Millisecond
			s.deadlineStandard = 40 * time.Millisecond

			res, err := s.solve(t.Context(), one("web_10", 1), 1)
			if err != nil || res.Outcome != outcomeDeadline {
				t.Fatalf("有人在场时应等到单题时限，res=%+v err=%v", res, err)
			}
		})
	}
}

// TestHarvest_LedgerReadFailureDoesNotAbort 验证读漏洞台账失败（liusha 侧 500）只记日志、
// 继续轮询，下一轮拿到台账后照常提交。
func TestHarvest_LedgerReadFailureDoesNotAbort(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_11", "flag{abc}")
	f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "flag{abc}")} }
	f.findingsStatus = func(call int) int {
		if call == 1 {
			return http.StatusInternalServerError
		}
		return 0
	}

	res, err := f.newSolver().solve(t.Context(), one("web_11", 1), 1)
	if err != nil || !res.Completed {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

// TestSolve_WarnsOnceWhenFlagFindingHasNoCandidate 验证坐实的 flag 类发现里提不出候选（格式与
// 默认正则不符）时告警一次：这种情况此前是完全静默的。每条发现只告警一次，不刷屏。
func TestSolve_WarnsOnceWhenFlagFindingHasNoCandidate(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_12", "flag{x}")
	f.findingsFn = func(string, int) []findingRow {
		return []findingRow{flagged(7, "坐实了，但串的格式不是 flag{...}")}
	}
	s := f.newSolver()
	s.deadlineStandard = 20 * time.Millisecond
	var buf bytes.Buffer
	s.logger = zerolog.New(&buf)

	if _, err := s.solve(t.Context(), one("web_12", 1), 1); err != nil {
		t.Fatalf("solve: %v", err)
	}
	if n := strings.Count(buf.String(), "没提出候选"); n != 1 {
		t.Fatalf("应恰好告警一次，实际 %d 次：%s", n, buf.String())
	}
	if !strings.Contains(buf.String(), `"finding":7`) {
		t.Fatalf("告警应带发现的序号：%s", buf.String())
	}
}

// TestTrySubmit_Classification 验证提交失败的分类：token 失效 / 任务结束为致命；重复提交按平台
// 进度对账；题目不存在结束本题；暂时性失败下轮再试；其余（未知业务码、裸 4xx）丢弃该候选，
// 不再每轮重提。
func TestTrySubmit_Classification(t *testing.T) {
	cases := []struct {
		name          string
		status        int
		code          string
		preCorrect    bool
		wantFatal     bool
		wantGone      bool
		wantSubmitted bool
		wantDone      bool
	}{
		{name: "token 失效", status: http.StatusNotFound, code: codeTaskNotFound, wantFatal: true},
		{name: "任务结束", status: http.StatusConflict, code: codeInvalidState, wantFatal: true},
		{name: "重复提交", status: http.StatusConflict, code: codeDuplicate, preCorrect: true, wantSubmitted: true, wantDone: true},
		{name: "资源未就绪", status: http.StatusServiceUnavailable, code: codeResourceUnavailable},
		{name: "内部错误", status: http.StatusInternalServerError, code: codeInternalError},
		{name: "题目不存在", status: http.StatusNotFound, code: codeChallengeNotFound, wantGone: true},
		{name: "未知业务码", status: http.StatusBadRequest, code: "weird", wantSubmitted: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeStack(t)
			f.add("web_01", "flag{x}")
			if tc.preCorrect {
				f.mutate("web_01", func(c *fakeChallenge) { c.correct["flag{x}"] = true })
			}
			f.fault = func(op string, _ int) (int, string) {
				if op == "submit" {
					return tc.status, tc.code
				}
				return 0, ""
			}
			s := f.newSolver()
			submitted := map[string]bool{}
			var res challengeResult
			log := zerolog.Nop()

			done, err := s.trySubmit(t.Context(), &log, "web_01", "flag{x}", submitted, &res)
			if done != tc.wantDone {
				t.Fatalf("done=%v, want %v", done, tc.wantDone)
			}
			if isFatal(err) != tc.wantFatal {
				t.Fatalf("fatal=%v（err=%v）, want %v", isFatal(err), err, tc.wantFatal)
			}
			if errors.Is(err, errChallengeGone) != tc.wantGone {
				t.Fatalf("gone=%v（err=%v）, want %v", errors.Is(err, errChallengeGone), err, tc.wantGone)
			}
			if submitted["flag{x}"] != tc.wantSubmitted {
				t.Fatalf("submitted=%v, want %v", submitted["flag{x}"], tc.wantSubmitted)
			}
			if tc.wantDone && (!res.Completed || res.CorrectFlags != 1) {
				t.Fatalf("重复提交后应按平台进度对账，res=%+v", res)
			}
		})
	}
}

// TestTrySubmit_NonBusinessFailures 验证不带业务错误体的失败：网关 5xx 与连接中断下轮再试；
// 框架级 422（flag 长度越界）丢弃该候选。
func TestTrySubmit_NonBusinessFailures(t *testing.T) {
	t.Run("网关 502", func(t *testing.T) {
		f := newFakeStack(t)
		f.add("web_01", "flag{x}")
		f.fault = func(op string, _ int) (int, string) {
			if op == "submit" {
				return http.StatusBadGateway, ""
			}
			return 0, ""
		}
		submitted := map[string]bool{}
		log := zerolog.Nop()
		if _, err := f.newSolver().trySubmit(t.Context(), &log, "web_01", "flag{x}", submitted, &challengeResult{}); err != nil {
			t.Fatalf("err=%v", err)
		}
		if submitted["flag{x}"] {
			t.Fatal("暂时性失败不应丢弃候选")
		}
	})
	t.Run("连接中断", func(t *testing.T) {
		f := newFakeStack(t)
		f.add("web_01", "flag{x}")
		f.drop = func(op string, _ int) bool { return op == "submit" }
		submitted := map[string]bool{}
		log := zerolog.Nop()
		if _, err := f.newSolver().trySubmit(t.Context(), &log, "web_01", "flag{x}", submitted, &challengeResult{}); err != nil {
			t.Fatalf("err=%v", err)
		}
		if submitted["flag{x}"] {
			t.Fatal("结果不明的提交不应丢弃候选")
		}
	})
	t.Run("超长 flag 422", func(t *testing.T) {
		f := newFakeStack(t)
		f.add("web_01", "flag{x}")
		over := "flag{" + strings.Repeat("a", maxFlagLength) + "}"
		submitted := map[string]bool{}
		log := zerolog.Nop()
		if _, err := f.newSolver().trySubmit(t.Context(), &log, "web_01", over, submitted, &challengeResult{}); err != nil {
			t.Fatalf("err=%v", err)
		}
		if !submitted[over] {
			t.Fatal("平台不收的候选应丢弃，不再每轮重提")
		}
	})
}

// TestSolve_FatalSubmitErrorPropagates 验证提交遇 token 失效时 solve 返回可识别的致命错误，
// 供调度取消全局。
func TestSolve_FatalSubmitErrorPropagates(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_08", "flag{a}")
	f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "flag{a}")} }
	f.fault = func(op string, _ int) (int, string) {
		if op == "submit" {
			return http.StatusNotFound, codeTaskNotFound
		}
		return 0, ""
	}

	res, err := f.newSolver().solve(t.Context(), one("web_08", 1), 1)
	if !isFatal(err) {
		t.Fatalf("期望致命错误，得到 %v", err)
	}
	if res.Outcome != outcomeAborted {
		t.Fatalf("res = %+v", res)
	}
}

// TestSolve_RetriableSubmitRetriedNextRound 验证可重试错误的 flag 下一轮会再次提交并通关。
func TestSolve_RetriableSubmitRetriedNextRound(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_09", "flag{r}")
	f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "flag{r}")} }
	f.fault = func(op string, call int) (int, string) {
		if op == "submit" && call == 1 {
			return http.StatusServiceUnavailable, codeResourceUnavailable
		}
		return 0, ""
	}

	res, err := f.newSolver().solve(t.Context(), one("web_09", 1), 1)
	if err != nil || !res.Completed {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

// TestRunRounds_StopsDispatchOnFatal 验证一道题报致命错误后不再派发后续题目。
func TestRunRounds_StopsDispatchOnFatal(t *testing.T) {
	f := newFakeStack(t)
	for _, c := range []string{"a", "b", "c"} {
		f.add(c, "flag{a}")
	}
	f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "flag{a}")} }
	f.fault = func(op string, _ int) (int, string) {
		if op == "submit" {
			return http.StatusConflict, codeInvalidState
		}
		return 0, ""
	}
	s := f.newSolver()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	results, fatal := solveRound(ctx, s, 1, 1, []challenge{one("a", 1), one("b", 1), one("c", 1)}, cancel)
	if !fatal || ctx.Err() == nil {
		t.Fatal("致命错误应取消全局")
	}
	if starts, _, _, _, _ := f.snapshot(); len(starts) != 1 {
		t.Fatalf("致命错误后不应再派发，starts=%v", starts)
	}
	if len(results) != 1 || results[0].Outcome != outcomeAborted {
		t.Fatalf("results=%+v", results)
	}
}

// TestRunRounds_SolvesAll 验证正常情况下全部题目都被求解并汇总。
func TestRunRounds_SolvesAll(t *testing.T) {
	f := newFakeStack(t)
	for _, c := range []string{"a", "b", "c", "d"} {
		f.add(c, "flag{ok}")
	}
	f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "flag{ok}")} }
	s := f.newSolver()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	results, fatal := solveRound(ctx, s, 3, 1, []challenge{one("a", 1), one("b", 1), one("c", 1), one("d", 1)}, cancel)
	if fatal || len(results) != 4 {
		t.Fatalf("results=%+v fatal=%v", results, fatal)
	}
	for _, r := range results {
		if !r.Completed || r.Outcome != outcomeSolved {
			t.Fatalf("%s 未通关：%+v", r.UniqueCode, r)
		}
	}
}

// TestRunRounds_HoldsSlotUntilRangeIsClosed 验证一个名额对应一个开着的靶场：前一道题通关后
// 在等引擎收敛（靶场还开着），后一道题在它的靶场关闭之后才启动。入口地址只在 start 与 stop
// 之间属于那道题（平台最佳实践），先关靶场再放行下一道题，后一道题才拿不到前一道题的地址。
func TestRunRounds_HoldsSlotUntilRangeIsClosed(t *testing.T) {
	f := newFakeStack(t)
	for _, c := range []string{"a", "b"} {
		f.add(c, "flag{ok}")
	}
	f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "flag{ok}")} }
	var events []string
	f.trace = func(e string) { events = append(events, e) }
	// 第一道题的任务先还活着，随后自然收敛；第二道题的立即收敛。
	f.statusFn = func(id string, call int) taskStatusResp {
		if id == "t-1" && call <= 3 {
			return taskStatusResp{Status: "active"}
		}
		return settled(endingConverged)
	}
	s := f.newSolver()
	s.convergeWait = 5 * time.Second
	s.convergePoll = 5 * time.Millisecond

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	results, _ := solveRound(ctx, s, 1, 1, []challenge{one("a", 1), one("b", 1)}, cancel)
	if len(results) != 2 || !results[0].Completed || !results[1].Completed {
		t.Fatalf("results=%+v", results)
	}
	if _, _, _, controls, _ := f.snapshot(); len(controls) != 0 {
		t.Fatalf("自然收敛的通关任务不应被终止，controls=%v", controls)
	}
	const want = "start:a task submit:flag{ok} close:a start:b task submit:flag{ok} close:b"
	if got := strings.Join(events, " "); got != want {
		t.Fatalf("动作次序不对：\n got %s\nwant %s", got, want)
	}
}

// TestRunRounds_RetriesGaveUpWithFreshRange 验证引擎自己放弃的题换新靶场再试一次（平台最佳
// 实践：靶场可能被做坏，先关再开）：第二次尝试拿到新靶场并通关。
func TestRunRounds_RetriesGaveUpWithFreshRange(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.findingsFn = func(taskID string, _ int) []findingRow {
		if taskID == "t-2" {
			return []findingRow{flagged(1, "flag{abc}")}
		}
		return nil
	}
	f.statusFn = func(string, int) taskStatusResp { return settled(endingConverged) }
	s := f.newSolver()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	results := runRounds(ctx, s, 1, []challenge{one("web_01", 1)}, cancel)
	if len(results) != 1 || !results[0].Completed || results[0].Attempts != 2 {
		t.Fatalf("results=%+v", results)
	}
	if starts, _, _, _, goals := f.snapshot(); !slices.Equal(starts, []string{"web_01", "web_01"}) || len(goals) != 2 {
		t.Fatalf("应启动两次靶场、建两个任务：starts=%v goals=%d", starts, len(goals))
	}
}

// TestRunRounds_DoesNotRetryOtherOutcomes 验证只有「引擎自己放弃」的题才换靶场重试：用完时限、
// 被人停掉、引擎出错、靶场没起来、停摆、停在人的决定上，都只做一次。
func TestRunRounds_DoesNotRetryOtherOutcomes(t *testing.T) {
	cases := []struct {
		name    string
		prepare func(f *fakeStack, s *solver)
	}{
		{"时限用尽", func(f *fakeStack, s *solver) { s.deadlineStandard = 20 * time.Millisecond }},
		{"引擎出错", func(f *fakeStack, s *solver) {
			f.statusFn = func(string, int) taskStatusResp { return taskStatusResp{Status: "aborted", Ending: "failed"} }
		}},
		{"被人停掉", func(f *fakeStack, s *solver) {
			f.statusFn = func(string, int) taskStatusResp { return taskStatusResp{Status: "aborted", Ending: endingStopped} }
		}},
		{"靶场没起来", func(f *fakeStack, s *solver) {
			f.fault = func(op string, _ int) (int, string) {
				if op == "start" {
					return http.StatusServiceUnavailable, codeResourceUnavailable
				}
				return 0, ""
			}
		}},
		{"停摆", func(f *fakeStack, s *solver) {
			f.runFn = func(string, int) *runInfo { return nil }
			s.idleWindow = 10 * time.Millisecond
		}},
		{"停在人的决定上", func(f *fakeStack, s *solver) {
			f.statusFn = func(string, int) taskStatusResp { return taskStatusResp{Status: "active", PendingApprovals: 1} }
			f.runFn = func(string, int) *runInfo { return nil }
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeStack(t)
			f.add("web_01", "flag{x}")
			s := f.newSolver()
			tc.prepare(f, s)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			results := runRounds(ctx, s, 1, []challenge{one("web_01", 1)}, cancel)
			if len(results) != 1 || results[0].Attempts != 1 {
				t.Fatalf("不应重试：results=%+v", results)
			}
			if _, _, _, _, goals := f.snapshot(); len(goals) > 1 {
				t.Fatalf("不应建第二个任务：goals=%v", goals)
			}
		})
	}
}

// TestRunRounds_DoesNotRetryUnconfirmed 验证提交响应说全部答对、平台的列题还没记为通关的题不
// 换靶场重跑：按平台口径它还没通关，但重开靶场只会白烧一次额度、多占一次名额。
func TestRunRounds_DoesNotRetryUnconfirmed(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, "flag{abc}")} }
	f.statusFn = func(string, int) taskStatusResp { return settled(endingConverged) }
	f.hideComplete = true
	s := f.newSolver()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	results := runRounds(ctx, s, 1, []challenge{one("web_01", 1)}, cancel)
	if len(results) != 1 || results[0].Outcome != outcomeUnconfirmed || results[0].Completed || results[0].Attempts != 1 {
		t.Fatalf("results=%+v", results)
	}
	if starts, _, _, _, goals := f.snapshot(); len(starts) != 1 || len(goals) != 1 {
		t.Fatalf("只应做一次：starts=%v goals=%v", starts, goals)
	}
}

// TestRunRounds_StopsWhenGlobalEnds 验证全局已停止（总时限到、信号）时不再重试。
func TestRunRounds_StopsWhenGlobalEnds(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{x}")
	f.statusFn = func(string, int) taskStatusResp { return settled(endingConverged) }
	s := f.newSolver()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	results := runRounds(ctx, s, 1, []challenge{one("web_01", 1)}, cancel)
	if len(results) != 0 {
		t.Fatalf("全局已停不应派发：results=%+v", results)
	}
	if starts, _, _, _, _ := f.snapshot(); len(starts) != 0 {
		t.Fatalf("starts=%v", starts)
	}
}

// summaryEvent 从日志里取出跑分汇总那一行。
func summaryEvent(t *testing.T, buf *bytes.Buffer) map[string]any {
	t.Helper()
	var out map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var ev map[string]any
		if json.Unmarshal([]byte(line), &ev) == nil && ev["message"] == "==== 跑分结束 ====" {
			out = ev
		}
	}
	if out == nil {
		t.Fatalf("没有汇总事件：%s", buf.String())
	}
	return out
}

// TestSummarize_UsesPlatformTotals 验证汇总以平台列题接口为准：通关数与 flag 数按平台口径算，
// 不用本进程见过的响应（提交超时但已入账的、上一轮遗留的进度，本进程都没见过）。
func TestSummarize_UsesPlatformTotals(t *testing.T) {
	f := newFakeStack(t)
	f.add("a", "flag{1}", "flag{2}")
	f.add("b", "flag{3}")
	f.mutate("a", func(c *fakeChallenge) { c.correct["flag{1}"] = true })
	s := f.newSolver()
	results := []challengeResult{
		{UniqueCode: "a", Outcome: outcomeGaveUp, TotalFlags: 2},
		{UniqueCode: "b", Outcome: outcomeGaveUp, TotalFlags: 1},
	}

	var buf bytes.Buffer
	summarize(t.Context(), s, zerolog.New(&buf), results)
	ev := summaryEvent(t, &buf)
	if ev["source"] != "平台口径" || ev["challenges_total"] != 2.0 || ev["solved"] != 0.0 ||
		ev["flags_correct"] != 1.0 || ev["flags_total"] != 3.0 {
		t.Fatalf("汇总 = %v", ev)
	}

	// 平台对不上账时退回本进程所见，并写明口径。
	f.fault = func(op string, _ int) (int, string) {
		if op == "list" {
			return http.StatusServiceUnavailable, codeResourceUnavailable
		}
		return 0, ""
	}
	buf.Reset()
	summarize(t.Context(), s, zerolog.New(&buf), results)
	ev = summaryEvent(t, &buf)
	if ev["source"] != "本进程所见" || ev["challenges_total"] != 2.0 || ev["flags_total"] != 3.0 {
		t.Fatalf("对不上账时的汇总 = %v", ev)
	}
}
