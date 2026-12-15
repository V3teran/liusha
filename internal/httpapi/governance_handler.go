package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/constraint"
	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/task"
)

// 约束与人工审批的接口：
//
//	GET/POST       /constraints               通用约束（全部任务、四个智能体都遵守）
//	PUT/DELETE     /constraints/:id
//	GET/POST       /approval-rules            审批规则（哪些操作做之前要先经人批准）
//	GET            /approval-rules/catalog    能写规则的工具与参数（执行者与评估者能调用的工具）
//	POST           /approval-rules/batch      一次启用、停用或删除多条 {ids, action: enable|disable|delete}
//	PUT/DELETE     /approval-rules/:id        （出厂规则删除留标记）
//	POST           /approval-rules/:id/restore  恢复被删除的出厂规则
//	PUT            /assignments/:id/constraints  改写批次约束（同一批全部任务从下一次推理起生效）
//	GET            /approvals                 收件箱（?status=pending|all&task=&limit=&offset=）
//	GET            /approvals/count          要人批准的审批数（导航角标）
//	GET            /approvals/:id             一次审批的详情（时间线卡片、探索图详情按 ID 现取）
//	POST           /approvals/:id/decision    人的决定 {decision: approve|reject, note}

// ConstraintsAPI 读写通用约束（*configstore.Store 满足，写经三级缓存的失效广播）。
type ConstraintsAPI interface {
	StandingConstraints(ctx context.Context) ([]constraint.Standing, error)
	CreateStandingConstraint(ctx context.Context, body string, enabled bool) (constraint.Standing, error)
	UpdateStandingConstraint(ctx context.Context, id, body string, enabled bool) (constraint.Standing, error)
	DeleteStandingConstraint(ctx context.Context, id string) (constraint.Standing, error)
}

// ApprovalRulesAPI 读写审批规则（*configstore.Store 满足）。删除与恢复返回被删、被恢复的那一条——
// 审计要记下是哪一条；批量启停返回真正改了启停的规则编号。
type ApprovalRulesAPI interface {
	ApprovalRules(ctx context.Context) ([]approval.Rule, error)
	OperationCatalog() []registry.OperationSpec
	CreateApprovalRule(ctx context.Context, d approval.RuleDraft) (approval.Rule, error)
	UpdateApprovalRule(ctx context.Context, id string, d approval.RuleDraft) (approval.Rule, error)
	DeleteApprovalRule(ctx context.Context, id string) (approval.Rule, error)
	RestoreApprovalRule(ctx context.Context, id string) (approval.Rule, error)
	SetApprovalRulesEnabled(ctx context.Context, ids []string, enabled bool) ([]approval.Rule, error)
	DeleteApprovalRules(ctx context.Context, ids []string) ([]approval.Rule, error)
}

// ApprovalsAPI 读审批（*approval.Store 满足）。
type ApprovalsAPI interface {
	List(ctx context.Context, f approval.Filter) ([]approval.Item, int, error)
	Get(ctx context.Context, id string) (approval.Item, error)
	CountPending(ctx context.Context) (int, error)
}

// GovernanceAPI 落定人对审批的决定、改写批次约束（*dispatch.Service 满足）：与运行中引导同一
// 写法——锁任务行、连同时间线回执一个事务，提交后唤醒没有在跑的任务。
type GovernanceAPI interface {
	DecideApproval(ctx context.Context, taskID, approvalID string, d approval.Decision) (approval.Request, error)
	UpdateBatchConstraints(ctx context.Context, assignmentID, text string) error
}

