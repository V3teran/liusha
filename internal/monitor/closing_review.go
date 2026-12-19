package monitor

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/V3teran/liusha/internal/agentbase"
	"github.com/V3teran/liusha/internal/closingreview"
	"github.com/V3teran/liusha/internal/constants"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/framework/runtime"
	"github.com/V3teran/liusha/internal/graphtools"
	monitorcontract "github.com/V3teran/liusha/internal/monitor/contract"
	"github.com/V3teran/liusha/internal/reasoning"
)

// 收尾与关闭的复核：规划者提议收尾（逐条关闭开着的线索与方向）时，监察者在它落定之前审看收尾
// 本身（任务目标要的东西有了没有）与每一条关闭的理由站不站得住；它有过异议的条目，规划者回应（再次关闭、写出理由）时再看一次（见
// closingreview.Reviewer）。收尾做了就难以挽回——它收回在途的动作、关闭开着的路，任务随之
// 结束——所以提出的与审看的不是同一方。
//
// 复核是一次独立的推理：输入是待审的各项，态势经 task_survey 自己读、理由引用的事实经 graph_read 核对；它只给结论（通过，或点名
// 哪几条站不住），不发监察决策——否决动作与请求重规划属于常规监察。复核与常规监察互不打扰：
// 各用一个运行时实例，同时发生时并行。

// ReviewClosings 实现 closingreview.Reviewer。
func (a *Agent) ReviewClosings(ctx context.Context, review closingreview.Review) (map[string]string, error) {
	ctx = llm.WithCallMeta(ctx, llm.CallMeta{TaskID: a.taskID, AgentRunID: a.agentRunID, Role: constants.AgentCodeMonitor})
	systemPrompt, err := a.buildSystemPrompt(ctx, monitorcontract.Text)
	if err != nil {
		return nil, err
	}
	if systemPrompt == "" {
		return nil, errors.New("monitor: 章程为空，无法复核")
	}
	provider, err := a.router.For(ctx, a.role)
	if err != nil {
		return nil, fmt.Errorf("monitor: 获取 provider: %w", err)
	}

	handles := reviewHandles(review)
	rt := runtime.NewReActRuntime()
	for _, tool := range a.readers {
		if err := rt.RegisterTool(tool); err != nil {
			return nil, fmt.Errorf("monitor: 注册看图工具 %s: %w", tool.Name(), err)
		}
	}
	config := &runtime.ReActConfig{
		Objective:                  reviewObjective(review),
		SystemPrompt:               systemPrompt,
		LLMProvider:                provider,
		MaxIterations:              a.maxIt,
		MaxConsecutiveToolFailures: agentbase.TuningOf(constants.AgentCodeMonitor).MaxToolFailures,
		Temperature:                agentbase.TuningOf(constants.AgentCodeMonitor).Temperature,
		MessageModifierChain:       runtime.NewCompactionChain(agentbase.ContextBudget(provider, a.contextRatio, a.logger), constants.AgentCodeMonitor, a.distiller, a.compactionTimeouts),
		ToolOutputWindowBytes:      a.toolOutputWindowBytes,
		OutputFormatPrompt:         "你是监察者（Monitor），正在复核规划者对线索与方向的关闭。",
		OutputFormatSchema:         monitorcontract.Text,
		OutputCheck:                func(answer string) error { _, err := parseReview(answer, handles); return err },
	}
	config.Narrator = a.narrator // 讲述过程（nil = 不讲述）
	ctx = reasoning.BeginRound(ctx)
	result, err := rt.Run(withSeenSurface(graphtools.WithTaskID(ctx, a.taskID)), config)
	if err != nil {
		return nil, fmt.Errorf("关闭复核: %w", err)
	}
	if a.narrator != nil {
		a.narrator.Done(ctx, reasoning.RoundOf(result))
	}
	objections, err := parseReview(result.FinalAnswer, handles)
	if err != nil {
		return nil, fmt.Errorf("关闭复核的结论不可解析: %w", err)
	}
	a.logger.Info().Bool("wrap_up", review.WrapUp).Int("reviewed", len(handles)).Int("objections", len(objections)).Msg("收尾复核完成")
	return objections, nil
}

