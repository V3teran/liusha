package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// clearEnv 把适配器读的全部环境变量清空：宿主环境里若留着同名变量，测试的缺省值断言就不成立。
func clearEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"BENCHMARK_BASE_URL", "BENCHMARK_TOKEN", "LIUSHA_ADMIN_INITIAL_PASSWORD",
		"LIUSHA_TSB_MODE", "LIUSHA_TSB_TOTAL_SECONDS", "LIUSHA_TSB_LLM_BASE_URL", "LIUSHA_TSB_LLM_API_KEY",
		"LIUSHA_TSB_LLM_MODEL", "LIUSHA_TSB_LLM_PROTOCOL", "LIUSHA_TSB_LLM_CONTEXT_WINDOW", "LIUSHA_TSB_LLM_MAX_TOKENS",
		"LIUSHA_TSB_LLM_REASONING_EFFORT", "LIUSHA_TSB_LLM_CONCURRENCY", "LIUSHA_TSB_LLM_VISION",
		"LIUSHA_TSB_FLAG_RE", "LIUSHA_TSB_ONLY", "LIUSHA_TSB_PROBE_URL", "LIUSHA_TSB_API_BASE",
		"LIUSHA_TSB_USER", "LIUSHA_TSB_PASS", "LIUSHA_TSB_POLL_SECONDS", "LIUSHA_TSB_IDLE_SECONDS",
		"LIUSHA_TSB_DEADLINE_STANDARD_SECONDS", "LIUSHA_TSB_DEADLINE_EXTENDED_SECONDS",
		"LIUSHA_TSB_DEADLINE_DEEP_SECONDS",
	} {
		t.Setenv(k, "")
	}
}

// hostedConfig 是指向假服务端的托管模式配置。预检地址故意指向一个连不上的端口：托管模式
// 不该去碰它，一旦碰了整轮会当场失败。
func hostedConfig(t *testing.T, f *fakeStack) config {
	t.Helper()
	// 模型接入失败后的重试间隔压到毫秒级：测试不真的等。
	old := modelRetryWait
	modelRetryWait = time.Millisecond
	t.Cleanup(func() { modelRetryWait = old })
	return config{
		benchBase: f.srv.URL, benchToken: "tok",
		probeURL:   "http://127.0.0.1:1",
		liushaBase: f.srv.URL, liushaUser: "admin", liushaPass: "pw",
		concurrency: 1, pollInterval: time.Millisecond, idleWindow: time.Second,
		deadlineStandard: 5 * time.Second, deadlineExtended: 5 * time.Second, deadlineDeep: 5 * time.Second,
		hosted: true, totalBudget: time.Hour,
		llm: llmSetup{
			baseURL: "http://api.example.com" + gatewaySuffix + "/v1",
			apiKey:  "sk-test", model: "m", protocol: protocolOpenAIChat,
		},
	}
}

// solvable 让假服务端里的一道题可解：台账里有一条坐实的 flag，任务随后自然收敛。
func solvable(f *fakeStack, code, flag string) {
	f.add(code, flag)
	f.findingsFn = func(string, int) []findingRow { return []findingRow{flagged(1, flag)} }
	f.statusFn = func(string, int) taskStatusResp { return settled(endingConverged) }
}

