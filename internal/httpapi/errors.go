package httpapi

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/configstore"
	"github.com/V3teran/liusha/internal/constraint"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/explorationgraph"
	fwllm "github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/framework/workgroup"
	"github.com/V3teran/liusha/internal/llmconfig"
	"github.com/V3teran/liusha/internal/logx"
	"github.com/V3teran/liusha/internal/override"
	"github.com/V3teran/liusha/internal/scenariostore"
	"github.com/V3teran/liusha/internal/skillstore"
	"github.com/V3teran/liusha/internal/task"
)

// apiLog 是 httpapi 包级结构化日志器（logx 同进程共享底层 writer）。
// handler 构造签名只收窄接口、不传 logger，统一走这里。
var apiLog = logx.New("httpapi")

// respondErr 是错误响应的单一出口：结构化记录（方法/路径/查询串/最终状态/错误链）后
// 把 err.Error() 作为中文错误消息回给客户端。本系统是带鉴权的单租户运维控制台，
// 操作者依赖消息文本定位配置/依赖问题（store 层错误均为中文作者消息），故不脱敏；
// 但必须落日志——否则客户端看到错误、服务端无痕迹。一次错误响应只留一条痕，级别按最终
// 状态定（见 logRequestError）。
//
// 「资源不存在」（store 以 %w 包装 pgx.ErrNoRows）不是服务端故障：无论调用方按
// 意外失败传入何种 5xx，一律收敛为 404——客户端据此区分「对象已删除/不存在」与
// 「服务出错可重试」，驱动原文（no rows in result set）也不再外透（见 clientStatus）。
// 请求体超过端点的上限同理收敛为 413：读请求体的错误带着这一类，调用方按「请求不合法」
// 交来也不该报成 400。
func respondErr(c *gin.Context, status int, err error) {
	// 客户端先断开（页面切走、请求被浏览器取消）：查询随请求的 ctx 一起失败，不是服务端故障，
	// 响应也已无人接收——不写、不记错误。记成 5xx 会让错误日志与状态码统计被客户端行为污染，
	// 掩盖真实故障。
	if status >= http.StatusInternalServerError && clientGone(c, err) {
		apiLog.Debug().
			Err(err).
			Str("method", c.Request.Method).
			Str("path", c.Request.URL.Path).
			Msg("请求已随客户端断开取消")
		return
	}
	// 回给客户端的状态与文案。message 非空 = 文案不取错误原文（「资源不存在」不外透驱动的
	// no rows in result set）；日志一律记原始错误链。
	status, message := clientStatus(status, err)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		status, message = http.StatusRequestEntityTooLarge, "请求体过大"
	}
	logRequestError(apiLog, c, status, err)
	if message == "" {
		message = err.Error()
	}
	c.JSON(status, gin.H{"error": message})
}

// clientStatus 把调用方按「意外失败」传入的 5xx 里其实是客户端一侧问题的那几类收敛成 4xx，
// 返回最终状态与固定文案（空 = 文案取错误原文）：
//   - 「资源不存在」（store 以 %w 包装 pgx.ErrNoRows）→ 404：客户端据此区分「对象已删除 / 不存在」
//     与「服务出错可重试」；
//   - LLM 未配置（错误文本已带配置指引）→ 400：客户端可修复的配置问题，按 4xx 提示而非重试；
//   - 提交不合法（含消息引用的工作项写得不对、不存在或不属于这个任务，给助手选的模型选不了）→ 400；标识冲突、操作不适用于该类对象（恢复自建的出厂内容、删除或停用被定时
//     模板引用的场景、删除被审批规则点名的场景）→ 409。
func clientStatus(status int, err error) (int, string) {
	if status < http.StatusInternalServerError {
		return status, ""
	}
	switch {
	case isNoRows(err):
		return http.StatusNotFound, "资源不存在"
	case errors.Is(err, fwllm.ErrNotConfigured):
		return http.StatusBadRequest, ""
	case errors.Is(err, override.ErrInvalid), errors.Is(err, llmconfig.ErrInvalid),
		errors.Is(err, scenariostore.ErrUnavailable), errors.Is(err, task.ErrGoalTooLong),
		errors.Is(err, constraint.ErrInvalid), errors.Is(err, approval.ErrInvalid),
		errors.Is(err, workgroup.ErrInvalid), errors.Is(err, workgroup.ErrRefInvalid),
		errors.Is(err, explorationgraph.ErrNotWorkItem), errors.Is(err, conversation.ErrInvalidChoice):
		return http.StatusBadRequest, ""
	case errors.Is(err, skillstore.ErrConflict), errors.Is(err, llmconfig.ErrConflict),
		errors.Is(err, configstore.ErrCustomSkill), scenariostore.IsConflict(err):
		return http.StatusConflict, ""
	}
	return status, ""
}

// logRequestError 是一次错误响应在服务端留下的那一条痕：方法、路径、查询串、最终状态与原始
// 错误链。级别按最终状态定：请求被拒（4xx）不是服务端故障，记警告——操作者按「错误」筛日志时
// 看到的不该是参数不合法、资源不存在这类预期之中的拒绝（实测开发库 88 条错误里有 52 条是 4xx，
// 真故障淹没在里面）；5xx 才是故障，记错误。
func logRequestError(l zerolog.Logger, c *gin.Context, status int, err error) {
	rejected := status >= http.StatusBadRequest && status < http.StatusInternalServerError
	evt, msg := l.Error(), "请求失败"
	if rejected {
		evt, msg = l.Warn(), "请求被拒"
	}
	evt.
		Err(err).
		Str("method", c.Request.Method).
		Str("path", c.Request.URL.Path).
		Str("query", c.Request.URL.RawQuery).
		Int("status", status).
		Msg(msg)
}

// clientGone 报告错误是否只是请求 ctx 结束（客户端断开、服务停机）的结果：请求 ctx 已经结束，
// 且错误链里就是它的那个结束原因。
func clientGone(c *gin.Context, err error) bool {
	ctxErr := c.Request.Context().Err()
	return ctxErr != nil && errors.Is(err, ctxErr)
}

// statusClientClosedRequest 记「客户端先断开」的请求：业界通行的非标准状态码，
// 访问日志用它区分这种请求与成功、与服务端故障。
const statusClientClosedRequest = 499

// accessStatus 是访问日志里记的状态码。客户端先断开时 handler 没能写出响应，写出的状态码还是
// 缺省的 200——按 200 记会把一次没完成的请求算成成功，所以改记 499。写出了响应的按实际状态码记。
func accessStatus(c *gin.Context) int {
	if !c.Writer.Written() && c.Request.Context().Err() != nil {
		return statusClientClosedRequest
	}
	return c.Writer.Status()
}