// reviewHandles 给待审的每一项编一个短号（收尾本身 T，线索 L1…，方向 D1…），返回短号 → 节点 ID。
func reviewHandles(r closingreview.Review) map[string]string {
	handles := make(map[string]string, len(r.Leads)+len(r.Directions)+1)
	if r.Task != nil {
		handles["T"] = r.Task.ID
	}
	for i, item := range r.Leads {
		handles[fmt.Sprintf("L%d", i+1)] = item.ID
	}
	for i, item := range r.Directions {
		handles[fmt.Sprintf("D%d", i+1)] = item.ID
	}
	return handles
}

// reviewObjective 是复核的输入：只陈述数据——收尾本身（任务目标与收尾的理由）与待审的逐条关闭
// （类别、理由），各带复核方此前的异议。怎么审看在章程里。
func reviewObjective(r closingreview.Review) string {
	var b strings.Builder
	switch {
	case r.Task != nil:
		fmt.Fprintf(&b, "规划者提议收尾。\n\n## 收尾\n- [T] 任务目标：%s\n  收尾的理由：%s\n", strings.TrimSpace(r.Task.Statement), strings.TrimSpace(r.Task.Reason))
		writeObjection(&b, r.Task.Objection)
	case r.WrapUp:
		b.WriteString("规划者提议收尾（收尾本身你已审定），下面是其中待审的关闭。\n")
	default:
		b.WriteString("规划者在常规规划里关闭了你有过异议的条目。\n")
	}
	write := func(title, prefix string, items []closingreview.Item) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n## %s\n", title)
		for i, item := range items {
			fmt.Fprintf(&b, "- [%s%d] %s（关闭类别：%s；理由：%s）\n", prefix, i+1, strings.TrimSpace(item.Statement), item.Kind, strings.TrimSpace(item.Reason))
			writeObjection(&b, item.Objection)
		}
	}
	write("关闭的线索", "L", r.Leads)
	write("关闭的方向", "D", r.Directions)
	b.WriteString("\n按系统提示中的「关闭复核的输出契约」只输出一个 JSON 对象。\n")
	return b.String()
}

// writeObjection 在一项下面写复核方此前的异议（这一项是规划者的回应）；没有时什么都不写。
func writeObjection(b *strings.Builder, objection string) {
	if objection = strings.TrimSpace(objection); objection != "" {
		fmt.Fprintf(b, "  你上次的异议：%s\n", objection)
	}
}

// reviewJSON 是复核契约的形状。
type reviewJSON struct {
	Reasoning  string `json:"reasoning"`
	Objections []struct {
		ID     string `json:"id"`
		Reason string `json:"reason"`
	} `json:"objections"`
}

// parseReview 解析复核终稿，返回异议（节点 → 异议）：恰好一个带 objections 的 JSON 对象，异议只能
// 点名输入里的编号、各带理由、不重复；它同时是运行时的验收（不成立就带着原因请模型重述）。
func parseReview(answer string, handles map[string]string) (map[string]string, error) {
	var review reviewJSON
	err := llm.FindOutput(answer, &review, func(r *reviewJSON) error {
		seen := make(map[string]bool, len(r.Objections))
		for _, o := range r.Objections {
			handle := strings.ToUpper(strings.TrimSpace(o.ID))
			_, known := handles[handle]
			switch {
			case !known:
				return fmt.Errorf("objections 里的 %q 不是输入里的编号", o.ID)
			case strings.TrimSpace(o.Reason) == "":
				return fmt.Errorf("%s 的异议缺少 reason", handle)
			case seen[handle]:
				return fmt.Errorf("%s 被重复点名", handle)
			}
			seen[handle] = true
		}
		return nil
	}, "objections")
	if err != nil {
		return nil, fmt.Errorf("取不出复核 JSON: %w", err)
	}
	objections := make(map[string]string, len(review.Objections))
	for _, o := range review.Objections {
		objections[handles[strings.ToUpper(strings.TrimSpace(o.ID))]] = strings.TrimSpace(o.Reason)
	}

	return objections, nil
}
