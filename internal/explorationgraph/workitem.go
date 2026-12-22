package explorationgraph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/framework/workgroup"
)

// ErrNotWorkItem 表示引用的编号不是一个存在的工作项，或不属于这个任务。消息里不留指向别处的引用。
var ErrNotWorkItem = errors.New("引用的工作项不存在，或不属于这个任务")

// workItemTitleRunes 是引用时保留的主文本长度：够人认出是哪一件事，整段指令在图上看。
const workItemTitleRunes = 200

// KindHypothesis 是假设在引用与结论归属里的类别：它在图上是带验证状态的观察，评估者验证的正是它，
// 时间线上按「假设」认它比按「观察」认得准。
const KindHypothesis = "hypothesis"

// WorkItemKind 是一件工作在消息引用、一轮结论归属里的类别：节点本来的类别，假设单列。
func (n *Node) WorkItemKind() string {
	if n.IsHypothesis() {
		return KindHypothesis
	}
	return string(n.Kind)
}

// titleField 是各类节点的主文本字段，与探索图卡片同一个取法。
var titleField = map[core.NodeKind]string{
	core.KindObjective:   "description",
	core.KindAction:      "instruction",
	core.KindObservation: "statement",
	core.KindResult:      "statement",
}

// Title 返回节点的主文本：目标取 description、动作取 instruction、观察与结果取 statement。
func (n *Node) Title() string {
	var content map[string]json.RawMessage
	if err := json.Unmarshal(n.Content, &content); err != nil {
		return ""
	}
	var text string
	if raw, ok := content[titleField[n.Kind]]; ok {
		_ = json.Unmarshal(raw, &text)
	}
	return strings.TrimSpace(text)
}

// WorkItems 按编号取一个任务里的工作项，给消息引用：节点与它此刻的主文本。返回顺序与传入的
// 编号一致；有任何一个不存在、或不属于这个任务即整体拒绝；库读不出来时原样交还错误，
// 不当成「不存在」。
func (s *Store) WorkItems(ctx context.Context, taskID string, ids []string) ([]workgroup.Ref, error) {
	items := make([]workgroup.Ref, 0, len(ids))
	for _, id := range ids {
		node, err := s.GetNode(ctx, id)
		if errors.Is(err, core.ErrGraphNodeNotFound) {
			return nil, fmt.Errorf("%w：%s", ErrNotWorkItem, id)
		}
		if err != nil {
			return nil, fmt.Errorf("读取工作项 %s: %w", id, err)
		}
		if node.TaskID != taskID {
			return nil, fmt.Errorf("%w：%s", ErrNotWorkItem, id)
		}
		items = append(items, workgroup.Ref{ID: node.ID, Kind: node.WorkItemKind(), Title: truncateRunes(node.Title(), workItemTitleRunes)})
	}
	return items, nil
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}
