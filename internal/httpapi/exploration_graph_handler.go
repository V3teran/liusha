package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/finding"
	"github.com/V3teran/liusha/internal/task"
)

// ExplorationGraphAPI 是探索图读取的窄接口（*explorationgraph.Store 满足）。探索图属于任务，
// 一律按任务 ID 取。
type ExplorationGraphAPI interface {
	ListNodesByTask(ctx context.Context, taskID string, kind string) ([]explorationgraph.Node, error)
	ListEdgesByTask(ctx context.Context, taskID string) ([]explorationgraph.Edge, error)
	// ListVerificationsByTask 读验证审计链（时间倒序；每条的 node_id 指向被验证的假设节点）。
	ListVerificationsByTask(ctx context.Context, taskID string, limit int) ([]explorationgraph.Verification, error)
	// NodeApprovals 读任务里有过审批的节点各自最近一次的审批，按节点 ID 索引。
	NodeApprovals(ctx context.Context, taskID string) (map[string]approval.Request, error)
	// Settlement 结算任务：各类事项的结局与还没交代的事（见 explorationgraph.Settlement）。
	Settlement(ctx context.Context, taskID string) (explorationgraph.Settlement, error)
	// Leads 读任务里的全部线索与各自由图推导出的处境（见 explorationgraph.Store.Leads）。
	Leads(ctx context.Context, taskID string) ([]explorationgraph.Lead, error)
}

// TaskReader 读任务行（*task.Store 满足）。任务名下资源的接口据此区分「任务不存在」（404）
// 与「任务还没有数据」（空结果）。不存在时返回包裹 pgx.ErrNoRows 的错误。
type TaskReader interface {
	GetByID(ctx context.Context, id string) (task.Task, error)
}

// GraphNodeResponse 是探索图接口返回的单节点视图：保留探索图节点全部字段，
// 并在结果节点带主张类别时附上词表展示名（词表唯一出处在 finding，前端不另存映射）；
// 有过审批的节点带上它最近一次的审批（节点上只记着审批 ID，等不等批准之外的事——人决定
// 过没有、决定是什么——在审批表里）。
//
// 已关闭的线索带上它此刻的关闭（LeadClosure）：与规划者看到的是同一份推导——规划层的关闭决定、
// 跟进动作的结局（有结论、干涸、被否决）、依据的事实被更正，先到的为准。节点自身的 lead_closed
// 只是其中规划层写下的那一种，由跟进结局与事实更正推导出的关闭不落在节点上；页面按 LeadClosure
// 显示，不自己再推一遍。
type GraphNodeResponse struct {
	explorationgraph.Node
	ClassName   string                        `json:"class_name,omitempty"`
	Approval    *approval.Request             `json:"approval,omitempty"`
	LeadClosure *explorationgraph.LeadClosure `json:"lead_closure,omitempty"`
}

// GraphResponse 是完整探索图响应。
type GraphResponse struct {
	Nodes []GraphNodeResponse     `json:"nodes"`
	Edges []explorationgraph.Edge `json:"edges"`
}

// nodeClassName 为结果节点解析主张类别的展示名：词表内取展示名（如 flag → Flag、
// sql_injection → SQL 注入），词表外（自定义场景自拟的新类别）原样保留，无类别或非结果节点为空。
func nodeClassName(n explorationgraph.Node) string {
	if !n.IsResult() || len(n.Metadata) == 0 {
		return ""
	}
	var meta struct {
		ClaimClass string `json:"claim_class"`
	}
	if json.Unmarshal(n.Metadata, &meta) != nil {
		return ""
	}
	raw := strings.TrimSpace(meta.ClaimClass)
	if raw == "" {
		return ""
	}
	if finding.ValidClass(raw) {
		return finding.Class(strings.ToLower(raw)).Name
	}
	return raw
}

// defaultVerificationLimit 是验证审计链缺省读取的条数。
const defaultVerificationLimit = 200

// requireTask 确认路径里的任务存在：不存在 404，查询失败 500；返回 false 时响应已写出。
func requireTask(c *gin.Context, tasks TaskReader) bool {
	if _, err := tasks.GetByID(c.Request.Context(), c.Param("id")); err != nil {
		respondErr(c, http.StatusInternalServerError, err)
		return false
	}
	return true
}

// getTaskGraphHandler 处理 GET /tasks/:id/exploration/graph：任务的完整探索图（节点 + 边）。
func getTaskGraphHandler(tasks TaskReader, graph ExplorationGraphAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !requireTask(c, tasks) {
			return
		}
		ctx, taskID := c.Request.Context(), c.Param("id")
		nodes, err := graph.ListNodesByTask(ctx, taskID, "")
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		edges, err := graph.ListEdgesByTask(ctx, taskID)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		approvals, err := graph.NodeApprovals(ctx, taskID)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		leads, err := graph.Leads(ctx, taskID)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		closures := make(map[string]*explorationgraph.LeadClosure, len(leads))
		for _, l := range leads {
			if l.Closed() {
				closures[l.ID] = l.Closure
			}
		}
		outNodes := make([]GraphNodeResponse, len(nodes))
		for i, n := range nodes {
			out := GraphNodeResponse{Node: n, ClassName: nodeClassName(n), LeadClosure: closures[n.ID]}
			if a, ok := approvals[n.ID]; ok {
				out.Approval = &a
			}
			outNodes[i] = out
		}
		if edges == nil {
			edges = []explorationgraph.Edge{}
		}
		c.JSON(http.StatusOK, GraphResponse{Nodes: outNodes, Edges: edges})
	}
}

// getTaskSettlementHandler 处理 GET /tasks/:id/exploration/settlement：任务的结算——每一件进过账
// 的事各自落到了哪里，还有哪些没有交代。任务进行中也可以读（此刻的账）。
func getTaskSettlementHandler(tasks TaskReader, graph ExplorationGraphAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !requireTask(c, tasks) {
			return
		}
		st, err := graph.Settlement(c.Request.Context(), c.Param("id"))
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		c.JSON(http.StatusOK, settlementJSON(st))
	}
}

// settlementJSON 把结算序列化成 wire 形状：空清单给空数组而不是 null，前端不必判空。
func settlementJSON(st explorationgraph.Settlement) explorationgraph.Settlement {
	for _, list := range []*[]explorationgraph.SettlementItem{
		&st.Outstanding.Leads, &st.Outstanding.Directions, &st.Outstanding.Hypotheses, &st.Outstanding.Actions,
	} {
		if *list == nil {
			*list = []explorationgraph.SettlementItem{}
		}
	}
	if st.Disputed == nil {
		st.Disputed = []explorationgraph.SettlementItem{}
	}
	return st
}

// getTaskVerificationsHandler 处理 GET /tasks/:id/exploration/verifications?limit=：任务的验证
// 审计链（坐实与证伪的机器证据，node_id 回挂图节点）。
func getTaskVerificationsHandler(tasks TaskReader, graph ExplorationGraphAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !requireTask(c, tasks) {
			return
		}
		limit := defaultVerificationLimit
		if n, err := strconv.Atoi(c.Query("limit")); err == nil && n > 0 {
			limit = n
		}
		verifications, err := graph.ListVerificationsByTask(c.Request.Context(), c.Param("id"), limit)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		if verifications == nil {
			verifications = []explorationgraph.Verification{}
		}
		c.JSON(http.StatusOK, gin.H{"verifications": verifications})
	}
}
