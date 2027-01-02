package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog"
)

// 托管模式：平台沙箱里的镜像启动后自动开始解题（入口见 deployments/single-lite/entrypoint.sh）。
// 与本地模式的三处不同：
//   - 不做 VPN 预检：沙箱本身就在靶场网络里
//   - 等 liusha 就绪再登录，并自举模型接入——托管沙箱不能访问公网，模型调用只走平台网关
//   - 整个跑分有总时限，到点收尾退出

// 模型服务的三种协议，取值与 liusha 的 provider 协议一致。适配器不引用 liusha 的业务包，
// 这里各记一份；liusha 侧不接受清单之外的取值，配错会在实测那一步如实报出来。
const (
	protocolOpenAIChat      = "openai_chat_completions"
	protocolOpenAIResponses = "openai_responses"
	protocolAnthropic       = "anthropic_messages"
)

var protocols = []string{protocolOpenAIChat, protocolOpenAIResponses, protocolAnthropic}

// reasoningEfforts 是思考深度的取值；不设置（空串）表示按模型自己的默认。
var reasoningEfforts = []string{"low", "medium", "high", "max"}

const (
	// providerCode 是托管模式自建 provider 的固定标识：重启后按它整份更新，不另起一行。
	providerCode = "tsecbench"
	// providerName 是它在控制台里的显示名称。
	providerName = "TSecBench 托管网关"
	// defaultPoolRole 是缺省模型池的角色名：没配自己那份池的调用者角色都落在它上面。
	defaultPoolRole = "default"
	// gatewaySuffix 是平台网关域名的后缀（原域名后追加）。
	gatewaySuffix = ".tsecbench.gw"
)

// llmSetup 是托管模式要接入的模型服务：平台网关的地址、密钥、模型名与协议。
// 整数项为 0、指针为 nil 表示不填，由 liusha 取缺省。
type llmSetup struct {
	baseURL         string
	apiKey          string
	model           string
	protocol        string
	reasoningEffort string
	vision          bool
	contextWindow   int
	maxTokens       int
	concurrency     *int
}

// loadLLMSetup 读取模型配置。地址、密钥、模型名缺一不可：托管沙箱里没有控制台，缺了只能
// 在启动时就说清缺哪个。
func loadLLMSetup() (llmSetup, error) {
	s := llmSetup{
		baseURL:         strings.TrimSpace(os.Getenv("LIUSHA_TSB_LLM_BASE_URL")),
		apiKey:          os.Getenv("LIUSHA_TSB_LLM_API_KEY"),
		model:           strings.TrimSpace(os.Getenv("LIUSHA_TSB_LLM_MODEL")),
		protocol:        envOr("LIUSHA_TSB_LLM_PROTOCOL", protocolOpenAIChat),
		reasoningEffort: strings.TrimSpace(os.Getenv("LIUSHA_TSB_LLM_REASONING_EFFORT")),
	}
	var missing []string
	if s.baseURL == "" {
		missing = append(missing, "LIUSHA_TSB_LLM_BASE_URL")
	}
	if s.apiKey == "" {
		missing = append(missing, "LIUSHA_TSB_LLM_API_KEY")
	}
	if s.model == "" {
		missing = append(missing, "LIUSHA_TSB_LLM_MODEL")
	}
	if len(missing) > 0 {
		return s, fmt.Errorf("托管模式缺少模型配置：%s（填在平台页面的环境变量里）", strings.Join(missing, "、"))
	}
	if !slices.Contains(protocols, s.protocol) {
		return s, fmt.Errorf("LIUSHA_TSB_LLM_PROTOCOL=%q 不认识的协议（应为 %s）", s.protocol, strings.Join(protocols, " / "))
	}
	if s.reasoningEffort != "" && !slices.Contains(reasoningEfforts, s.reasoningEffort) {
		return s, fmt.Errorf("LIUSHA_TSB_LLM_REASONING_EFFORT=%q 不认识的档位（应为 %s 之一或不设置）",
			s.reasoningEffort, strings.Join(reasoningEfforts, " / "))
	}
	var err error
	if s.vision, err = envBool("LIUSHA_TSB_LLM_VISION"); err != nil {
		return s, err
	}
	if s.contextWindow, _, err = envOptionalInt("LIUSHA_TSB_LLM_CONTEXT_WINDOW", 1); err != nil {
		return s, err
	}
	if s.maxTokens, _, err = envOptionalInt("LIUSHA_TSB_LLM_MAX_TOKENS", 1); err != nil {
		return s, err
	}
	if n, set, err := envOptionalInt("LIUSHA_TSB_LLM_CONCURRENCY", 0); err != nil {
		return s, err
	} else if set {
		s.concurrency = &n
	}
	return s, nil
}