func registerGovernanceRoutes(r gin.IRouter, d Deps) {
	if d.Constraints != nil {
		r.GET("/constraints", listConstraintsHandler(d.Constraints))
		r.POST("/constraints", createConstraintHandler(d.Constraints, d.OpAudit))
		r.PUT("/constraints/:id", uuidID, updateConstraintHandler(d.Constraints, d.OpAudit))
		r.DELETE("/constraints/:id", uuidID, deleteConstraintHandler(d.Constraints, d.OpAudit))
	}
	if d.ApprovalRules != nil {
		r.GET("/approval-rules", listApprovalRulesHandler(d.ApprovalRules))
		r.GET("/approval-rules/catalog", approvalCatalogHandler(d.ApprovalRules))
		r.POST("/approval-rules", createApprovalRuleHandler(d.ApprovalRules, d.OpAudit))
		r.POST("/approval-rules/batch", batchApprovalRulesHandler(d.ApprovalRules, d.OpAudit))
		r.PUT("/approval-rules/:id", uuidID, updateApprovalRuleHandler(d.ApprovalRules, d.OpAudit))
		r.DELETE("/approval-rules/:id", uuidID, deleteApprovalRuleHandler(d.ApprovalRules, d.OpAudit))
		r.POST("/approval-rules/:id/restore", uuidID, restoreApprovalRuleHandler(d.ApprovalRules, d.OpAudit))
	}
	if d.Approvals != nil {
		r.GET("/approvals", listApprovalsHandler(d.Approvals))
		r.GET("/approvals/count", countApprovalsHandler(d.Approvals))
		r.GET("/approvals/:id", uuidID, getApprovalHandler(d.Approvals))
		if d.Governance != nil {
			r.POST("/approvals/:id/decision", uuidID, decideApprovalHandler(d.Approvals, d.Governance, d.OpAudit))
		}
	}
	if d.Governance != nil {
		r.PUT("/assignments/:id/constraints", uuidID, updateBatchConstraintsHandler(d.Governance, d.OpAudit))
	}
}

// ── 通用约束 ─────────────────────────────────────────────────────────

type constraintBody struct {
	Body    string `json:"body"`
	Enabled *bool  `json:"enabled"`
}

func (b constraintBody) enabled() bool { return b.Enabled == nil || *b.Enabled }

// requiredEnabled 是修改时启用状态的取值：PUT 是整体替换，enabled 必须给出。漏了它若按缺省
// （启用）算，一次只改正文的修改会把一条停用的约束悄悄重新启用——管控被无声地放宽。
func (b constraintBody) requiredEnabled() (bool, error) {
	if b.Enabled == nil {
		return false, errors.New("修改要带上 enabled（true 或 false）")
	}
	return *b.Enabled, nil
}

func listConstraintsHandler(api ConstraintsAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		list, err := api.StandingConstraints(c.Request.Context())
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"constraints": list})
	}
}

func createConstraintHandler(api ConstraintsAPI, aud OpAudit) gin.HandlerFunc {
	return func(c *gin.Context) {
		var b constraintBody
		if err := c.ShouldBindJSON(&b); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体非法: " + err.Error()})
			return
		}
		created, err := api.CreateStandingConstraint(c.Request.Context(), b.Body, b.enabled())
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		appendOpAudit(c, aud, audit.ActionConstraintSet, "constraint", created.ID, gin.H{"code": created.Code, "body": created.Body, "enabled": created.Enabled})
		c.JSON(http.StatusCreated, gin.H{"constraint": created})
	}
}

func updateConstraintHandler(api ConstraintsAPI, aud OpAudit) gin.HandlerFunc {
	return func(c *gin.Context) {
		var b constraintBody
		if err := c.ShouldBindJSON(&b); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体非法: " + err.Error()})
			return
		}
		enabled, err := b.requiredEnabled()
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		updated, err := api.UpdateStandingConstraint(c.Request.Context(), c.Param("id"), b.Body, enabled)
		if errors.Is(err, constraint.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
			return
		}
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		appendOpAudit(c, aud, audit.ActionConstraintSet, "constraint", updated.ID, gin.H{"code": updated.Code, "body": updated.Body, "enabled": updated.Enabled})
		c.JSON(http.StatusOK, gin.H{"constraint": updated})
	}
}

func deleteConstraintHandler(api ConstraintsAPI, aud OpAudit) gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.Param("id")
		deleted, err := api.DeleteStandingConstraint(c.Request.Context(), id)
		if errors.Is(err, constraint.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
			return
		}
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		// 行已经不在了，审计是它唯一的痕迹：编号、正文与启停都记下来
		appendOpAudit(c, aud, audit.ActionConstraintDelete, "constraint", deleted.ID,
			gin.H{"code": deleted.Code, "body": deleted.Body, "enabled": deleted.Enabled})
		c.JSON(http.StatusOK, gin.H{"ok": true})
	}
}