// TestRun_HostedBootstrapsModelAndSolves 验证托管模式整轮：不做 VPN 预检、等 liusha 就绪后登录、
// 实测并接好模型（按实测画像回填鉴权方式与输出上限字段）、缺省模型池只放它，然后解题、提交、
// 关靶场。
func TestRun_HostedBootstrapsModelAndSolves(t *testing.T) {
	f := newFakeStack(t)
	solvable(f, "web_01", "flag{abc}")

	if err := run(t.Context(), hostedConfig(t, f), zerolog.Nop()); err != nil {
		t.Fatalf("run: %v", err)
	}

	diagnoses, saved, set, cleared := f.modelCalls()
	want := hostedConfig(t, f).llm
	if len(diagnoses) != 1 || diagnoses[0].BaseURL != want.baseURL || diagnoses[0].APIKey != want.apiKey ||
		diagnoses[0].DefaultModel != want.model || diagnoses[0].Type != want.protocol {
		t.Fatalf("应以填的配置实测模型服务，diagnoses=%+v", diagnoses)
	}
	if len(saved) != 1 {
		t.Fatalf("应保存一个 provider，saved=%+v", saved)
	}
	got := saved[0]
	if got.Code != providerCode || got.BaseURL != want.baseURL || got.APIKey != want.apiKey || !got.Enabled ||
		!got.SupportsTools || got.SupportsVision {
		t.Fatalf("provider 保存内容不对：%+v", got)
	}
	if got.AuthScheme != "bearer" || got.OutputLimitParam != "max_tokens" {
		t.Fatalf("鉴权方式与输出上限字段应取实测结果：%+v", got)
	}
	if !slices.Equal(set, []string{defaultPoolRole}) || len(cleared) != 0 {
		t.Fatalf("只应设置缺省模型池：set=%v cleared=%v", set, cleared)
	}
	if members := f.poolOf(defaultPoolRole); len(members) != 1 || members[0].ProviderCode != providerCode || members[0].Tier != 1 {
		t.Fatalf("缺省模型池=%v", members)
	}

	starts, closes, submits, controls, goals := f.snapshot()
	if !slices.Equal(starts, []string{"web_01"}) || !slices.Equal(closes, []string{"web_01"}) ||
		!slices.Equal(submits, []string{"flag{abc}"}) || len(goals) != 1 {
		t.Fatalf("starts=%v closes=%v submits=%v goals=%v", starts, closes, submits, goals)
	}
	if len(controls) != 0 {
		t.Fatalf("已自然收敛的通关任务不应被终止，controls=%v", controls)
	}
	if f.logins != 1 {
		t.Fatalf("应登录一次，logins=%d", f.logins)
	}
}

// TestRun_HostedUpdatesProviderAndClearsForeignPools 验证重启后的幂等：已存在的 provider 走更新
// 而不是新建；指向别的 provider 的角色池被清掉（否则任务会悄悄用别的模型）；已经只含自己的
// 角色池不动。
func TestRun_HostedUpdatesProviderAndClearsForeignPools(t *testing.T) {
	f := newFakeStack(t)
	f.providers[providerCode] = providerBody{Code: providerCode, DisplayName: providerName, APIKey: "old"}
	f.pools["planner"] = []poolMember{{ProviderCode: "other", Tier: 1}}
	f.pools["evaluator"] = []poolMember{{ProviderCode: providerCode, Tier: 2}}
	f.pools[defaultPoolRole] = []poolMember{{ProviderCode: "other", Tier: 1}}

	if err := run(t.Context(), hostedConfig(t, f), zerolog.Nop()); err != nil {
		t.Fatalf("run: %v", err)
	}
	_, saved, _, cleared := f.modelCalls()
	if len(saved) != 1 || saved[0].APIKey != "sk-test" {
		t.Fatalf("应整份更新既有 provider（密钥换成新的），saved=%+v", saved)
	}
	if !slices.Equal(cleared, []string{"planner"}) {
		t.Fatalf("只应清掉指向别人的角色池，cleared=%v", cleared)
	}
	if members := f.poolOf("planner"); len(members) != 0 {
		t.Fatalf("planner 池应已清空：%v", members)
	}
	if members := f.poolOf("evaluator"); len(members) != 1 || members[0].ProviderCode != providerCode {
		t.Fatalf("已只含自己的角色池不应动：%v", members)
	}
	if members := f.poolOf(defaultPoolRole); len(members) != 1 || members[0].ProviderCode != providerCode || members[0].Tier != 1 {
		t.Fatalf("缺省模型池=%v", members)
	}
}