// envOptionalInt 读取可空的整数环境变量：未设置返回 (0, false)；设置了但不是不小于 min 的
// 整数则报错，不悄悄回退缺省。
func envOptionalInt(key string, min int) (int, bool, error) {
	v := os.Getenv(key)
	if v == "" {
		return 0, false, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < min {
		return 0, false, fmt.Errorf("%s 须为不小于 %d 的整数，当前为 %q", key, min, v)
	}
	return n, true, nil
}

// envBool 读取开关型环境变量：未设置、0、false 为关；1、true 为开；其余报错。
func envBool(key string) (bool, error) {
	switch os.Getenv(key) {
	case "", "0", "false":
		return false, nil
	case "1", "true":
		return true, nil
	}
	return false, fmt.Errorf("%s 须为 0 / 1 / false / true，当前为 %q", key, os.Getenv(key))
}

// waitForAPI 等 liusha 的 /healthz 起来。托管镜像里适配器与 liusha serve 同时启动，serve 要
// 先迁移数据库、建管理员，起来之前登录必然失败。
func waitForAPI(ctx context.Context, base string, timeout time.Duration) error {
	client := &http.Client{Timeout: 5 * time.Second}
	url := strings.TrimRight(base, "/") + "/healthz"
	deadline := time.Now().Add(timeout)
	var last error
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return fmt.Errorf("构造健康检查请求: %w", err)
		}
		resp, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			last = fmt.Errorf("HTTP %d", resp.StatusCode)
		} else {
			last = err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("等待 liusha 就绪超时（%s）：%w", timeout, last)
		}
		wait := min(2*time.Second, time.Until(deadline))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

// warnIfNotPlatformGateway 提示模型地址不是平台网关：托管沙箱不能访问公网，直连原地址必然失败。
// 只提示，不拦——本地用它做联调时地址本来就不是网关。
func warnIfNotPlatformGateway(raw string, logger zerolog.Logger) {
	u, err := url.Parse(raw)
	if err == nil && u.Scheme == "http" && strings.HasSuffix(u.Hostname(), gatewaySuffix) {
		return
	}
	logger.Warn().Str("base_url", safeURL(raw)).
		Msg("模型地址不是平台网关（应为 http://<原域名>" + gatewaySuffix + "/…）：托管沙箱不能访问公网，直连原地址会失败")
}

// safeURL 只留协议、主机与路径：账号密码、查询串里可能带着密钥（?api_key=…），不进日志与报错。
func safeURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	return u.Scheme + "://" + u.Host + u.Path
}

