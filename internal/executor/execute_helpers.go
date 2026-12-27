package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/V3teran/liusha/internal/agentbase"
	"github.com/V3teran/liusha/internal/allowlist"
	"github.com/V3teran/liusha/internal/constants"
	executorcontract "github.com/V3teran/liusha/internal/executor/contract"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/runtime"
	"github.com/V3teran/liusha/internal/logx"
	"github.com/V3teran/liusha/internal/reasoning"
	"github.com/V3teran/liusha/internal/registry"
)

// ActionContent 是从 action.Content 解析出的数据
type ActionContent struct {
	Instruction string `json:"instruction"`
}

// parseActionContent 从 action 节点中解析内容
func (e *Engine) parseActionContent(action explorationgraph.Node) (*ActionContent, error) {
	var data ActionContent
	if err := json.Unmarshal(action.Content, &data); err != nil {
		return nil, fmt.Errorf("解析 Action 失败: %w", err)
	}
	return &data, nil
}

// actionObjective 构建一个动作的执行输入：只陈述事实——指令、来源、复杂度、认领的线索与
// 任务目标原文。怎样对待这些事实（用户指派不扩大范围、按复杂度把握投入、认领线索的动作
// 沿线索推进到结论）由章程说明。
//
// 任务目标逐字附上（取自图上的根目标，调整目标后即时生效）：执行者曾凭记忆转录目标里的
// 入口地址而打空整轮，逐字原文比任何摘要都可靠。
func actionObjective(action explorationgraph.Node, content *ActionContent, goal string, leads []string) string {
	var b strings.Builder
	b.WriteString("## 动作指令\n" + content.Instruction + "\n")
	if action.SourceType == explorationgraph.SourceUser {
		b.WriteString("\n来源：用户指派\n")
	}
	if action.Complexity != nil {
		b.WriteString("\n复杂度：" + string(*action.Complexity) + "\n")
	}
	if len(leads) > 0 {
		b.WriteString("\n## 认领的线索\n")
		for _, lead := range leads {
			b.WriteString("- " + lead + "\n")
		}
	}
	if goal != "" {
		b.WriteString("\n## 任务目标（用户原文）\n" + goal + "\n")
	}
	return b.String()
}

// pursuedLeadLines 返回这个动作经 pursues 边认领的线索，每条一行：节点编号、它依据的事实，连同
// 执行者写下的三样（下一步做什么、走完要弄清什么、走通了能换来什么）。规划者认领线索时排出的动作
// 带着它们，执行者据此知道自己接手的是哪条路、要走到哪里；节点编号让它找得到发现这条线索的那个
// 动作当时做过的调用。
func (e *Engine) pursuedLeadLines(ctx context.Context, action explorationgraph.Node) ([]string, error) {
	leads, err := e.graph.PursuedLeads(ctx, action.TaskID, action.ID)
	if err != nil {
		return nil, fmt.Errorf("读取认领的线索: %w", err)
	}
	lines := make([]string, 0, len(leads))
	for _, lead := range leads {
		statement := lead.Statement()
		if statement == "" && lead.Lead == nil {
			continue
		}
		line := "[" + lead.ID + "] " + statement
		if lead.Lead != nil && (lead.Lead.Next != "" || lead.Lead.Question != "" || lead.Lead.Potential != "") {
			line += fmt.Sprintf("（下一步：%s；要弄清：%s；能换来：%s）", lead.Lead.Next, lead.Lead.Question, lead.Lead.Potential)
		}
		lines = append(lines, line)
	}
	return lines, nil
}

// priorCallsNote 是动作此前执行过（被打断后交还重做）时输入里的一节：此前留下了几次工具调用、记在
// 哪个动作名下——它们的输出读得到。此前没有调用、或数不出来时为空：数不出来不该让动作白跑一趟，
// 照常执行，只是不带这一节。
func (e *Engine) priorCallsNote(ctx context.Context, action explorationgraph.Node) string {
	if e.priorCalls == nil {
		return ""
	}
	n, err := e.priorCalls.CountByAction(ctx, action.TaskID, action.ID)
	if err != nil {
		e.logger.Warn().Err(err).Str("action_id", action.ID).Msg("数动作此前的工具调用失败，本动作不带这一节执行")
		return ""
	}
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("\n## 这个动作此前执行过\n此前的执行被打断，留下了 %d 次工具调用，记在本动作名下（动作编号 %s），"+
		"它们的完整输出按这个编号读得到。\n", n, action.ID)
}