// TestRun_HostedStopsLeftoverTasks 验证开场先停掉上一轮遗留的进行中任务，再派发新题：遗留的
// 任务会被运行恢复器续跑，不停掉就与新任务并存（同一道题两个任务）。
func TestRun_HostedStopsLeftoverTasks(t *testing.T) {
	f := newFakeStack(t)
	f.activeTasks = []string{"old-1", "old-2"}
	solvable(f, "web_01", "flag{abc}")

	if err := run(t.Context(), hostedConfig(t, f), zerolog.Nop()); err != nil {
		t.Fatalf("run: %v", err)
	}
	_, _, submits, controls, _ := f.snapshot()
	if len(controls) != 2 || !strings.HasPrefix(controls[0], "old-1:") || !strings.HasPrefix(controls[1], "old-2:") ||
		!strings.Contains(controls[0], `"stop"`) || !strings.Contains(controls[1], `"stop"`) {
		t.Fatalf("两个遗留任务都应先被停掉，controls=%v", controls)
	}
	if !slices.Equal(submits, []string{"flag{abc}"}) {
		t.Fatalf("清场后应照常解题，submits=%v", submits)
	}
	// 开场按进行中筛一次、不带名称（全部遗留任务）；收尾清场按本适配器的批次名称前缀筛一次。
	q := f.taskListCalls()
	if len(q) != 2 || q[0] != "status=active&size="+strconv.Itoa(activeTaskPageSize) ||
		q[1] != "status=active&size="+strconv.Itoa(activeTaskPageSize)+"&search=TSecBench+" {
		t.Fatalf("列任务的查询串不对：%v", q)
	}
}

// TestRun_HostedToleratesLeftoverStopFailure 验证个别遗留任务停不掉（500）只记日志、照常开跑；
// 已是终态（409）不算失败。
func TestRun_HostedToleratesLeftoverStopFailure(t *testing.T) {
	f := newFakeStack(t)
	f.activeTasks = []string{"stuck", "done"}
	f.controlStatus = map[string]int{"stuck": http.StatusInternalServerError, "done": http.StatusConflict}
	solvable(f, "web_01", "flag{abc}")

	if err := run(t.Context(), hostedConfig(t, f), zerolog.Nop()); err != nil {
		t.Fatalf("个别遗留任务停不掉不应让整场作废：%v", err)
	}
	if _, _, submits, _, _ := f.snapshot(); !slices.Equal(submits, []string{"flag{abc}"}) {
		t.Fatalf("应照常解题，submits=%v", submits)
	}
}

// TestRun_HostedFailsWhenLeftoverListFails 验证列不出遗留任务即终止：看不见上一轮留下了什么
// 就开跑，等于默认它没有遗留。
func TestRun_HostedFailsWhenLeftoverListFails(t *testing.T) {
	f := newFakeStack(t)
	f.taskListStatus = http.StatusInternalServerError
	f.add("web_01", "flag{x}")

	err := run(t.Context(), hostedConfig(t, f), zerolog.Nop())
	if err == nil || !strings.Contains(err.Error(), "清理上一轮遗留的任务") {
		t.Fatalf("err=%v", err)
	}
	if starts, _, _, _, _ := f.snapshot(); len(starts) != 0 {
		t.Fatalf("没清场不应开始解题，starts=%v", starts)
	}
	if diagnoses, saved, _, _ := f.modelCalls(); len(diagnoses) != 0 || len(saved) != 0 {
		t.Fatalf("没清场不应去配模型：diagnoses=%d saved=%+v", len(diagnoses), saved)
	}
}

