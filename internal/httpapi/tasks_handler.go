// Package httpapi: 任务模块 handler（前端 /tasks 页）。
//
// 数据面：GET /tasks（筛选分页列表）+ GET /tasks/:id（详情板），走 task.Store 的
// ListFiltered/CountFiltered/GetSummary（JOIN assignment 派生来源/批次、conversation
// 派生对话链接、finding/探索图 action 计数）。
//
// 下发面：POST /tasks（「新建任务」弹层）——批次名称/描述 + 每行一个目标的 briefs +
// 可选 cron。cron 空 = 立即下发（1 assignment → N task → N conversation）；
// cron 非空 = 建定时模板（到点由 Scheduler 克隆 assignment 展开，不立即跑）。

package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/cronschedule"
	"github.com/V3teran/liusha/internal/task"
)

// TasksAPI 是任务列表/详情查询的窄接口；*task.Store 自动满足。
type TasksAPI interface {
	ListFiltered(ctx context.Context, f task.ListFilter) ([]task.Summary, error)
	CountFiltered(ctx context.Context, f task.ListFilter) (int, error)
	GetSummary(ctx context.Context, id string) (task.Summary, error)
	ListEndings(ctx context.Context, id string) ([]task.EndingRecord, error)
}

// DispatchedTask 是批量下发单个 item 的落库结果（task + 绑定对话）。
type DispatchedTask struct {
	TaskID         string `json:"task_id"`
	ConversationID string `json:"conversation_id"`
}

// Batch 是「新建任务」下发的一批：立即下发与定时模板共用。
type Batch struct {
	Title       string   // 批次名称（定时下发时即模板名）
	Description string   // 定时模板的描述（立即下发不收）
	Briefs      []string // 每个元素一个任务目标（已规整）
	Scenario    *string  // 这一批任务的场景：nil = 缺省场景，空串 = 无场景，其余为场景 code
	Constraints string   // 批次约束：这一批任务的范围与注意点（空 = 只遵守通用约束）
}

// TaskDispatchAPI 是「新建任务」的下发窄接口（*dispatch.Service 实现）。
type TaskDispatchAPI interface {
	// DispatchAssignment 立即下发：1 assignment(direct) → N task → N conversation。
	DispatchAssignment(ctx context.Context, b Batch) (assignmentID string, items []DispatchedTask, err error)
	// CreateSchedule 建定时模板（不立即跑）；返回建好的模板（接口层据它落操作审计）。
	CreateSchedule(ctx context.Context, b Batch, cronExpr string) (cronschedule.Schedule, error)
}

// 任务列表分页默认值/上限（对齐 traffic 口径）。
const (
	defaultTaskPageSize = 50
	maxTaskPageSize     = 200
)

// parseTaskFilter 从 query 解析筛选 + 分页。
//
//	task=<任务 UUID> conversation=<对话 UUID>（范围：只看这个任务 / 这个对话的任务；非法 400）
//	source=<direct|proxy> status=<active|completed|aborted> search=<目标/批次名 子串>
//	since=<RFC3339> until=<RFC3339>（按创建时间）；取值写错时 400
//
// page 缺省 1、size clamp 到上限。返回 ok=false 时 400 已写出。
func parseTaskFilter(c *gin.Context, source string) (f task.ListFilter, page, size int, ok bool) {
	taskID, ok := uuidQuery(c, "task")
	if !ok {
		return task.ListFilter{}, 0, 0, false
	}
	conversationID, ok := uuidQuery(c, "conversation")
	if !ok {
		return task.ListFilter{}, 0, 0, false
	}
	page, size = parsePagination(c.Query("page"), c.Query("size"), defaultTaskPageSize, maxTaskPageSize)
	f = task.ListFilter{
		TaskID:         taskID,
		ConversationID: conversationID,
		Source:         source,
		Status:         strings.TrimSpace(c.Query("status")),
		Search:         strings.TrimSpace(c.Query("search")),
		Limit:          size,
		Offset:         (page - 1) * size,
	}
	switch task.Status(f.Status) {
	case "", task.StatusActive, task.StatusCompleted, task.StatusAborted:
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("status 取值无效（可选 %s / %s / %s）", task.StatusActive, task.StatusCompleted, task.StatusAborted)})
		return task.ListFilter{}, 0, 0, false
	}
	since, err := timeQuery(c, "since")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return task.ListFilter{}, 0, 0, false
	}
	until, err := timeQuery(c, "until")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return task.ListFilter{}, 0, 0, false
	}
	if since != nil {
		f.Since = *since
	}
	if until != nil {
		f.Until = *until
	}
	return f, page, size, true
}