// prepareReActTools 准备并过滤 ReAct 工具列表。未装配注册表的引擎（装配不全的测试替身）
// 得到空列表而不是空指针解引用——后续按「本次运行没有提供工具」的路径如实走。
func (e *Engine) prepareReActTools() []registry.Tool {
	var tools []registry.Tool
	if e.registry == nil {
		return tools
	}
	for _, t := range e.registry.WrappedTools() {
		if allowlist.Allows(e.functionTools, t.Name()) {
			tools = append(tools, t)
		}
	}
	return tools
}

// buildReActConfigWithMonitoring 构建带监控回调的 ReAct 配置。人已决定了这个动作的审批时
// （ac.decision）这次运行从断点继续：不给目标——它已在挂起时的对话里，由引擎在配置就绪后接上
// （见 resume）。ac 为 nil 时按没有规则、没有决定配（只在没有审批来源的测试里出现）。
func (e *Engine) buildReActConfigWithMonitoring(
	ctx context.Context,
	action explorationgraph.Node,
	actionContent *ActionContent,
	goal string,
	tools []registry.Tool,
	own *ownership,
	ac *approvalContext,
) (*runtime.ReActConfig, error) {
	objective := ""
	if ac == nil || ac.decision == nil {
		// 读不到认领的线索时照常执行，只是不带这一节：把读失败上抛会让这个动作按执行故障收场，
		// 白跑一趟——线索虽然会重新回到待深挖，这一轮的执行却浪费了。run 被打断的情形原样交还。
		leads, err := e.pursuedLeadLines(ctx, action)
		if err != nil {
			if ctx.Err() != nil {
				return nil, err
			}
			e.logger.Warn().Err(err).Str("action_id", action.ID).Msg("读取认领的线索失败，本动作不带线索执行")
		}
		objective = actionObjective(action, actionContent, goal, leads)
		objective += e.priorCallsNote(ctx, action)
		if ac != nil && ac.interrupted != nil {
			objective += interruptedApprovalNote(*ac.interrupted)
		}
		// 被驳回的操作进系统提示词（见下方），不进目标——系统提示词是持久约束，目标是本次指令
	}
	systemPrompt, err := e.buildSystemPrompt(ctx, tools, ac)
	if errors.Is(err, agentbase.ErrSystemPromptTooLong) {
		return nil, err // 配置决定的，交还重做也一样：如实失败
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrContextUnavailable, err)
	}

	// 获取 LLM Provider
	provider, err := e.router.For(ctx, e.role)
	if err != nil {
		return nil, fmt.Errorf("获取 LLM provider 失败: %w", err)
	}

	// 本角色的调优参数只从底座的表里取。打转按「工具+参数」指纹拦（不按工具名拦截——深挖时连续调
	// 同一主力工具处理不同对象是正常形态；目标偏离由监察者语义判定，不用关键词重合率误杀）。
	tuning := agentbase.TuningOf(constants.AgentCodeExecutor)

	// 构建配置，包含收回检查（由 watchOwnership 后台侦测置位）
	config := &runtime.ReActConfig{
		Objective:                  objective,
		SystemPrompt:               systemPrompt,
		LLMProvider:                provider,
		MaxIterations:              e.maxIt,
		MaxConsecutiveToolFailures: tuning.MaxToolFailures,
		Narrator:                   e.narrator, // 讲述过程（nil = 不讲述）
		Temperature:                tuning.Temperature,
		MessageModifierChain:       runtime.NewCompactionChain(agentbase.ContextBudget(provider, e.contextRatio, e.logger), constants.AgentCodeExecutor, e.distiller, e.compactionTimeouts),
		ToolOutputWindowBytes:      e.toolOutputWindowBytes,
		MiddlewareChain:            tuning.LoopDetection(),
		// Executor 的结构化输出格式
		OutputFormatPrompt: "你刚才完成了动作的执行，现在需要按输出契约输出终稿。",
		OutputFormatSchema: executorcontract.Render(e.repro), // 收尾时重申输出契约（含已注册配方形状）
		OutputCheck:        e.finalAnswerCheck,               // 终稿按执行输出验收：取得到输出 JSON，主张的配方机器跑得起来
		// 收回止血：在途步骤由 action 级 context 取消即刻中断；以下两道闸门让
		// 已排队的后续步骤（下一轮迭代 / 同一轮剩余工具）不再启动。
		EarlyStopCondition: func(string) bool { return own.Lost() },
		AbortCheck:         own.Lost,
		OnIteration: func(iteration int, status runtime.IterationStatus) {
			e.activity.Touch(action.ID) // 一步推理完成即一次进展
			e.logger.Debug().
				Str("action_id", action.ID).
				Int("iteration", iteration).
				Str("status", string(status)).
				Msg("ReAct 迭代")
		},
	}

	return config, nil
}