// ── 审批规则 ─────────────────────────────────────────────────────────

// approvalRuleBody 是新建 / 修改一条审批规则的请求体。triggers 是触发条件（见 approval.Trigger）；
// scenarios 为 null = 全部任务适用，点名场景时至少一个。
type approvalRuleBody struct {
	Name        string             `json:"name"`
	Description string             `json:"description"`
	Triggers    []approval.Trigger `json:"triggers"`
	Scenarios   []string           `json:"scenarios"`
	Enabled     *bool              `json:"enabled"`
}

func (b approvalRuleBody) draft() approval.RuleDraft {
	return approval.RuleDraft{Name: b.Name, Description: b.Description, Triggers: b.Triggers, Scenarios: b.Scenarios,
		Enabled: b.Enabled == nil || *b.Enabled}
}

// updateDraft 是修改一条规则的入参：enabled 必须给出（理由见 constraintBody.requiredEnabled）。
func (b approvalRuleBody) updateDraft() (approval.RuleDraft, error) {
	if b.Enabled == nil {
		return approval.RuleDraft{}, errors.New("修改要带上 enabled（true 或 false）")
	}
	d := b.draft()
	d.Enabled = *b.Enabled
	return d, nil
}

// approvalCatalogHandler 返回能写规则的工具与参数：执行者与评估者能调用的工具，各自操作的参数与固定取值。
func approvalCatalogHandler(api ApprovalRulesAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"tools": api.OperationCatalog()})
	}
}

func restoreApprovalRuleHandler(api ApprovalRulesAPI, aud OpAudit) gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.Param("id")
		restored, err := api.RestoreApprovalRule(c.Request.Context(), id)
		if errors.Is(err, approval.ErrRuleNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "不是被删除的出厂规则"})
			return
		}
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		appendOpAudit(c, aud, audit.ActionApprovalRuleRestore, "approval_rule", id, gin.H{"code": restored.Code, "name": restored.Name})
		c.JSON(http.StatusOK, gin.H{"ok": true})
	}
}

func listApprovalRulesHandler(api ApprovalRulesAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		list, err := api.ApprovalRules(c.Request.Context())
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"rules": list})
	}
}

func createApprovalRuleHandler(api ApprovalRulesAPI, aud OpAudit) gin.HandlerFunc {
	return func(c *gin.Context) {
		var b approvalRuleBody
		if err := c.ShouldBindJSON(&b); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体非法: " + err.Error()})
			return
		}
		created, err := api.CreateApprovalRule(c.Request.Context(), b.draft())
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		appendOpAudit(c, aud, audit.ActionApprovalRuleSet, "approval_rule", created.ID, ruleAuditMeta(created))
		c.JSON(http.StatusCreated, gin.H{"rule": created})
	}
}

func updateApprovalRuleHandler(api ApprovalRulesAPI, aud OpAudit) gin.HandlerFunc {
	return func(c *gin.Context) {
		var b approvalRuleBody
		if err := c.ShouldBindJSON(&b); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体非法: " + err.Error()})
			return
		}
		d, err := b.updateDraft()
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		updated, err := api.UpdateApprovalRule(c.Request.Context(), c.Param("id"), d)
		if errors.Is(err, approval.ErrRuleNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
			return
		}
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		appendOpAudit(c, aud, audit.ActionApprovalRuleSet, "approval_rule", updated.ID, ruleAuditMeta(updated))
		c.JSON(http.StatusOK, gin.H{"rule": updated})
	}
}

func deleteApprovalRuleHandler(api ApprovalRulesAPI, aud OpAudit) gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.Param("id")
		deleted, err := api.DeleteApprovalRule(c.Request.Context(), id)
		if errors.Is(err, approval.ErrRuleNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
			return
		}
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		// 自建规则删了行就没了，审计是它唯一的痕迹：整条规则的内容都记下来
		appendOpAudit(c, aud, audit.ActionApprovalRuleDelete, "approval_rule", deleted.ID, ruleAuditMeta(deleted))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	}
}

// maxBatchRules 是一次批量操作至多点名的规则数。
const maxBatchRules = 200

