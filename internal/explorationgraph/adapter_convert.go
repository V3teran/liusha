package explorationgraph

import (
	"encoding/json"

	"github.com/V3teran/liusha/internal/framework/core"
)

// ─────────────────────────────────────────────
// 辅助转换
// ─────────────────────────────────────────────

// convertGraphNodesToNodes 转换 GraphNode 列表为 Node 列表
func (s *Store) convertGraphNodesToNodes(graphNodes []*core.GraphNode) []Node {
	nodes := make([]Node, 0, len(graphNodes))
	for _, gn := range graphNodes {
		nodes = append(nodes, *s.graphNodeToNode(gn))
	}
	return nodes
}

// graphNodeToNode 通用图节点 → 探索图节点。类型化字段从 metadata 恢复，
// 其余 metadata 键序列化进 Node.Metadata（业务扩展位）。
func (s *Store) graphNodeToNode(graphNode *core.GraphNode) *Node {
	node := &Node{
		ID:        graphNode.ID,
		Kind:      core.NodeKind(graphNode.Kind),
		Content:   graphNode.Content,
		CreatedAt: graphNode.CreatedAt,
		UpdatedAt: graphNode.UpdatedAt,
		Version:   graphNode.Version,
	}

	// 从 Metadata 恢复类型化字段
	node.TaskID = graphNode.TaskID
	if sourceType, ok := graphNode.Metadata["source_type"].(string); ok {
		node.SourceType = SourceType(sourceType)
	}
	if priority, ok := graphNode.Metadata["priority"].(string); ok {
		node.Priority = Priority(priority)
	}

	// State
	if graphNode.State != "" {
		state := State(graphNode.State)
		node.State = &state
	}

	// Complexity
	if complexity, ok := graphNode.Metadata["complexity"].(string); ok {
		c := Complexity(complexity)
		node.Complexity = &c
	}

	// StateReason
	if stateReason, ok := graphNode.Metadata["state_reason"].(string); ok {
		node.StateReason = &stateReason
	}

	// 验证状态（仅假设观察）
	if status, ok := graphNode.Metadata[metaVerification].(string); ok {
		v := VerificationStatus(status)
		node.VerificationStatus = &v
	}

	node.Urgent, _ = graphNode.Metadata[metaUrgent].(bool)

	// 线索与其关闭批注（仅事实观察）：存的是对象，经 JSON 往返还原成类型
	node.Lead = typedFromMetadata[LeadSpec](graphNode.Metadata[metaLead])
	node.LeadClosed = typedFromMetadata[LeadClosure](graphNode.Metadata[metaLeadClosed])
	node.FactCorrected = typedFromMetadata[FactCorrection](graphNode.Metadata[metaFactCorrected])
	node.DirectionClosed = typedFromMetadata[DirectionClosure](graphNode.Metadata[metaDirectionClosed])

	// 收尾说明（仅根目标）
	if note, ok := graphNode.Metadata[metaWrapUpNote].(string); ok {
		node.WrapUpNote = note
	}

	// 验证认领者与失败次数（仅假设观察）
	if claimedBy, ok := graphNode.Metadata[metaVerifyClaimedBy].(string); ok {
		node.VerifyClaimedBy = claimedBy
	}
	if attemptsRaw, ok := graphNode.Metadata[metaVerifyAttempts]; ok {
		switch v := attemptsRaw.(type) {
		case float64:
			node.VerifyAttempts = int(v)
		case int:
			node.VerifyAttempts = v
		}
	}
	// 验证键哈希
	if hash, ok := graphNode.Metadata[metaClaimHash].(string); ok {
		node.ClaimHash = hash
	}

	// 其余键 → Node.Metadata（refute_reason / rejected_by 等业务扩展位）
	leftover := make(map[string]interface{}, len(graphNode.Metadata))
	for k, v := range graphNode.Metadata {
		if !typedMetadataKeys[k] {
			leftover[k] = v
		}
	}
	if len(leftover) > 0 {
		if b, err := json.Marshal(leftover); err == nil {
			node.Metadata = b
		}
	}

	return node
}

// convertGraphEdgesToEdges 转换 GraphEdge 列表为 Edge 列表
func (s *Store) convertGraphEdgesToEdges(graphEdges []*core.GraphEdge, taskID string) []Edge {
	edges := make([]Edge, 0, len(graphEdges))
	for _, ge := range graphEdges {
		edge := Edge{
			TaskID:    taskID,
			SrcID:     ge.From,
			Rel:       Relation(ge.Relation),
			DstID:     ge.To,
			CreatedAt: ge.CreatedAt,
		}

		edges = append(edges, edge)
	}
	return edges
}