// configureModel 把模型接入配好并核对：实测模型服务 → 保存 provider（按实测结果回填鉴权方式与
// 输出上限字段）→ 缺省模型池只放它 → 清掉指向别的 provider 的角色池 → 读回确认每个角色都落在
// 它上面。全部经 liusha 的公开接口，与控制台「模型」页是同一组操作；重启后按固定标识整份更新。
//
// 实测不通即致命：托管沙箱里没有控制台，配置错了只能在这里说清是哪一项。「没打通」与「liusha
// 侧暂时不可用」标成可重试（网关限流、刚启动时的抖动），交给 setupModel 再试。
func configureModel(ctx context.Context, lc *liushaClient, llm llmSetup, logger zerolog.Logger) error {
	diag, err := lc.diagnoseProvider(ctx, providerBody{
		Type: llm.protocol, BaseURL: llm.baseURL, DefaultModel: llm.model,
		APIKey: llm.apiKey, ReasoningEffort: llm.reasoningEffort,
	})
	if err != nil {
		return &retryableError{fmt.Errorf("实测模型服务: %w", err)}
	}
	if !diag.OK || diag.Profile == nil {
		reason := failedSteps(diag)
		if s := diag.Suggestion; s != nil {
			reason += fmt.Sprintf("；换个写法能通：%s（%s %s）", s.Reason, s.Type, safeURL(s.BaseURL))
		}
		return &retryableError{fmt.Errorf("模型服务不可用（%s，模型 %s）：%s", safeURL(llm.baseURL), llm.model, reason)}
	}
	switch {
	case diag.Profile.SupportsTools != nil && !*diag.Profile.SupportsTools:
		return fmt.Errorf("模型 %s 不支持工具调用：四个智能体全靠工具调用工作，请换一个支持工具调用的模型", llm.model)
	case diag.Profile.SupportsTools == nil:
		logger.Warn().Msg("工具调用未能实测判定，按支持处理")
	}

	baseURL := diag.BaseURL
	if s := diag.Suggestion; s != nil {
		if s.Type != llm.protocol {
			return fmt.Errorf("该地址按 %s 协议可用（%s）：把 LIUSHA_TSB_LLM_PROTOCOL 改成它再试", s.Type, s.Reason)
		}
		baseURL = s.BaseURL
		logger.Warn().Str("base_url", safeURL(baseURL)).Msg("实测打通的地址与填的不同，按实测结果保存")
	}

	body := providerBody{
		Code: providerCode, Type: llm.protocol, BaseURL: baseURL, DefaultModel: llm.model, APIKey: llm.apiKey,
		AuthScheme: diag.Profile.AuthScheme, OutputLimitParam: diag.Profile.OutputLimitParam,
		ReasoningEffort: llm.reasoningEffort, SupportsTools: true, SupportsVision: llm.vision,
		ContextWindow: llm.contextWindow, MaxTokens: llm.maxTokens, Concurrency: llm.concurrency,
		DisplayName: providerName, Enabled: true,
	}
	exists, err := lc.providerExists(ctx, providerCode)
	if err != nil {
		return liushaSideFailure(ctx, "读 provider", err)
	}
	if err := lc.saveProvider(ctx, providerCode, exists, body); err != nil {
		return liushaSideFailure(ctx, "保存 provider", err)
	}
	if err := lc.setPool(ctx, defaultPoolRole, []poolMember{{ProviderCode: providerCode, Tier: 1}}); err != nil {
		return liushaSideFailure(ctx, "设置缺省模型池", err)
	}
	if err := routeEveryRoleTo(ctx, lc, providerCode, logger); err != nil {
		return liushaSideFailure(ctx, "核对模型池", err)
	}
	logger.Info().Str("protocol", llm.protocol).Str("base_url", safeURL(baseURL)).Str("model", llm.model).
		Bool("vision", llm.vision).Msg("✓ 模型已配置")
	// 没填的项按 liusha 的缺省处理，各自的后果不同，分开说：上下文窗口估大了会让历史涨过模型的
	// 窗口、调用被模型拒绝（运行期不会自己下调）；输出上限估大了只是开头被拒几次，运行期会
	// 自动下调并记住。
	if llm.contextWindow == 0 {
		logger.Warn().Msg("上下文窗口未填（LIUSHA_TSB_LLM_CONTEXT_WINDOW），按 liusha 的缺省上限处理：" +
			"模型的窗口比它小时，历史涨过模型的窗口后调用会被拒绝、任务随之失败——按模型的真实窗口填")
	}
	if llm.maxTokens == 0 {
		logger.Warn().Msg("单次最大输出未填（LIUSHA_TSB_LLM_MAX_TOKENS），按 liusha 的缺省上限处理：" +
			"模型嫌大时运行期自动下调并记住，按模型的真实规格填可省去开头几次被拒")
	}
	return nil
}

