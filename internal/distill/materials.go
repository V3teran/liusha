package distill

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/textx"
)

// 经验只能来自付出过代价的地方，材料因此分两类：弯路（证伪的主张、失败或被否决的动作、做完
// 却没有任何产出的动作）与正路（坐实的结果、确认的事实、有产出的动作）。被中止的动作不算：
// 它只是任务收口或目标调整时被收回，不含对错判断。

// material 是一条编号的提炼材料。
type material struct {
	ref    string // M1、M2……（按最终顺序编号）
	detour bool
	text   string
}

// 材料体量钳制：持续探索的图只增不减，无界材料会撑爆模型窗口（本调用没有上下文压缩，入口
// 限量是唯一防线）。单条截断，整体按桶优先级让位。
const (
	materialsMaxRunes = 24000
	materialMaxRunes  = 360
)

type statement struct {
	Statement   string `json:"statement"`
	Instruction string `json:"instruction"`
}

func readContent(n explorationgraph.Node) statement {
	var c statement
	if err := json.Unmarshal(n.Content, &c); err != nil {
		return statement{}
	}
	c.Statement, c.Instruction = strings.TrimSpace(c.Statement), strings.TrimSpace(c.Instruction)
	return c
}

// collect 从探索图汇集提炼材料。任何一类读失败即报错：缺了的那一类可能正是唯一的弯路，
// 把没采全当成「没有弯路」会以成功结束、队列不再重试。
func (s *Service) collect(ctx context.Context, taskID string) ([]material, error) {
	var detours, results, facts []string

	observations, err := s.graph.ListNodesByKind(ctx, taskID, core.KindObservation)
	if err != nil {
		return nil, fmt.Errorf("读取观察节点: %w", err)
	}
	for _, n := range observations {
		c := readContent(n)
		switch {
		case c.Statement == "":
		case n.IsFact():
			facts = append(facts, "确认的事实："+c.Statement)
		case n.HasVerificationStatus(explorationgraph.VerificationRefuted):
			// 只有检验过、没成立的主张是弯路；无定论的（人不允许复现、评估环节没跑通）主张没被
			// 检验，不能当作走错了的路
			detours = append(detours, refutedText(c.Statement, n.RefuteReason(), n.RefuteDetail()))
		}
	}

	resultNodes, err := s.graph.ListNodesByKind(ctx, taskID, core.KindResult)
	if err != nil {
		return nil, fmt.Errorf("读取结果节点: %w", err)
	}
	for _, n := range resultNodes {
		if c := readContent(n); c.Statement != "" {
			results = append(results, "坐实的结果："+c.Statement)
		}
	}

	actionDetours, yielded, err := s.actionMaterials(ctx, taskID, observations)
	if err != nil {
		return nil, err
	}
	return assembleMaterials(append(detours, actionDetours...), results, facts, yielded), nil
}

func refutedText(st, reason, detail string) string {
	t := "证伪的主张：" + st + "（原因：" + reason
	if detail != "" {
		t += "；说明：" + detail
	}
	return t + "）"
}