// TestRun_HostedReleasesLeftoversWhenNothingPending 验证没有待解题目时也先释放上一轮遗留的靶场：
// 上一轮可能恰好在最后一道题通关后、关靶场之前被打断，靶场还占着平台的名额。
func TestRun_HostedReleasesLeftoversWhenNothingPending(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{abc}")
	f.mutate("web_01", func(c *fakeChallenge) {
		c.correct["flag{abc}"] = true
		c.status, c.addr = statusAvailable, []string{"10.0.1.2:8080"}
	})

	if err := run(t.Context(), hostedConfig(t, f), zerolog.Nop()); err != nil {
		t.Fatalf("run: %v", err)
	}
	if _, closes, _, _, goals := f.snapshot(); !slices.Equal(closes, []string{"web_01"}) || len(goals) != 0 {
		t.Fatalf("应只释放遗留靶场、不解题：closes=%v goals=%v", closes, goals)
	}
}

// TestRun_HostedDiagnoseFailureIsFatal 验证模型服务实测一直不通即终止，并报出失败的原因：
// 托管沙箱里没有控制台，配置错了只能在这里说清。可重试的失败用尽次数后才放弃。
func TestRun_HostedDiagnoseFailureIsFatal(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{x}")
	f.diag = diagnosis{Steps: []diagnosisStep{
		{Key: "endpoint", Status: "ok"},
		{Key: "auth", Status: "fail", Detail: "鉴权失败：API Key 无效（401）"},
		{Key: "model", Status: "skip"},
	}}

	err := run(t.Context(), hostedConfig(t, f), zerolog.Nop())
	if err == nil || !strings.Contains(err.Error(), "模型服务不可用") || !strings.Contains(err.Error(), "API Key 无效") {
		t.Fatalf("应报出失败的检查项与原因，err=%v", err)
	}
	diagnoses, saved, _, _ := f.modelCalls()
	if len(diagnoses) != modelSetupAttempts {
		t.Fatalf("可重试的失败应试满 %d 次，实际 %d 次", modelSetupAttempts, len(diagnoses))
	}
	if len(saved) != 0 {
		t.Fatalf("实测不通不应保存 provider：%+v", saved)
	}
	if starts, _, _, _, _ := f.snapshot(); len(starts) != 0 {
		t.Fatalf("模型没配好不应开始解题，starts=%v", starts)
	}
}

// TestRun_HostedRetriesTransientModelFailure 验证网关暂时限流时隔一会儿再试、随后接通继续跑：
// 一整场评测跑几小时，开场一次抖动不该让整场作废。
func TestRun_HostedRetriesTransientModelFailure(t *testing.T) {
	f := newFakeStack(t)
	solvable(f, "web_01", "flag{abc}")
	f.diagFailures = 2

	if err := run(t.Context(), hostedConfig(t, f), zerolog.Nop()); err != nil {
		t.Fatalf("重试后应接通：%v", err)
	}
	diagnoses, saved, _, _ := f.modelCalls()
	if len(diagnoses) != 3 || len(saved) != 1 {
		t.Fatalf("应实测 3 次、保存 1 次：diagnoses=%d saved=%d", len(diagnoses), len(saved))
	}
	if _, _, submits, _, _ := f.snapshot(); !slices.Equal(submits, []string{"flag{abc}"}) {
		t.Fatalf("接通后应继续解题，submits=%v", submits)
	}
}

// TestRun_HostedRejectsModelWithoutToolCalls 验证模型不支持工具调用即终止（不重试）：四个智能体
// 全靠工具调用工作，这样的模型跑起来只会空转。
func TestRun_HostedRejectsModelWithoutToolCalls(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{x}")
	noTools := false
	f.diag = diagnosis{
		OK:      true,
		BaseURL: hostedConfig(t, f).llm.baseURL,
		Profile: &diagnosisProfile{AuthScheme: "bearer", OutputLimitParam: "max_tokens", SupportsTools: &noTools},
	}
	err := run(t.Context(), hostedConfig(t, f), zerolog.Nop())
	if err == nil || !strings.Contains(err.Error(), "工具调用") {
		t.Fatalf("err=%v", err)
	}
	if diagnoses, saved, _, _ := f.modelCalls(); len(diagnoses) != 1 || len(saved) != 0 {
		t.Fatalf("配置本身的问题不应重试、不应保存：diagnoses=%d saved=%+v", len(diagnoses), saved)
	}
}