// listTasksHandler 处理 GET /tasks?task=&conversation=&source=&status=&search=&page=&size=。
//
// 返回瘦摘要行（含派生列）+ total（同口径），供前端分页表：
//
//	{ "items": [{...summary}], "total": N, "page": P, "size": S }
func listTasksHandler(api TasksAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		source, ok := sourceParam(c)
		if !ok {
			return
		}
		f, page, size, ok := parseTaskFilter(c, source)
		if !ok {
			return
		}

		rows, err := api.ListFiltered(ctx, f)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		total, err := api.CountFiltered(ctx, f)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"items": taskSummariesJSON(rows),
			"total": total, "page": page, "size": size,
		})
	}
}

// getTaskHandler 处理 GET /tasks/:id：单任务摘要（详情板）。
func getTaskHandler(api TasksAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		sm, err := api.GetSummary(c.Request.Context(), c.Param("id"))
		if err != nil {
			if isNoRows(err) {
				c.JSON(http.StatusNotFound, gin.H{"error": "任务不存在", "id": c.Param("id")})
				return
			}
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		c.JSON(http.StatusOK, taskSummaryJSON(sm))
	}
}

// getTaskEndingsHandler 只读每次结束时的快照，不能用任务当前的图代替历史。
func getTaskEndingsHandler(api TasksAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		items, err := api.ListEndings(c.Request.Context(), c.Param("id"))
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		if items == nil {
			items = []task.EndingRecord{}
		}
		c.JSON(http.StatusOK, gin.H{"items": items})
	}
}

// taskCreateRequest 是 POST /tasks 请求体（「新建任务」弹层直出）。
type taskCreateRequest struct {
	Title       string   `json:"title"`       // 批次名称（定时下发时即模板名）
	Description string   `json:"description"` // 定时模板的描述（可空；只随 cron 提交）
	Briefs      []string `json:"briefs"`      // 每行一个任务目标（已分行）
	Cron        string   `json:"cron"`        // 可空 = 立即下发；非空 = 定时模板（5 段 cron）
	Scenario    *string  `json:"scenario"`    // 这一批任务的场景：不带 = 缺省场景，空串 = 无场景，其余为场景 code
	Constraints string   `json:"constraints"` // 批次约束（可空）
}

// createTasksHandler 处理 POST /tasks。立即下发的任务在分发服务里落 task.create 审计（建任务的
// 入口都在那里汇合）；定时模板只在这里建，审计就落在接口层。
func createTasksHandler(api TaskDispatchAPI, aud OpAudit) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req taskCreateRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体格式错误: " + err.Error()})
			return
		}
		// briefs 规整：去空白行 + TrimSpace（前端按行拆好；这里兜底同语义拆分）。
		briefs := normalizeBriefs(req.Briefs)
		if len(briefs) == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "briefs 不能为空：每行一个任务目标"})
			return
		}
		if len(briefs) > 100 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "单批次任务数超上限（100）"})
			return
		}

		if cronExpr := strings.TrimSpace(req.Cron); cronExpr != "" {
			if _, err := cronschedule.NextRun(cronExpr, time.Now()); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "cron 表达式非法: " + err.Error()})
				return
			}
			sched, err := api.CreateSchedule(c.Request.Context(), Batch{
				Title: strings.TrimSpace(req.Title), Description: strings.TrimSpace(req.Description),
				Briefs: briefs, Scenario: req.Scenario, Constraints: req.Constraints,
			}, cronExpr)
			if err != nil {
				respondErr(c, http.StatusInternalServerError, err) // 目标超长、场景不可用、模型未配置由 respondErr 收敛为 400
				return
			}
			appendOpAudit(c, aud, audit.ActionScheduleSet, "schedule", sched.ID, scheduleAuditMeta(sched))
			// 此刻只建了模板，一个任务都没建：响应里不带 task_count。同一个名字在下面的立即下发里
			// 指「建了几个任务」，这里若带上模板里几条目标，读的人会以为任务已经建出来了。
			c.JSON(http.StatusCreated, gin.H{
				"scheduled":   true,
				"schedule_id": sched.ID,
				"next_run_at": sched.NextRunAt,
			})
			return
		}

		// 描述属于定时模板；立即下发的批次只有名称，不收描述（收了也无处展示）。
		if strings.TrimSpace(req.Description) != "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "描述只用于定时下发的模板，立即下发请去掉描述"})
			return
		}
		assignmentID, items, err := api.DispatchAssignment(c.Request.Context(), Batch{
			Title: strings.TrimSpace(req.Title), Briefs: briefs, Scenario: req.Scenario, Constraints: req.Constraints,
		})
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err) // 目标超长、场景不可用由 respondErr 收敛为 400
			return
		}
		c.JSON(http.StatusCreated, gin.H{
			"scheduled":     false,
			"assignment_id": assignmentID,
			"task_count":    len(items),
			"tasks":         items,
		})
	}
}

// normalizeBriefs 兜底规整：接受前端已拆行的数组，也接受整段文本（按 \n 再拆），
// 去空行 + TrimSpace——「每行一个任务」语义在入口处唯一化。
func normalizeBriefs(in []string) []string {
	var out []string
	for _, s := range in {
		for _, line := range strings.Split(s, "\n") {
			line = strings.TrimSpace(line)
			if line != "" {
				out = append(out, line)
			}
		}
	}
	return out
}

