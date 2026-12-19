package distill

import (
	"context"
	"fmt"

	"github.com/V3teran/liusha/internal/corpus"
	"github.com/V3teran/liusha/internal/framework/core"
)

// SettleAdoptions 给一个任务里还没了结的采用记录落定结局：照着某条知识做的动作做完了什么，这条
// 知识的这次采用就是什么——有产出即做成，付出过代价即没做成；没做成是因为人的决定、或动作
// 还没了结的，保持未了（见 standing）。与经验沉淀的材料同一套归类，不各判各的。
//
// 每一轮 run 的收尾都调用它（任务怎样结束都经过 run 的收尾）：任务还在进行时，在途的动作留给
// 以后的 run。已落定的结局不再改写。没有知识库（单测）或没有未了的记录时什么都不做。
func (s *Service) SettleAdoptions(ctx context.Context, taskID string) error {
	if s.adoptions == nil {
		return nil
	}
	adoptions, err := s.adoptions.AdoptionsOfTask(ctx, taskID)
	if err != nil {
		return fmt.Errorf("读取采用记录: %w", err)
	}
	pending := make(map[string]bool, len(adoptions))
	for _, a := range adoptions {
		if a.SettledAt == nil {
			pending[a.ActionID] = true
		}
	}
	if len(pending) == 0 {
		return nil
	}
	observations, err := s.graph.ListNodesByKind(ctx, taskID, core.KindObservation)
	if err != nil {
		return fmt.Errorf("读取观察节点: %w", err)
	}
	standings, err := s.standings(ctx, taskID, observations)
	if err != nil {
		return err
	}
	outcomes := make(map[string]corpus.AdoptionOutcome, len(pending))
	for _, st := range standings {
		if !pending[st.id] {
			continue
		}
		switch st.standing {
		case standingYielded:
			outcomes[st.id] = corpus.AdoptionSucceeded
		case standingFailed:
			outcomes[st.id] = corpus.AdoptionFailed
		}
	}
	return s.adoptions.SettleAdoptions(ctx, taskID, outcomes)
}