// batchApprovalRulesHandler 一次启用、停用或删除多条规则：一条语句做完，要么都成、要么都不成；
// 启用时按改完之后的样子核对合计上限（超了 400，一条都不改）。返回实际改动的条数，审计也只记
// 真正改了的那些（已经是这个状态的、已被删除的不算）。
func batchApprovalRulesHandler(api ApprovalRulesAPI, aud OpAudit) gin.HandlerFunc {
	return func(c *gin.Context) {
		var b struct {
			IDs    []string `json:"ids"`
			Action string   `json:"action"`
		}
		if err := c.ShouldBindJSON(&b); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体非法: " + err.Error()})
			return
		}
		if len(b.IDs) == 0 || len(b.IDs) > maxBatchRules {
			c.JSON(http.StatusBadRequest, gin.H{"error": "ids 要列出 1 到 " + strconv.Itoa(maxBatchRules) + " 条规则"})
			return
		}
		for _, id := range b.IDs {
			if _, err := uuid.Parse(id); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "ids 里有不合法的规则 ID：" + id})
				return
			}
		}
		ctx := c.Request.Context()
		switch b.Action {
		case "enable", "disable":
			changed, err := api.SetApprovalRulesEnabled(ctx, b.IDs, b.Action == "enable")
			if err != nil {
				respondErr(c, http.StatusInternalServerError, err)
				return
			}
			for _, r := range changed {
				meta := ruleAuditMeta(r)
				meta["batch"] = true
				appendOpAudit(c, aud, audit.ActionApprovalRuleSet, "approval_rule", r.ID, meta)
			}
			c.JSON(http.StatusOK, gin.H{"affected": len(changed)})
		case "delete":
			deleted, err := api.DeleteApprovalRules(ctx, b.IDs)
			if err != nil {
				respondErr(c, http.StatusInternalServerError, err)
				return
			}
			for _, r := range deleted {
				appendOpAudit(c, aud, audit.ActionApprovalRuleDelete, "approval_rule", r.ID, ruleAuditMeta(r))
			}
			c.JSON(http.StatusOK, gin.H{"affected": len(deleted)})
		default:
			c.JSON(http.StatusBadRequest, gin.H{"error": "action 只能是 enable、disable 或 delete"})
		}
	}
}

func ruleAuditMeta(r approval.Rule) gin.H {
	return gin.H{"code": r.Code, "name": r.Name, "description": r.Description, "triggers": r.Triggers, "scenarios": r.Scenarios, "enabled": r.Enabled}
}

// ── 审批 ─────────────────────────────────────────────────────────────

func listApprovalsHandler(api ApprovalsAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		f := approval.Filter{TaskID: c.Query("task")}
		switch c.DefaultQuery("status", "pending") {
		case "pending":
			f.Pending = true
		case "all":
		default:
			c.JSON(http.StatusBadRequest, gin.H{"error": "status 只能是 pending 或 all"})
			return
		}
		if _, perr := uuid.Parse(f.TaskID); f.TaskID != "" && perr != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "task 不是合法的任务 ID"})
			return
		}
		var err error
		if f.Limit, err = boundedQueryInt(c, "limit", 50, 1, 200); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		if f.Offset, err = boundedQueryInt(c, "offset", 0, 0, 1<<30); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		items, total, err := api.List(c.Request.Context(), f)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"approvals": items, "total": total})
	}
}

func countApprovalsHandler(api ApprovalsAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		n, err := api.CountPending(c.Request.Context())
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"pending": n})
	}
}

func getApprovalHandler(api ApprovalsAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		it, err := api.Get(c.Request.Context(), c.Param("id"))
		if errors.Is(err, approval.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
			return
		}
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"approval": it})
	}
}

// decisionBody 是人对一次审批的决定：decision 为 approve（批注可空）或 reject（理由必填）；
// veto_action 为真时连动作一起否决——只对执行者的申请成立（这个操作在本任务里不再执行，动作的
// 其余部分也不做）。
type decisionBody struct {
	Decision   string `json:"decision"`
	Note       string `json:"note"`
	VetoAction bool   `json:"veto_action"`
}