// confirmHeld 核对本 run 仍持有该动作；已被收回返回 ErrActionRevoked。读图失败不阻断
// 执行（侦测尽力而为），但必须留痕。
func (e *Engine) confirmHeld(ctx context.Context, actionID string) error {
	if e.graph == nil {
		return nil
	}
	node, err := e.graph.GetNode(ctx, actionID)
	if err != nil {
		e.logger.Warn().Err(err).Str("action_id", actionID).Msg("读取动作状态失败，跳过本次持有核对")
		return nil
	}
	return revocation(node, e.agentRunID)
}

// registerReActTools 注册工具到 ReAct runtime
func (e *Engine) registerReActTools(
	reactRuntime runtime.ReActRuntime,
	tools []registry.Tool,
	actionID string,
) error {
	e.logger.Info().
		Int("tool_count", len(tools)).
		Str("action_id", actionID).
		Msg("🔧 开始注册工具到 ReAct runtime")

	if len(tools) == 0 {
		e.logger.Error().
			Str("action_id", actionID).
			Msg("严重错误：没有可用工具！Executor 无法执行任何操作")
		// 仍然继续执行，但会失败
	}

	for _, tool := range tools {
		e.logger.Debug().
			Str("tool_name", tool.Name()).
			Str("action_id", actionID).
			Msg("注册工具")

		if err := reactRuntime.RegisterTool(tool); err != nil {
			return fmt.Errorf("注册工具 %s 失败: %w", tool.Name(), err)
		}
	}

	return nil
}

// roundSubject 是执行者一轮结论归属的动作：节点编号与指令——时间线上读到结论时就知道它说的是
// 哪一件事，点一下到图上的那个节点。
func roundSubject(action explorationgraph.Node, content *ActionContent) *reasoning.Subject {
	subject := &reasoning.Subject{Kind: action.WorkItemKind(), ID: action.ID}
	if content != nil {
		subject.Title = content.Instruction
	}
	return subject
}

