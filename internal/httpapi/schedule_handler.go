package httpapi

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/cronschedule"
)

// SchedulesAPI 是定时模板管理的窄接口（*cronschedule.Store 满足）。模板由「新建任务」的
// 定时下发创建（POST /tasks 带 cron，审计在 createTasksHandler）；这里管理它的后续生命周期：
// 查看、启停、删除，后两者成功后落操作审计（schedule.set / schedule.delete）。
// 不存在的 id 由 store 包装 pgx.ErrNoRows，经 respondErr 收敛为 404。
type SchedulesAPI interface {
	List(ctx context.Context) ([]cronschedule.Schedule, error)
	SetEnabled(ctx context.Context, id string, enabled bool) (cronschedule.Schedule, error)
	Delete(ctx context.Context, id string) (cronschedule.Schedule, error)
}

// listSchedulesHandler 处理 GET /schedules：全部定时模板（含已停用），新建的在前。
func listSchedulesHandler(api SchedulesAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		rows, err := api.List(c.Request.Context())
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		items := make([]gin.H, 0, len(rows))
		for _, r := range rows {
			items = append(items, scheduleJSON(r))
		}
		c.JSON(http.StatusOK, gin.H{"items": items})
	}
}

// patchScheduleBody 是 PATCH /schedules/:id 的请求体：启停是模板唯一可变的状态，enabled 必填。
type patchScheduleBody struct {
	Enabled *bool `json:"enabled"`
}

// patchScheduleHandler 处理 PATCH /schedules/:id：启用 / 停用。重新启用时下次触发从当前
// 时刻按 cron 重算（停用期间错过的不补跑），返回写后的模板。
func patchScheduleHandler(api SchedulesAPI, aud OpAudit) gin.HandlerFunc {
	return func(c *gin.Context) {
		var b patchScheduleBody
		if err := c.ShouldBindJSON(&b); err != nil || b.Enabled == nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体须为 {\"enabled\": true|false}"})
			return
		}
		sc, err := api.SetEnabled(c.Request.Context(), c.Param("id"), *b.Enabled)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		appendOpAudit(c, aud, audit.ActionScheduleSet, "schedule", sc.ID, scheduleAuditMeta(sc))
		c.JSON(http.StatusOK, gin.H{"schedule": scheduleJSON(sc)})
	}
}

// deleteScheduleHandler 处理 DELETE /schedules/:id：删除模板，已触发的任务保留。
func deleteScheduleHandler(api SchedulesAPI, aud OpAudit) gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.Param("id")
		deleted, err := api.Delete(c.Request.Context(), id)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		appendOpAudit(c, aud, audit.ActionScheduleDelete, "schedule", id, scheduleAuditMeta(deleted))
		c.JSON(http.StatusOK, gin.H{"deleted": true})
	}
}

// scheduleAuditMeta 是定时模板在操作审计详情里的写法：认得出是哪个模板、按什么节奏到点、
// 到点建几个任务。目标全文在模板行里，不在审计里再存一份。
func scheduleAuditMeta(s cronschedule.Schedule) gin.H {
	return gin.H{"title": s.Title, "cron": s.CronExpr, "enabled": s.Enabled, "task_count": len(itemsOf(s))}
}

// itemsOf 展开模板的 payload（每条到点展开成一个任务）。解析失败记告警并按空清单处理，
// 不拖垮调用它的列表与审计。
func itemsOf(s cronschedule.Schedule) []cronschedule.Item {
	var items []cronschedule.Item
	if err := json.Unmarshal(s.Payload, &items); err != nil {
		apiLog.Warn().Err(err).Str("schedule_id", s.ID).Msg("定时模板 payload 解析失败，briefs 按空下发")
	}
	return items
}

// scheduleJSON 是定时模板响应的单一序列化点：briefs 由 payload 展开。
func scheduleJSON(s cronschedule.Schedule) gin.H {
	items := itemsOf(s)
	briefs := make([]string, 0, len(items))
	for _, it := range items {
		briefs = append(briefs, it.Brief)
	}
	return gin.H{
		"id":          s.ID,
		"title":       s.Title,
		"description": s.Description,
		"cron":        s.CronExpr,
		"enabled":     s.Enabled,
		"scenario":    s.Scenario,
		"constraints": s.Constraints,
		"briefs":      briefs,
		"next_run_at": s.NextRunAt,
		"last_run_at": s.LastRunAt,
		"created_at":  s.CreatedAt,
	}
}
