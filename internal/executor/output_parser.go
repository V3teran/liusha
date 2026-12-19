package executor

import (
	"errors"
	"fmt"
	"strings"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/framework/runtime"
	"github.com/V3teran/liusha/internal/textx"
)

// Output 是 Executor 的标准输出格式（通用）
type Output struct {
	Status       string        `json:"status"`       // completed / failed
	Summary      string        `json:"summary"`      // 执行总结
	Observations []Observation `json:"observations"` // 观察结果列表
}

// Observation 载荷与本文件同包（observation.go）

// ParseOutput 从 ReAct 结果中解析 Executor 的终稿：先看终稿正文，再往前看对话——输出 JSON 写在
// 中间、最后却以散文收尾时，观察不至于丢。都没有时返回空输出（没有观察结果），不报错：终稿
// 合不合格由 finalAnswerCheck 在运行时把关，走到这里的是重述也没交出 JSON 的。
func ParseOutput(result *runtime.ReActResult) *Output {
	if output, err := outputInText(result.FinalAnswer); err == nil {
		return output
	}
	for i := len(result.MessageHistory) - 1; i >= 0; i-- {
		message := result.MessageHistory[i]
		if message.Role != llm.RoleAssistant || !strings.Contains(strings.ToLower(message.Content), "observations") {
			continue
		}
		if output, err := outputInText(message.Content); err == nil {
			return output
		}
	}
	return &Output{Status: "completed", Summary: "执行完成，无观察结果", Observations: []Observation{}}
}

// finalAnswerCheck 是执行终稿的验收，运行时在模型自己停下时调用（ReActConfig.OutputCheck）：
//   - 终稿里取得到输出对象（观察写在它的 observations 里）——模型在 JSON 前后写的说明、说明里
//     引用的响应片段都不妨碍验收；
//   - 其中每条主张带着机器跑得起来的复现配方（见 checkRecipes）。
//
// 运行时据它决定终稿是原样交付，还是带着原因请模型重述一次：观察不至于丢在一段散文里，配方的
// 错也不至于等到复现门才发现——那时执行者早已收工，主张只会被判死。
func (e *Engine) finalAnswerCheck(answer string) error {
	output, err := outputInText(answer)
	if err != nil {
		return err
	}
	return e.checkRecipes(output)
}

// checkRecipes 核对输出里将落成假设的观察：主张必须带复现配方，配方必须过配方形状注册表的归一化
// ——与落图时、复现门是同一套校验。合格返回 nil；不合格返回一份清单：第几条观察、哪句主张、
// 配方哪里不对、该怎么写，作为验收不过的原因随收尾请求交还模型。一次列全：重述只有一次，只报
// 一处的话，模型改了它、另一处还在，照样判死。
func (e *Engine) checkRecipes(output *Output) error {
	var lines []string
	for i, obs := range output.Observations {
		var problem string
		switch {
		case obs.Category == explorationgraph.CategoryHypothesis && len(obs.Repro) == 0:
			problem = "是主张却没有复现配方（repro）：没有配方的主张无从验证——补上配方，或改报为事实"
		case carriesRecipe(obs):
			if _, _, err := e.repro.Normalize(obs.Repro); err != nil {
				problem = "复现配方不合格：\n  " + strings.ReplaceAll(err.Error(), "\n", "\n  ")
			}
		}
		if problem != "" {
			lines = append(lines, fmt.Sprintf("第 %d 条观察（主张「%s」）%s", i+1, textx.TruncateRunes(obs.Statement, statementSnippetRunes, "…"), problem))
		}
	}
	if len(lines) == 0 {
		return nil
	}
	return errors.New(strings.Join(lines, "\n"))
}

// statementSnippetRunes 是验收不过的原因里引用主张陈述的长度上限：认得出是哪一条即可。
const statementSnippetRunes = 60

// carriesRecipe 判断这条观察落图时是不是带配方的假设：明写 hypothesis，或漏写类别而带了配方
// （落图时按形状推断为假设，见 harvestObservation）。
func carriesRecipe(obs Observation) bool {
	return len(obs.Repro) > 0 && (obs.Category == explorationgraph.CategoryHypothesis || obs.Category == "")
}

// outputInText 从一段正文里取出输出对象：恰好一个带 status 与 observations、status 不空的 JSON
// 对象。两个字段都要：正文里引用的响应（健康检查的 {"status":"ok"} 一类）只带 status，靠
// observations 与输出分得开。
func outputInText(text string) (*Output, error) {
	var output Output
	if err := llm.FindOutput(text, &output, statusFilled, "status", "observations"); err != nil {
		return nil, err
	}
	return &output, nil
}

// statusFilled 是输出契约对 status 的要求：写明 completed 或 failed。
func statusFilled(o *Output) error {
	if o.Status == "" {
		return errors.New("status 没有写明 completed 或 failed")
	}
	return nil
}
