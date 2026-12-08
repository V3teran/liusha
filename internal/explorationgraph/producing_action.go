package explorationgraph

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/V3teran/liusha/internal/framework/core"
)

// ErrNodeNotInTask 表示节点不存在，或不属于这个任务。
var ErrNodeNotInTask = errors.New("节点不存在或不属于本任务")

// ErrNodeRefAmbiguous 表示节点编号的前缀在本任务里对应不止一个节点。
var ErrNodeRefAmbiguous = errors.New("节点编号的前缀对应不止一个节点")

// MinNodeRefLen 是节点编号前缀至少几位。引用节点时常只写编号的开头（实测规划者在指令里写「事实
// 5cf9a474」，执行者照抄去查）：8 位在一个任务的节点里实际不会撞，与版本库用短哈希同一个做法。
const MinNodeRefLen = 8

// ProducingAction 返回产出这个节点的动作：动作就是它自己；观察由执行它的动作产出；结果由假设坐实，
// 再往上是产出那条假设的动作——沿推导关系（generates）往上走，遇到的第一个动作即是。追不到动作的
// 节点（目标，或不是由动作产出的）返回 nil。
//
// ref 是完整的节点编号，或它在本任务里唯一的前缀（至少 MinNodeRefLen 位）。节点不存在或不属于这个
// 任务时返回 ErrNodeNotInTask；前缀对应不止一个节点时返回 ErrNodeRefAmbiguous。
//
// 动作做过的工具调用记在动作名下，从一条观察或结果找到它背后的调用，就是先找到这个动作。
func (s *Store) ProducingAction(ctx context.Context, taskID, ref string) (*Node, error) {
	node, err := s.resolveNodeRef(ctx, taskID, ref)
	if err != nil {
		return nil, err
	}
	if node.IsAction() {
		return node, nil
	}
	edges, err := s.ListEdgesByTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	producer := make(map[string]string, len(edges)) // 节点 → 推导出它的节点
	for _, e := range edges {
		if e.Rel == RelGenerates {
			producer[e.DstID] = e.SrcID
		}
	}
	// 往上走的步数以边数为界：推导关系不成环，界只是防御
	for id, steps := node.ID, 0; steps < len(edges); steps++ {
		src, ok := producer[id]
		if !ok {
			return nil, nil
		}
		up, err := s.GetNode(ctx, src)
		if err != nil {
			return nil, fmt.Errorf("读取节点 %s: %w", src, err)
		}
		if up.IsAction() {
			return up, nil
		}
		id = up.ID
	}
	return nil, nil
}

// resolveNodeRef 按完整编号或本任务里唯一的编号前缀找到节点。
func (s *Store) resolveNodeRef(ctx context.Context, taskID, ref string) (*Node, error) {
	ref = strings.ToLower(strings.TrimSpace(ref))
	if _, err := uuid.Parse(ref); err == nil {
		node, err := s.GetNode(ctx, ref)
		if err != nil {
			if errors.Is(err, core.ErrGraphNodeNotFound) {
				return nil, ErrNodeNotInTask
			}
			return nil, fmt.Errorf("读取节点 %s: %w", ref, err)
		}
		if node == nil || node.TaskID != taskID {
			return nil, ErrNodeNotInTask
		}
		return node, nil
	}
	if len(ref) < MinNodeRefLen {
		return nil, ErrNodeNotInTask
	}
	nodes, err := s.ListNodesByTask(ctx, taskID, "")
	if err != nil {
		return nil, fmt.Errorf("列出本任务的节点: %w", err)
	}
	var found *Node
	for i := range nodes {
		if !strings.HasPrefix(nodes[i].ID, ref) {
			continue
		}
		if found != nil {
			return nil, ErrNodeRefAmbiguous
		}
		found = &nodes[i]
	}
	if found == nil {
		return nil, ErrNodeNotInTask
	}
	return found, nil
}