func decideApprovalHandler(api ApprovalsAPI, gov GovernanceAPI, aud OpAudit) gin.HandlerFunc {
	return func(c *gin.Context) {
		var b decisionBody
		if err := c.ShouldBindJSON(&b); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体非法: " + err.Error()})
			return
		}
		var approve bool
		switch b.Decision {
		case "approve":
			approve = true
		case "reject":
		default:
			c.JSON(http.StatusBadRequest, gin.H{"error": "decision 只能是 approve 或 reject"})
			return
		}
		ctx := c.Request.Context()
		it, err := api.Get(ctx, c.Param("id"))
		if errors.Is(err, approval.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
			return
		}
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		d := approval.Decision{Approve: approve, VetoAction: b.VetoAction, By: actorName(c), Note: b.Note}
		decided, err := gov.DecideApproval(ctx, it.TaskID, it.ID, d)
		switch {
		case errors.Is(err, approval.ErrNoteRequired), errors.Is(err, approval.ErrInvalid), errors.Is(err, approval.ErrVetoNotAllowed):
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		case errors.Is(err, approval.ErrNotFound):
			c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
			return
		case errors.Is(err, approval.ErrSettled):
			c.JSON(http.StatusConflict, gin.H{"error": "这次审批已处理或已收回"})
			return
		case errors.Is(err, task.ErrNotActive):
			c.JSON(http.StatusConflict, gin.H{"error": "任务已结束，审批随之收回"})
			return
		case err != nil:
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		action := audit.ActionApprovalReject
		if approve {
			action = audit.ActionApprovalApprove
		}
		appendOpAudit(c, aud, action, "approval", decided.ID, gin.H{
			"task_id": decided.TaskID, "rule_code": decided.RuleCode, "requested_by": decided.RequestedBy, "note": decided.Note,
			"veto_action": decided.VetoAction,
		})
		c.JSON(http.StatusOK, gin.H{"approval": decided})
	}
}

// ── 批次约束 ─────────────────────────────────────────────────────────

func updateBatchConstraintsHandler(gov GovernanceAPI, aud OpAudit) gin.HandlerFunc {
	return func(c *gin.Context) {
		var b struct {
			Constraints string `json:"constraints"`
		}
		if err := c.ShouldBindJSON(&b); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体非法: " + err.Error()})
			return
		}
		id := c.Param("id")
		if err := gov.UpdateBatchConstraints(c.Request.Context(), id, b.Constraints); err != nil {
			respondErr(c, http.StatusInternalServerError, err) // 不存在 404、过长 400 由 respondErr 收敛
			return
		}
		appendOpAudit(c, aud, audit.ActionBatchConstraintSet, "assignment", id, gin.H{"constraints": strings.TrimSpace(b.Constraints)})
		c.JSON(http.StatusOK, gin.H{"ok": true})
	}
}

// ── 公共 ─────────────────────────────────────────────────────────────

// OpAudit 是操作审计出口（*audit.Store 满足）：控制台里会改动东西的接口在成功后经 appendOpAudit
// 落一条，详情记什么见各处理器。nil 时不落（单测装配），生产必配。
type OpAudit interface {
	Append(ctx context.Context, e audit.Event) (int64, error)
}

// actorName 是当前操作者在审计与审批记录里的写法。
func actorName(c *gin.Context) string {
	if name := c.GetString(ctxAccountName); name != "" {
		return authActorPrefix + name
	}
	return authActorAnon
}

// appendOpAudit 落一条操作审计（写入失败只记日志，不阻塞操作本身）。
func appendOpAudit(c *gin.Context, aud OpAudit, action, kind, id string, meta gin.H) {
	if aud == nil {
		return
	}
	var raw json.RawMessage
	if meta != nil {
		if b, err := json.Marshal(meta); err == nil {
			raw = b
		}
	}
	if _, err := aud.Append(c.Request.Context(), audit.Event{
		Actor: actorName(c), Action: action, TargetKind: kind, TargetID: id, Metadata: raw,
	}); err != nil {
		apiLog.Error().Err(err).Str("action", action).Str("target", id).Msg("操作审计写入失败")
	}
}

// boundedQueryInt 读一个有上下界的整数查询参数（缺省 def）。
func boundedQueryInt(c *gin.Context, key string, def, lo, hi int) (int, error) {
	raw := c.Query(key)
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < lo || n > hi {
		return 0, errors.New(key + " 取值非法")
	}
	return n, nil
}
