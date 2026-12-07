package httpapi

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/configstore"
	"github.com/V3teran/liusha/internal/constraint"
	fwllm "github.com/V3teran/liusha/internal/framework/llm"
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

// respondErr 是错误响应的单一出口：结构化记录（方法/路径/状态/错误链）后
// 把 err.Error() 作为中文错误消息回给客户端。本系统是带鉴权的单租户运维控制台，
// 操作者依赖消息文本定位配置/依赖问题（store 层错误均为中文作者消息），故不脱敏；
// 但必须落日志——否则客户端看到错误、服务端无痕迹。
//
// 「资源不存在」（store 以 %w 包装 pgx.ErrNoRows）不是服务端故障：无论调用方按
// 意外失败传入何种 5xx，一律收敛为 404——客户端据此区分「对象已删除/不存在」与
// 「服务出错可重试」，驱动原文（no rows in result set）也不再外透。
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
	if status >= http.StatusInternalServerError && isNoRows(err) {
		c.JSON(http.StatusNotFound, gin.H{"error": "资源不存在"})
		return
	}
	// LLM 未配置是客户端可修复的配置问题（错误文本已带配置指引），不是服务端
	// 故障：统一收敛为 400，调用方（前端/脚本）按 4xx 提示而非重试。
	if status >= http.StatusInternalServerError && errors.Is(err, fwllm.ErrNotConfigured) {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	// 配置类的客户端错误同样不是服务端故障：提交不合法 → 400；标识冲突、
	// 操作不适用于该类对象（恢复自建的出厂内容、删除或停用被定时模板引用的场景、删除被审批规则
	// 点名的场景）→ 409。
	if status >= http.StatusInternalServerError {
		switch {
		case errors.Is(err, override.ErrInvalid), errors.Is(err, llmconfig.ErrInvalid),
			errors.Is(err, scenariostore.ErrUnavailable), errors.Is(err, task.ErrGoalTooLong),
			errors.Is(err, constraint.ErrInvalid), errors.Is(err, approval.ErrInvalid):
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		case errors.Is(err, skillstore.ErrConflict), errors.Is(err, llmconfig.ErrConflict),
			errors.Is(err, configstore.ErrCustomSkill), scenariostore.IsConflict(err):
			c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
			return
		}
	}
	apiLog.Error().
		Err(err).
		Str("method", c.Request.Method).
		Str("path", c.Request.URL.Path).
		Int("status", status).
		Msg("request failed")
	c.JSON(status, gin.H{"error": err.Error()})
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