// TestRun_HostedStopsAtDeadline 验证总时限到点正常收尾：不再派发新题，在途的停任务、关靶场，
// 汇总后以成功退出（run 返回 nil）。
func TestRun_HostedStopsAtDeadline(t *testing.T) {
	f := newFakeStack(t)
	f.add("web_01", "flag{x}")
	// 一直有进展、任务不结束、也没有 flag：只能靠总时限收尾。
	cfg := hostedConfig(t, f)
	cfg.totalBudget = wrapUp + 300*time.Millisecond

	started := time.Now()
	if err := run(t.Context(), cfg, zerolog.Nop()); err != nil {
		t.Fatalf("到点应正常收尾，err=%v", err)
	}
	// 单题轮询上限是 5 秒：总时限（0.3 秒后）先到才说明留出的收尾时间真的生效了。
	if d := time.Since(started); d > 2*time.Second {
		t.Fatalf("总时限应在单题上限之前到点，实际耗时 %s", d)
	}
	starts, closes, _, controls, _ := f.snapshot()
	if !slices.Equal(starts, []string{"web_01"}) || !slices.Equal(closes, []string{"web_01"}) {
		t.Fatalf("starts=%v closes=%v", starts, closes)
	}
	if len(controls) != 1 || !strings.Contains(controls[0], `"stop"`) {
		t.Fatalf("在途任务应被终止，controls=%v", controls)
	}
}

// TestRun_LocalStillPrechecks 验证本地模式照旧先做 VPN 预检：不通即终止，不登录、不配模型。
func TestRun_LocalStillPrechecks(t *testing.T) {
	f := newFakeStack(t)
	cfg := hostedConfig(t, f)
	cfg.hosted, cfg.totalBudget, cfg.llm = false, 0, llmSetup{}

	err := run(t.Context(), cfg, zerolog.Nop())
	if err == nil || !strings.Contains(err.Error(), "VPN") {
		t.Fatalf("err=%v", err)
	}
	if f.logins != 0 {
		t.Fatalf("预检不过不应登录，logins=%d", f.logins)
	}
	if diagnoses, _, _, _ := f.modelCalls(); len(diagnoses) != 0 {
		t.Fatalf("本地模式不配模型，diagnoses=%+v", diagnoses)
	}
}