// actionMaterials 按动作的结局分类：失败、被否决、做完却没有产出任何观察的是弯路；有产出的
// 是正路（附产出数）。被中止与尚未结束的动作不入材料；因人的决定而没做成的不算弯路（见
// deniedByHuman，被人否决的同理）。obs 是任务的全部观察节点。
func (s *Service) actionMaterials(ctx context.Context, taskID string, obs []explorationgraph.Node) (detours, yielded []string, err error) {
	actions, err := s.graph.ListNodesByKind(ctx, taskID, core.KindAction)
	if err != nil {
		return nil, nil, fmt.Errorf("读取动作节点: %w", err)
	}
	edges, err := s.graph.ListEdgesByTask(ctx, taskID)
	if err != nil {
		return nil, nil, fmt.Errorf("读取边: %w", err)
	}
	// 只统计有实质信息量的观察（假设或杂记之外的事实）：动作零观察完结时执行者会补一条
	// CategoryNote 执行总结以维持图完整性，它不是动作的有效产出——与线索结算同一口径。
	informativeObs := make(map[string]bool, len(obs))
	for i := range obs {
		if obs[i].IsInformative() {
			informativeObs[obs[i].ID] = true
		}
	}
	produced := map[string]int{}
	for _, e := range edges {
		if e.Rel == explorationgraph.RelGenerates && informativeObs[e.DstID] {
			produced[e.SrcID]++
		}
	}
	for _, a := range actions {
		inst := readContent(a).Instruction
		if inst == "" || a.State == nil {
			continue
		}
		reason := ""
		if a.StateReason != nil && strings.TrimSpace(*a.StateReason) != "" {
			reason = "（原因：" + strings.TrimSpace(*a.StateReason) + "）"
		}
		switch *a.State {
		case explorationgraph.StateFailed:
			// 因人的决定而没做成的动作不是弯路：那是人对一次操作的取舍，记进知识库会把一时的管理
			// 决定当成跨任务的经验（没有产出的同理）
			if s.deniedByHuman(ctx, a) {
				continue
			}
			detours = append(detours, "失败的动作："+inst+reason)
		case explorationgraph.StateRejected:
			if s.deniedByHuman(ctx, a) {
				continue
			}
			detours = append(detours, "被否决的动作："+inst+reason)
		case explorationgraph.StateCompleted:
			if n := produced[a.ID]; n == 0 {
				if s.deniedByHuman(ctx, a) {
					continue
				}
				detours = append(detours, "没有任何产出的动作："+inst)
			} else {
				yielded = append(yielded, fmt.Sprintf("有产出的动作（%d 条观察）：%s", n, inst))
			}
		}
	}
	return detours, yielded, nil
}

// deniedByHuman 报告动作没做成或被否决是不是出于人的决定，两种来路：
//   - 最近一次要先经人批准的调用被人驳回：驳回的是那一次调用，动作带着理由做完其余部分，没做成
//     多半因为这一步不被允许；
//   - 动作被人否决（否决方 user）。监察者否决的不算——那是智能体自己走错了（重复、偏离目标）。
//
// 读不到审批时按普通动作处理。
func (s *Service) deniedByHuman(ctx context.Context, a explorationgraph.Node) bool {
	if a.RejectedBy() == explorationgraph.SourceUser {
		return true
	}
	id := a.ApprovalID()
	if id == "" {
		return false
	}
	r, err := s.graph.Approval(ctx, id)
	return err == nil && r.Status == approval.StatusRejected
}

// assembleMaterials 按桶优先级组装并编号：弯路、结果、事实、有产出的动作。单条截断；预算
// 耗尽后低优先级的桶让位，桶内保留最新的（最新转写反映任务终态），未纳入的条数显式说明。
// 各桶入参为创建序（旧→新）；第一个桶是弯路。
func assembleMaterials(detours []string, rest ...[]string) []material {
	buckets := append([][]string{detours}, rest...)
	total, dropped := 0, 0
	full := false
	var out []material
	for bi, bucket := range buckets {
		if full {
			dropped += len(bucket)
			continue
		}
		kept := make([]string, 0, len(bucket))
		for i := len(bucket) - 1; i >= 0; i-- {
			text := textx.TruncateRunes(bucket[i], materialMaxRunes, "…（截断）")
			n := len([]rune(text))
			if total+n > materialsMaxRunes && len(out)+len(kept) > 0 {
				full = true
				dropped += i + 1
				break
			}
			total += n
			kept = append(kept, text)
		}
		for i := len(kept) - 1; i >= 0; i-- { // 新→旧收集，按时间正序编入
			out = append(out, material{detour: bi == 0, text: kept[i]})
		}
	}
	for i := range out {
		out[i].ref = fmt.Sprintf("M%d", i+1)
	}
	if dropped > 0 {
		out = append(out, material{text: fmt.Sprintf("（另有 %d 条较早的材料因体量上限未列出）", dropped)})
	}
	return out
}

// hasDetour 报告材料里是否有弯路：没有吃过亏就没有可沉淀的经验，不必调用 LLM。
func hasDetour(ms []material) bool {
	for _, m := range ms {
		if m.detour {
			return true
		}
	}
	return false
}

// renderMaterials 写出材料：弯路带【弯路】标注，供经验引用。
func renderMaterials(ms []material) string {
	var b strings.Builder
	for _, m := range ms {
		switch {
		case m.ref == "":
			b.WriteString(m.text)
		case m.detour:
			fmt.Fprintf(&b, "[%s]【弯路】%s", m.ref, m.text)
		default:
			fmt.Fprintf(&b, "[%s] %s", m.ref, m.text)
		}
		b.WriteByte('\n')
	}
	return b.String()
}
