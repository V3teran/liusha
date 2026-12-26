package executor

import (
	"context"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/framework/runtime"
	"github.com/V3teran/liusha/internal/llmtest"
	"github.com/V3teran/liusha/internal/reasoning"
	"github.com/V3teran/liusha/internal/reasontest"
)

const outputJSON = `{"status":"completed","summary":"登录成功并建立了会话","observations":[{"category":"access","statement":"admin/password 可登录"}]}`

// 验收用的引擎：配方形状只有内置的 steps（验收与配方形状无关的部分用它）。
func stepsEngine() *Engine {
	return NewEngine(EngineConfig{Logger: zerolog.Nop()})
}

// 终稿里取得到输出对象，这一关就算过：裸 JSON、json 围栏、说明文字前后夹着 JSON、说明里引用
// 了别的 JSON 都认——模型在 JSON 外写的说明不是不合格。取不到的（纯散文、别的 JSON、缺字段、
// 认不出哪个是输出）才不通过。
func TestFinalAnswerCheck_OutputJSON(t *testing.T) {
	e := stepsEngine()
	for name, answer := range map[string]string{
		"裸 JSON":            outputJSON,
		"json 围栏":           "```json\n" + outputJSON + "\n```",
		"说明 + 围栏":           "验证完成——匿名 POST 成功触发数据库重置。\n\n```json\n" + outputJSON + "\n```\n",
		"说明 + 裸 JSON":       "执行完毕，结果如下：\n" + outputJSON + "\n以上。",
		"字符串里有裸反斜杠":         "```json\n" + strings.Replace(outputJSON, "登录成功并建立了会话", "读了 C:\\www\\config", 1) + "\n```",
		"说明里引用带 status 的响应": "健康检查返回 {\"status\":\"ok\",\"db\":\"up\"}。\n" + outputJSON,
	} {
		assert.NoError(t, e.finalAnswerCheck(answer), name)
	}
	for name, answer := range map[string]string{
		"纯散文":            "验证完成，四个路径都是 404。",
		"别的 JSON":        `{"instruction":"再探一次"}`,
		"空终稿":            "",
		"缺 status":       `{"summary":"没有状态","observations":[]}`,
		"缺 observations": `{"status":"completed","summary":"没有观察"}`,
		"status 是空串":     `{"status":"","summary":"没有状态","observations":[]}`,
		"认不出哪个是输出":       outputJSON + "\n" + outputJSON,
		"围栏外才有括号":        "输出形如 {\"a\":1} 的对象。",
	} {
		assert.Error(t, e.finalAnswerCheck(answer), name)
	}
}

// ParseOutput 先看终稿正文；终稿里没有时往前找带 observations 的助手消息；都没有才给空输出，
// 不报错。
func TestParseOutput_WhereTheOutputComesFrom(t *testing.T) {
	fromFinal, err := outputInText("说明\n" + outputJSON)
	require.NoError(t, err)
	require.Len(t, fromFinal.Observations, 1)
	assert.Equal(t, "admin/password 可登录", fromFinal.Observations[0].Statement)

	history := []llm.Message{
		{Role: llm.RoleAssistant, Content: "先看看。\n" + outputJSON, ToolCalls: []llm.ToolCall{{ID: "c1", Name: "probe"}}},
		{Role: llm.RoleTool, ToolCallID: "c1", Content: "ok"},
		{Role: llm.RoleAssistant, Content: "都做完了。"},
	}
	fromHistory := ParseOutput(&runtime.ReActResult{FinalAnswer: "都做完了。", MessageHistory: history})
	require.Len(t, fromHistory.Observations, 1, "终稿是散文时，前面那条带 observations 的输出不丢")

	empty := ParseOutput(&runtime.ReActResult{FinalAnswer: "都做完了。"})
	assert.Equal(t, Output{Status: "completed", Summary: "执行完成，无观察结果", Observations: []Observation{}}, *empty)
}