// TestRun_LocalLeavesOtherTasksAlone 验证本地模式不做开场清场：本机的 liusha 可能同时在跑
// 别人的任务，只做 VPN 预检、列题、解题。
func TestRun_LocalLeavesOtherTasksAlone(t *testing.T) {
	f := newFakeStack(t)
	f.activeTasks = []string{"someone-elses"}
	solvable(f, "web_01", "flag{abc}")
	cfg := hostedConfig(t, f)
	cfg.hosted, cfg.totalBudget, cfg.llm = false, 0, llmSetup{}
	cfg.probeURL = serve(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	if err := run(t.Context(), cfg, zerolog.Nop()); err != nil {
		t.Fatalf("run: %v", err)
	}
	// 本地模式不做开场清场；收尾只按本适配器的批次名称前缀列一次任务，别人的任务一个都不停。
	for _, q := range f.taskListCalls() {
		if !strings.Contains(q, "search=TSecBench+") {
			t.Fatalf("本地模式不应按进行中列全部任务：%v", q)
		}
	}
	if _, _, submits, controls, _ := f.snapshot(); !slices.Equal(submits, []string{"flag{abc}"}) || len(controls) != 0 {
		t.Fatalf("submits=%v controls=%v", submits, controls)
	}
}

// TestConfigureModel_Suggestion 验证实测给出的「换个写法能通」：同协议换地址的按它保存，
// 换协议的不替人做主（报出来让人改 LIUSHA_TSB_LLM_PROTOCOL）。
func TestConfigureModel_Suggestion(t *testing.T) {
	f := newFakeStack(t)
	llm := hostedConfig(t, f).llm
	f.diag = diagnosis{
		OK:      true,
		BaseURL: llm.baseURL,
		Profile: &diagnosisProfile{AuthScheme: "x-api-key", OutputLimitParam: "max_output_tokens"},
		Suggestion: &diagnosisSuggestion{
			Type: llm.protocol, BaseURL: llm.baseURL + "/v1",
			Reason: "当前地址请求 404，补上版本段后可用",
		},
	}
	if err := configureModel(t.Context(), f.newSolver().liusha, llm, zerolog.Nop()); err != nil {
		t.Fatalf("同协议的建议应采纳：%v", err)
	}
	if _, saved, _, _ := f.modelCalls(); len(saved) != 1 || saved[0].BaseURL != llm.baseURL+"/v1" {
		t.Fatalf("应按实测打通的地址保存：%+v", saved)
	}

	f2 := newFakeStack(t)
	f2.diag = diagnosis{
		OK:      true,
		BaseURL: llm.baseURL,
		Profile: &diagnosisProfile{AuthScheme: "bearer", OutputLimitParam: "max_tokens"},
		Suggestion: &diagnosisSuggestion{
			Type: protocolAnthropic, BaseURL: llm.baseURL, Reason: "该地址按 Anthropic Messages 协议可用",
		},
	}
	err := configureModel(t.Context(), f2.newSolver().liusha, llm, zerolog.Nop())
	if err == nil || !strings.Contains(err.Error(), "LIUSHA_TSB_LLM_PROTOCOL") {
		t.Fatalf("换协议的建议不应自动采纳，err=%v", err)
	}
	if _, saved, _, _ := f2.modelCalls(); len(saved) != 0 {
		t.Fatalf("不应保存 provider：%+v", saved)
	}
}

// TestConfigureModel_RetriesLiushaSideFailure 验证 liusha 侧暂时不可用（读 provider 时 500）
// 算可重试：开场一次抖动不该让整场作废。
func TestConfigureModel_RetriesLiushaSideFailure(t *testing.T) {
	f := newFakeStack(t)
	llm := hostedConfig(t, f).llm
	f.providerGetStatus = func(call int) int {
		if call == 1 {
			return http.StatusInternalServerError
		}
		return 0
	}
	if err := setupModel(t.Context(), f.newSolver().liusha, llm, zerolog.Nop()); err != nil {
		t.Fatalf("第二次应接通：%v", err)
	}
	diagnoses, saved, _, _ := f.modelCalls()
	if len(diagnoses) != 2 || len(saved) != 1 {
		t.Fatalf("应实测 2 次、保存 1 次：diagnoses=%d saved=%d", len(diagnoses), len(saved))
	}
}

// TestConfigureModel_NonRetryableOnBadRequest 验证 liusha 侧回 4xx（请求本身不对）不重试：
// 重试只会白等。
func TestConfigureModel_NonRetryableOnBadRequest(t *testing.T) {
	f := newFakeStack(t)
	llm := hostedConfig(t, f).llm
	f.providerGetStatus = func(int) int { return http.StatusBadRequest }

	err := setupModel(t.Context(), f.newSolver().liusha, llm, zerolog.Nop())
	if err == nil || !strings.Contains(err.Error(), "读 provider") {
		t.Fatalf("err=%v", err)
	}
	if diagnoses, _, _, _ := f.modelCalls(); len(diagnoses) != 1 {
		t.Fatalf("不应重试，diagnoses=%d", len(diagnoses))
	}
}

// setHostedEnv 设好托管模式的环境（评测变量与模型三项齐全），overrides 覆盖其中的值；
// 其它变量先清空，宿主环境里留着同名变量时测试的缺省值断言不成立。
func setHostedEnv(t *testing.T, overrides map[string]string) {
	t.Helper()
	clearEnv(t)
	for k, v := range overrides {
		t.Setenv(k, v)
	}
	for k, v := range map[string]string{
		"BENCHMARK_BASE_URL": "http://b", "BENCHMARK_TOKEN": "tok", "LIUSHA_TSB_PASS": "pw",
		"LIUSHA_TSB_MODE":         modeHosted,
		"LIUSHA_TSB_LLM_BASE_URL": "http://api.example.com" + gatewaySuffix + "/v1",
		"LIUSHA_TSB_LLM_API_KEY":  "k",
		"LIUSHA_TSB_LLM_MODEL":    "m",
	} {
		if _, ok := overrides[k]; !ok {
			t.Setenv(k, v)
		}
	}
}

// TestLoadConfig_HostedRequiresModelConfig 验证托管模式下模型三项缺一不可，并报出缺的是哪个。
func TestLoadConfig_HostedRequiresModelConfig(t *testing.T) {
	for _, missing := range []string{"LIUSHA_TSB_LLM_BASE_URL", "LIUSHA_TSB_LLM_API_KEY", "LIUSHA_TSB_LLM_MODEL"} {
		t.Run("缺 "+missing, func(t *testing.T) {
			setHostedEnv(t, map[string]string{missing: ""})
			if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), missing) {
				t.Fatalf("应报出缺 %s，err=%v", missing, err)
			}
		})
	}
}