// liushaSideFailure 给 liusha 侧的失败定性：网络与 5xx、限流、超时、响应解不出来是暂时性的
// （这一段的写操作都是整份替换或幂等的，重做一次没有副作用），409（标识已存在之类的状态冲突）
// 重读一次状态就可能解开——都值得再试一次；其余 4xx 是请求本身不对，重试只会白等。
func liushaSideFailure(ctx context.Context, what string, err error) error {
	wrapped := fmt.Errorf("%s: %w", what, err)
	if isTransient(ctx, err) || hasStatus(err, http.StatusConflict) {
		return &retryableError{wrapped}
	}
	return wrapped
}

// routeEveryRoleTo 让每个调用者角色最终都落在这一个 provider 上：清掉指向别的 provider 的角色池
// （没配自己那份池的角色就落在缺省池上，缺省池已是这一个），最后读回核对一遍。
func routeEveryRoleTo(ctx context.Context, lc *liushaClient, code string, logger zerolog.Logger) error {
	pools, err := lc.listPools(ctx)
	if err != nil {
		return fmt.Errorf("读模型池: %w", err)
	}
	for _, p := range pools {
		if p.Role == defaultPoolRole || onlyProvider(p.Members, code) {
			continue
		}
		logger.Warn().Str("role", p.Role).Msg("清掉指向其它 provider 的角色模型池")
		if err := lc.clearPool(ctx, p.Role); err != nil {
			return fmt.Errorf("清空角色 %s 的模型池: %w", p.Role, err)
		}
	}
	pools, err = lc.listPools(ctx)
	if err != nil {
		return fmt.Errorf("读回模型池: %w", err)
	}
	for _, p := range pools {
		if p.Role == defaultPoolRole {
			if len(p.Members) != 1 || p.Members[0].ProviderCode != code || p.Members[0].Tier != 1 {
				return fmt.Errorf("缺省模型池不是只含 %s：%+v", code, p.Members)
			}
			continue
		}
		if !onlyProvider(p.Members, code) {
			return fmt.Errorf("角色 %s 的模型池仍指向其它 provider：%+v", p.Role, p.Members)
		}
	}
	return nil
}

// onlyProvider 报告这组成员是否都指向同一个 provider（空池也算：它落在缺省池上）。
func onlyProvider(members []poolMember, code string) bool {
	for _, m := range members {
		if m.ProviderCode != code {
			return false
		}
	}
	return true
}

// failedSteps 把实测结果里失败的检查项拼成一句话（每一项的原因）。失败项没有给出原因时
// 退回到检查项的名字，免得报错里只有一句「不可用」。
func failedSteps(d diagnosis) string {
	var parts []string
	for _, s := range d.Steps {
		if s.Status != "fail" {
			continue
		}
		if s.Detail != "" {
			parts = append(parts, s.Detail)
		} else {
			parts = append(parts, s.Key+" 未通过")
		}
	}
	if len(parts) == 0 {
		return "实测未打通"
	}
	return strings.Join(parts, "；")
}

// retryableError 标出「可能只是暂时没通、值得再试一次」的失败（网关限流、liusha 刚启动时的抖动）。
type retryableError struct{ err error }

func (e *retryableError) Error() string { return e.err.Error() }
func (e *retryableError) Unwrap() error { return e.err }

// modelSetupAttempts 与 modelRetryWait 是模型接入的重试次数与间隔：一整场托管评测跑几小时，
// 开场一次网关抖动就整场作废不划算；配置真错了（密钥无效、模型不支持工具调用）重试不重试
// 都只是多等几十秒。测试把间隔压到毫秒级。
const modelSetupAttempts = 4

var modelRetryWait = 20 * time.Second

// setupModel 接入模型，可重试的失败隔一会儿再试；用尽仍不通即返回最后一次的错误。
func setupModel(ctx context.Context, lc *liushaClient, llm llmSetup, logger zerolog.Logger) error {
	var err error
	for attempt := 1; attempt <= modelSetupAttempts; attempt++ {
		if err = configureModel(ctx, lc, llm, logger); err == nil {
			return nil
		}
		var retryable *retryableError
		if !errors.As(err, &retryable) || attempt == modelSetupAttempts {
			return err
		}
		logger.Warn().Err(err).Int("attempt", attempt).Msg("模型接入未成功，稍后重试")
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(modelRetryWait):
		}
	}
	return err
}