// finalAnswerConfig 是一次带讲述者的收尾运行：模型调用因此走生产的流式路径（重述那一次是收尾
// 调用，运行时不走流式）。
func finalAnswerConfig(provider llm.Provider, tap *reasontest.Tap) *runtime.ReActConfig {
	return &runtime.ReActConfig{
		Objective:          "做一件事",
		SystemPrompt:       "章程与契约",
		LLMProvider:        provider,
		Narrator:           tap,
		MaxIterations:      5,
		OutputCheck:        stepsEngine().finalAnswerCheck,
		OutputFormatPrompt: "你刚才完成了动作的执行，现在需要按输出契约输出终稿。",
		OutputFormatSchema: "契约",
	}
}

// 模型在输出 JSON 前写了说明：这一版终稿直接交付，不再多花一次调用；时间线上按协议叙述
// （模型写的说明留在原文里）。
func TestExecute_SummaryBeforeJSONIsAcceptedInOneCall(t *testing.T) {
	model := llmtest.New().Reply("验证完成——匿名 POST 成功触发数据库重置。\n\n```json\n" + outputJSON + "\n```")
	tap := reasontest.New()
	e := &Engine{narrator: tap, logger: zerolog.Nop()}

	_, err := e.executeReActRuntime(context.Background(), runtime.NewReActRuntime(),
		finalAnswerConfig(model.Provider(llm.CallExecutor), tap), &reasoning.Subject{Kind: "action", ID: "a1"}, false)
	require.NoError(t, err)
	require.Len(t, model.Calls(), 1, "说明文字 + JSON 的终稿不该被重述")
	require.Len(t, tap.Rounds(), 1)
	assert.Equal(t, "执行完成 · 1 条观察\n\n登录成功并建立了会话", tap.Rounds()[0].Summary)
	assert.Equal(t, "验证完成——匿名 POST 成功触发数据库重置。\n\n```json\n"+outputJSON+"\n```", tap.Text(), "终稿逐片交给讲述者")
}

// 终稿是纯散文、没有输出 JSON：带着原因请模型重述一次，重述的 JSON 成为终稿；重述也没交出
// JSON 时终稿原样留着，不被兜底摘要覆盖。
func TestExecute_ProseFinalIsRestatedOnce(t *testing.T) {
	model := llmtest.New().Reply("都做完了，没有发现。").Reply(outputJSON)
	tap := reasontest.New()
	e := &Engine{narrator: tap, logger: zerolog.Nop()}

	result, err := e.executeReActRuntime(context.Background(), runtime.NewReActRuntime(),
		finalAnswerConfig(model.Provider(llm.CallExecutor), tap), &reasoning.Subject{Kind: "action", ID: "a1"}, false)
	require.NoError(t, err)
	calls := model.Calls()
	require.Len(t, calls, 2)
	assert.Contains(t, calls[1].LastUser(), "上一版终稿没通过验收（输出里没有 JSON 对象）")
	assert.Equal(t, outputJSON, result.FinalAnswer, "重述的 JSON 成为终稿")
	assert.Equal(t, "执行完成 · 1 条观察\n\n登录成功并建立了会话", tap.Rounds()[0].Summary)

	model = llmtest.New().Reply("都做完了，没有发现。").Reply("还是没有 JSON。")
	tap = reasontest.New()
	result, err = (&Engine{narrator: tap, logger: zerolog.Nop()}).executeReActRuntime(context.Background(),
		runtime.NewReActRuntime(), finalAnswerConfig(model.Provider(llm.CallExecutor), tap), &reasoning.Subject{Kind: "action", ID: "a1"}, false)
	require.NoError(t, err)
	assert.Equal(t, "还是没有 JSON。", result.FinalAnswer)
	assert.Equal(t, "还是没有 JSON。", tap.Rounds()[0].Summary, "散文终稿原样留着")
}