// TestLoadConfig_HostedDefaults 验证没填的项取缺省：总时限 8 小时、OpenAI Chat Completions 协议，
// 整数项不填就不带进请求（由 liusha 取缺省）。
func TestLoadConfig_HostedDefaults(t *testing.T) {
	setHostedEnv(t, nil)
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.hosted || cfg.totalBudget != defaultTotalSeconds*time.Second ||
		cfg.llm.protocol != protocolOpenAIChat || cfg.llm.concurrency != nil || cfg.llm.contextWindow != 0 ||
		cfg.llm.maxTokens != 0 || cfg.llm.vision || cfg.llm.reasoningEffort != "" {
		t.Fatalf("cfg=%+v", cfg)
	}
}

// TestLoadConfig_HostedAllFields 验证填了的项原样生效（含并发上限 0 = 不限，要与「没填」分开）。
func TestLoadConfig_HostedAllFields(t *testing.T) {
	setHostedEnv(t, map[string]string{
		"LIUSHA_TSB_LLM_PROTOCOL":         protocolAnthropic,
		"LIUSHA_TSB_LLM_CONTEXT_WINDOW":   "200000",
		"LIUSHA_TSB_LLM_MAX_TOKENS":       "8192",
		"LIUSHA_TSB_LLM_REASONING_EFFORT": "high",
		"LIUSHA_TSB_LLM_CONCURRENCY":      "0",
		"LIUSHA_TSB_LLM_VISION":           "1",
		"LIUSHA_TSB_TOTAL_SECONDS":        "3600",
	})
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.totalBudget != time.Hour || cfg.llm.protocol != protocolAnthropic || cfg.llm.contextWindow != 200000 ||
		cfg.llm.maxTokens != 8192 || cfg.llm.reasoningEffort != "high" || !cfg.llm.vision ||
		cfg.llm.concurrency == nil || *cfg.llm.concurrency != 0 {
		t.Fatalf("cfg=%+v", cfg)
	}
}

// TestLoadConfig_HostedRejectsBadValues 验证模式、协议、思考深度、开关与整数写错都报错，
// 不悄悄回退缺省。
func TestLoadConfig_HostedRejectsBadValues(t *testing.T) {
	for _, bad := range [][2]string{
		{"LIUSHA_TSB_MODE", "cloud"},
		{"LIUSHA_TSB_LLM_PROTOCOL", "grpc"},
		{"LIUSHA_TSB_LLM_REASONING_EFFORT", "ultra"},
		{"LIUSHA_TSB_LLM_VISION", "yes"},
		{"LIUSHA_TSB_LLM_CONTEXT_WINDOW", "0"},
		{"LIUSHA_TSB_LLM_MAX_TOKENS", "x"},
		{"LIUSHA_TSB_LLM_CONCURRENCY", "-1"},
		{"LIUSHA_TSB_TOTAL_SECONDS", "300"},
	} {
		t.Run(bad[0]+"="+bad[1], func(t *testing.T) {
			setHostedEnv(t, map[string]string{bad[0]: bad[1]})
			if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), bad[0]) {
				t.Fatalf("%s=%s 应报错，err=%v", bad[0], bad[1], err)
			}
		})
	}
}