// executeReActRuntime 执行 ReAct runtime。失败即如实返回错误，动作按失败结束：没有
// 工具结果就没有可报告的观察，不凭任务目标推测假设充数。vetoed 为真是人连动作一起否决之后的
// 收尾一轮：终稿的叙述写明动作被人否决，而不是「执行完成」。subject 是这一轮归属的动作：
// 时间线上结论卡据它连到图上的节点。
func (e *Engine) executeReActRuntime(
	ctx context.Context,
	reactRuntime runtime.ReActRuntime,
	config *runtime.ReActConfig,
	subject *reasoning.Subject,
	vetoed bool,
) (*runtime.ReActResult, error) {
	e.logger.Info().
		Str("action_id", subject.ID).
		Msg("开始执行 ReAct")

	result, err := reactRuntime.Run(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("ReAct 执行失败: %w", err)
	}
	if e.narrator != nil && result.Status == runtime.ReActStatusSuspended {
		round := reasoning.RoundOf(result)
		round.Summary = "这次调用须人批准，运行停在这里等人决定"
		round.Subject = subject
		e.narrator.Done(ctx, round)
	} else if e.narrator != nil {
		// 终态叙述在解析边界完成：执行协议转人读摘要（谁解析谁叙述，原文由
		// 审计面保存）。终稿里取得到输出 JSON 就按协议叙述——模型在 JSON 前写的
		// 说明留在原文里；取不到的散文终稿原样留着，不被兜底摘要覆盖。
		round := reasoning.RoundOf(result)
		if output, err := outputInText(result.FinalAnswer); err == nil {
			round.Summary = outputNarrative(output, vetoed)
		}
		round.Subject = subject
		e.narrator.Done(ctx, round)
	}

	e.logger.Info().
		Str("action_id", subject.ID).
		Int("iterations", result.Iterations).
		Str("status", string(result.Status)).
		Msg("ReAct 执行完成")

	return result, nil
}

// processOutput 解析 Executor 终稿并把观察落图，返回解析出的输出。假设写入即待验证，评估者
// 从图上取，执行侧不另构造验证载荷。有观察没能落图即报错：动作的结论只写在观察里，丢了
// 它们还按完成结束，规划者看到的是一个什么都没留下的「完成」（认领的线索还会因此被当成干涸）。
func (e *Engine) processOutput(
	ctx context.Context,
	action explorationgraph.Node,
	result *runtime.ReActResult,
) (*Output, error) {
	output := ParseOutput(result)
	e.logger.Info().
		Str("action_id", action.ID).
		Str("status", output.Status).
		Str("summary", output.Summary).
		Int("observations_count", len(output.Observations)).
		Msg("解析 Executor 输出")

	anyObserved := false
	var writeErr error
	for _, obs := range output.Observations {
		if _, err := e.harvestObservation(ctx, action, obs); err != nil {
			if errors.Is(err, explorationgraph.ErrActionNotHeld) {
				// 写入途中被收回：外部决定已落图，其余观察同样不该写（也写不进去）
				return output, fmt.Errorf("%w: %w", ErrActionRevoked, err)
			}
			writeErr = errors.Join(writeErr, err)
			continue
		}
		anyObserved = true
	}
	if writeErr != nil {
		return output, fmt.Errorf("观察落图失败: %w", writeErr)
	}

	// 图完整性不变式：动作完结必须给图留下可见输出。终稿没有任何观察落图时
	// （实测 82% 的 completed 动作无任何 observation 节点），
	// 以执行总结落一条 state 观察——「图 = 共享状态面」不因输出路由偏好破。
	if !anyObserved {
		if err := e.ensureSummaryObservation(ctx, action, output); err != nil {
			if errors.Is(err, explorationgraph.ErrActionNotHeld) {
				return output, fmt.Errorf("%w: %w", ErrActionRevoked, err)
			}
			return output, fmt.Errorf("执行总结落图失败: %w", err)
		}
	}

	return output, nil
}

// ensureSummaryObservation 为零观察完结的动作补一条执行总结观察（note 类，
// 写入即终态）——规划者在图上至少能看到该动作的结论，而不是只剩指令回显。
func (e *Engine) ensureSummaryObservation(ctx context.Context, action explorationgraph.Node, output *Output) error {
	summary := strings.TrimSpace(output.Summary)
	if summary == "" {
		summary = "执行完结（无总结产出）"
	}
	obs := Observation{
		Category:  explorationgraph.CategoryNote,
		Statement: "执行总结：" + summary,
	}
	if _, err := e.harvestObservation(ctx, action, obs); err != nil {
		return err
	}
	e.logger.Info().
		Str("action_id", action.ID).
		Msg("动作零观察完结，已补执行总结观察（图完整性不变式）")
	return nil
}