// taskSummariesJSON / taskSummaryJSON 把 Summary 序列化成 wire 形状（snake_case，
// 空切片不返回 null）。
func taskSummariesJSON(rows []task.Summary) []gin.H {
	items := make([]gin.H, 0, len(rows))
	for _, sm := range rows {
		items = append(items, taskSummaryJSON(sm))
	}
	return items
}

func taskSummaryJSON(sm task.Summary) gin.H {
	bySeverity := sm.FindingsBySeverity
	if bySeverity == nil {
		bySeverity = map[string]int{}
	}
	return gin.H{
		"id":                sm.ID,
		"goal":              sm.Goal,
		"target_host":       sm.TargetHost,
		"status":            string(sm.Status),
		"paused":            sm.Paused,
		"assignment_id":     sm.AssignmentID,
		"assignment_title":  sm.AssignmentTitle,
		"batch_constraints": sm.BatchConstraints,
		"pending_approvals": sm.PendingApprovals,
		"assignment_index":  sm.AssignmentIndex,
		"assignment_total":  sm.AssignmentTotal,
		"source":            sm.Source,
		"scheduled":         sm.ScheduleID != "",
		"schedule_id":       sm.ScheduleID,
		"cron":              sm.CronExpr,
		"conversation_id":   sm.ConversationID,
		"scenario":          sm.ScenarioCode,
		"scenario_name":     sm.ScenarioName,
		"scenario_deleted":  sm.ScenarioDeleted,
		"finding_count":     sm.FindingCount,
		// 没有发现时给空表而不是 null：列表的发现列按档取数，不必再判空
		"findings_by_severity": bySeverity,
		"round_count":          sm.RoundCount,
		"tokens_in":            sm.TokensIn,
		"tokens_out":           sm.TokensOut,
		"created_at":           sm.CreatedAt,
		"ended_at":             sm.EndedAt,
		"ending":               sm.Ending,
		"ending_note":          sm.EndingNote,
	}
}

// isNoRows 判 pgx 无行（404 映射）。
func isNoRows(err error) bool {
	return err != nil && strings.Contains(err.Error(), pgx.ErrNoRows.Error())
}

// ── 任务控制面 ─────────────────────────────────────────────────────────────

// TaskControlAPI 是任务行操作的后端依赖：pause/resume 是 task.paused 标记的
// CAS 迁移（暂停同步生效，循环在下一控制周期观察到并结束本 run；继续在 run
// 已退出时重投全新 planner 从探索图续跑）；stop 是 task 行 Abort 终态
// （运行中的循环按行观察退出，与对话页「停止」同一语义）。api 组件注入
// dispatch 侧适配器。
type TaskControlAPI interface {
	PauseTask(ctx context.Context, taskID string) error
	ResumeTask(ctx context.Context, taskID string) error
	StopTask(ctx context.Context, taskID string) (string, error)
}

// taskControlHandler 处理 POST /tasks/:id/control {"action":"pause|resume|stop"}。
//
// 控制是人对运行中任务的人工干预，成功即落审计（谁在什么时候对哪个任务做了什么）：停止是
// 破坏性操作，操作审计里它是最有价值的一类事件。冲突（终态任务收到暂停/继续）没有发生状态
// 迁移，不落。aud 为 nil（单测装配）时跳过。
func taskControlHandler(api TaskControlAPI, aud OpAudit) gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.Param("id")
		var req struct {
			Action string `json:"action"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.Action == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体非法（需 action: pause|resume|stop）"})
			return
		}
		var err error
		var endingID string
		switch req.Action {
		case "pause":
			err = api.PauseTask(c.Request.Context(), id)
		case "resume":
			err = api.ResumeTask(c.Request.Context(), id)
		case "stop":
			endingID, err = api.StopTask(c.Request.Context(), id)
		default:
			c.JSON(http.StatusBadRequest, gin.H{"error": "未知 action: " + req.Action})
			return
		}
		if err != nil {
			// 状态冲突（终态任务收到暂停/继续、已完成任务收到停止）是客户端
			// 可预期的事实而非服务端故障——映射 409，前端按「任务已结束」提示。
			if errors.Is(err, task.ErrNotActive) || errors.Is(err, task.ErrConflict) {
				respondErr(c, http.StatusConflict, err)
				return
			}
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		appendOpAudit(c, aud, map[string]string{
			"pause":  audit.ActionTaskPause,
			"resume": audit.ActionTaskResume,
			"stop":   audit.ActionTaskStop,
		}[req.Action], "task", id, nil)
		result := gin.H{"ok": true, "action": req.Action}
		if endingID != "" {
			result["ending_id"] = endingID
		}
		c.JSON(http.StatusOK, result)
	}
}
