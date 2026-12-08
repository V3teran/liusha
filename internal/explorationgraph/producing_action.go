package explorationgraph

import (
	"context"
	"errors"
	"fmt"

	"github.com/V3teran/liusha/internal/framework/core"
)

// ErrNodeNotInTask 表示节点不存在，或不属于这个任务。
var ErrNodeNotInTask = errors.New("节点不存在或不属于本任务")

// ProducingAction 返回产出这个节点的动作：动作就是它自己；观察由执行它的动作产出；结果由假设坐实，
// 再往上是产出那条假设的动作——沿推导关系（generates）往上走，遇到的第一个动作即是。追不到动作的
// 节点（目标，或不是由动作产出的）返回 nil。节点不存在或不属于这个任务时返回 ErrNodeNotInTask。
//
// 动作做过的工具调用记在动作名下，从一条观察或结果找到它背后的调用，就是先找到这个动作。
func (s *Store) ProducingAction(ctx context.Context, taskID, nodeID string) (*Node, error) {
	node, err := s.GetNode(ctx, nodeID)
	if err != nil {
		if errors.Is(err, core.ErrGraphNodeNotFound) {
			return nil, ErrNodeNotInTask
		}
		return nil, fmt.Errorf("读取节点 %s: %w", nodeID, err)
	}
	if node == nil || node.TaskID != taskID {
		return nil, ErrNodeNotInTask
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
	// 往上走的步数以节点数为界：推导关系不成环，界只是防御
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