// harvestObservation 收割单个观察：类别归一 → 配方归一 → 落 observation 节点，返回落图
// 的节点；写入失败返回错误（调用方收齐其余观察后再上报）。
func (e *Engine) harvestObservation(
	ctx context.Context,
	action explorationgraph.Node,
	obs Observation,
) (*explorationgraph.Node, error) {
	// 类别边界归一化：模型输出是外部输入，三种失真三种处置——
	//   漏写（空值）：按形状推断，有配方即主张（配方是主张意图的最强证据），
	//     无配方落 note；观察本体永远比分类标签值钱，不因漏标签丢弃。
	//   越界（契约外字面值）：落 note 兜底并告警——显式乱写不可信，不做
	//     猜测性归类。
	//   自相矛盾（hypothesis 无配方）：降级 note——无从验证的主张退为杂记。
	if obs.Category == "" {
		if len(obs.Repro) > 0 {
			obs.Category = explorationgraph.CategoryHypothesis
		} else {
			obs.Category = explorationgraph.CategoryNote
		}
	}
	if obs.Category == explorationgraph.CategoryHypothesis && len(obs.Repro) == 0 {
		e.logger.Warn().
			Str("action_id", action.ID).
			Str("statement", obs.Statement).
			Msg("hypothesis 缺少 repro，降级为 note 落图（无配方的主张无从验证）")
		obs.Category = explorationgraph.CategoryNote
	}
	switch obs.Category {
	case explorationgraph.CategoryEntity, explorationgraph.CategoryAccess, explorationgraph.CategoryStructure, explorationgraph.CategoryBehavior,
		explorationgraph.CategoryNote, explorationgraph.CategoryHypothesis:
		// 契约内类别，原样进入落图
	default:
		e.logger.Warn().
			Str("action_id", action.ID).
			Str("raw_category", string(obs.Category)).
			Str("statement", obs.Statement).
			Msg("观察类别越界，落 note 兜底")
		obs.Category = explorationgraph.CategoryNote
	}

	// 配方只在落图时归一化这一次：节点存的就是矫正后的信封，评估者只从节点读配方。只有 hypothesis
	// 带配方——事实即便被模型误填 repro 也不归一化（createObservationNode 会按类别丢弃它）。
	// 配方合不合格在交终稿时已经验收过（见 finalAnswerCheck）：不合格的带着原因退回过模型一次。
	// 到这里仍归一化不了的，是验收够不着的终稿——重述后仍不合格，或终稿取自循环被中止后的收尾
	// （那一条路运行时不验收）——原样落图，由复现门以 invalid_recipe 终局。
	if obs.Category == explorationgraph.CategoryHypothesis && len(obs.Repro) > 0 {
		if normalized, note, nErr := e.repro.Normalize(obs.Repro); nErr == nil {
			obs.Repro = normalized
			if note != "" {
				e.logger.Info().
					Str("action_id", action.ID).
					Msg("repro 形状已矫正：" + note)
			}
		} else {
			e.logger.Warn().
				Str("action_id", action.ID).
				Err(nErr).
				Msg("repro 归一化失败，保留原始配方（门侧将以 invalid_recipe 终局）")
		}
	}

	node, err := e.createObservationNode(ctx, action.TaskID, action.ID, obs)
	if err != nil {
		logx.ErrorUnlessCanceled(e.logger, err).
			Err(err).
			Str("action_id", action.ID).
			Msg("创建 observation 节点失败")
		return nil, err
	}
	e.logger.Info().
		Str("action_id", action.ID).
		Str("observation_id", node.ID).
		Str("statement", obs.Statement).
		Str("category", string(obs.Category)).
		Msg("创建 observation 节点成功")
	return node, nil
}

// outputNarrative 把执行协议转成时间线人读叙述：状态 + 观察数 + 总结。
// 协议原文随 Round.Raw 折叠可查——叙述只在此处发生一次，前端不做协议解释。
func outputNarrative(o *Output, vetoed bool) string {
	status := "执行完成"
	switch {
	case vetoed:
		status = "动作被人否决，交回已经查明的事实"
	case o.Status == "failed":
		status = "执行失败"
	}
	head := fmt.Sprintf("%s · %d 条观察", status, len(o.Observations))
	if o.Summary == "" {
		return head
	}
	return head + "\n\n" + o.Summary
}