// TestLoadConfig_LocalIgnoresModelConfig 验证本地模式不读模型配置、也没有总时限。
func TestLoadConfig_LocalIgnoresModelConfig(t *testing.T) {
	setHostedEnv(t, map[string]string{"LIUSHA_TSB_MODE": modeLocal})
	cfg, err := loadConfig()
	if err != nil || cfg.hosted || cfg.totalBudget != 0 {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
}

// TestWaitForAPI 验证等 liusha 就绪：前两次 503、第三次 200 算就绪；一直不就绪超时报错；
// 上下文取消时立刻退出。
func TestWaitForAPI(t *testing.T) {
	var calls atomic.Int32
	ready := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	if err := waitForAPI(t.Context(), ready+"/", 10*time.Second); err != nil {
		t.Fatalf("第三次应就绪：%v", err)
	}
	if calls.Load() != 3 {
		t.Fatalf("calls=%d", calls.Load())
	}

	down := serve(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
	if err := waitForAPI(t.Context(), down, 50*time.Millisecond); err == nil || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("err=%v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := waitForAPI(ctx, down, time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
}

// TestLiushaClient_StatusErrorIsTyped 验证 liusha 接口的非 2xx 响应带着状态码（供调用方按语义
// 分类），错误文本不变。
func TestLiushaClient_StatusErrorIsTyped(t *testing.T) {
	url := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"LLM 未配置"}`))
	})
	c := &liushaClient{base: url, session: &http.Cookie{Name: liushaSessionCookie, Value: "s"}, client: http.DefaultClient}
	_, err := c.createTask(t.Context(), "t", "brief")
	if !hasStatus(err, http.StatusBadRequest) || hasStatus(err, http.StatusConflict) {
		t.Fatalf("应认出 400：%v", err)
	}
	if !strings.Contains(err.Error(), "HTTP 400") || !strings.Contains(err.Error(), "LLM 未配置") {
		t.Fatalf("错误文本应不变：%v", err)
	}
}

// TestWarnIfNotPlatformGateway 验证只有平台网关地址（http、域名以 .tsecbench.gw 结尾）不告警，
// 且日志里不出现地址里的账号密码与查询串（那里可能带着密钥）。
func TestWarnIfNotPlatformGateway(t *testing.T) {
	warned := func(raw string) (bool, string) {
		var buf bytes.Buffer
		warnIfNotPlatformGateway(raw, zerolog.New(&buf))
		return strings.Contains(buf.String(), "平台网关"), buf.String()
	}
	if ok, _ := warned("http://api.example.com" + gatewaySuffix + "/v1"); ok {
		t.Fatal("平台网关地址不应告警")
	}
	for _, raw := range []string{
		"https://api.example.com" + gatewaySuffix + "/v1", // 网关只讲 http
		"https://api.example.com/v1",
		"http://127.0.0.1:8599",
	} {
		if ok, _ := warned(raw); !ok {
			t.Fatalf("%s 应告警", raw)
		}
	}
	_, log := warned("https://user:pass@api.example.com/v1?api_key=sk-secret")
	if strings.Contains(log, "sk-secret") || strings.Contains(log, "pass") {
		t.Fatalf("日志里出现了地址里的凭据：%s", log)
	}
	if !strings.Contains(log, "https://api.example.com/v1") {
		t.Fatalf("日志应保留协议、主机与路径：%s", log)
	}
}
