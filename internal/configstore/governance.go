package configstore

import (
	"context"
	"fmt"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/builtin"
	"github.com/V3teran/liusha/internal/cachestore"
	"github.com/V3teran/liusha/internal/constraint"
	"github.com/V3teran/liusha/internal/registry"
)

const (
	keyStandingConstraints = "configstore:standing_constraints"
	keyApprovalRules       = "configstore:approval_rules"
)

// ── 通用约束 ─────────────────────────────────────────────────────────

// StandingConstraints 返回全部通用约束（含停用的，按编号）。
func (s *Store) StandingConstraints(ctx context.Context) ([]constraint.Standing, error) {
	return cachestore.ReadThrough(ctx, s.cache, keyStandingConstraints,
		func([]constraint.Standing) []string { return []string{keyStandingConstraints} },
		s.constraints.List)
}

// CreateStandingConstraint 新建一条通用约束。
func (s *Store) CreateStandingConstraint(ctx context.Context, body string, enabled bool) (constraint.Standing, error) {
	body, err := constraint.NormalizeStanding(body)
	if err != nil {
		return constraint.Standing{}, err
	}
	if err := s.checkStandingTotal(ctx, "", body, enabled); err != nil {
		return constraint.Standing{}, err
	}
	c, err := s.constraints.Create(ctx, body, enabled)
	if err != nil {
		return constraint.Standing{}, err
	}
	s.cache.Invalidate(ctx, keyStandingConstraints)
	return c, nil
}

// UpdateStandingConstraint 修改一条通用约束。
func (s *Store) UpdateStandingConstraint(ctx context.Context, id, body string, enabled bool) (constraint.Standing, error) {
	body, err := constraint.NormalizeStanding(body)
	if err != nil {
		return constraint.Standing{}, err
	}
	if err := s.checkStandingTotal(ctx, id, body, enabled); err != nil {
		return constraint.Standing{}, err
	}
	c, err := s.constraints.Update(ctx, id, body, enabled)
	if err != nil {
		return constraint.Standing{}, err
	}
	s.cache.Invalidate(ctx, keyStandingConstraints)
	return c, nil
}

// checkStandingTotal 核对启用的通用约束合计不超上限（见 constraint.MaxStandingTotalRunes）：id 是
// 正在修改的那一条，它将被 body 替换，不在其余之列。其余的经缓存读——两个请求同时写入时都可能
// 通过核对、合计略超，不碍事：拦的是堆到把系统提示词顶破的程度。
func (s *Store) checkStandingTotal(ctx context.Context, id, body string, enabled bool) error {
	if !enabled {
		return nil
	}
	all, err := s.StandingConstraints(ctx)
	if err != nil {
		return fmt.Errorf("读取通用约束: %w", err)
	}
	others := make([]constraint.Standing, 0, len(all))
	for _, c := range all {
		if c.ID != id {
			others = append(others, c)
		}
	}
	return constraint.CheckStandingTotal(others, body, enabled)
}

// DeleteStandingConstraint 删除一条通用约束，返回被删的那一条。
func (s *Store) DeleteStandingConstraint(ctx context.Context, id string) (constraint.Standing, error) {
	c, err := s.constraints.Delete(ctx, id)
	if err != nil {
		return constraint.Standing{}, err
	}
	s.cache.Invalidate(ctx, keyStandingConstraints)
	return c, nil
}

// ── 审批规则 ─────────────────────────────────────────────────────────

// ApprovalRules 返回全部审批规则（含停用的，按编号）。
func (s *Store) ApprovalRules(ctx context.Context) ([]approval.Rule, error) {
	return cachestore.ReadThrough(ctx, s.cache, keyApprovalRules,
		func([]approval.Rule) []string { return []string{keyApprovalRules} },
		s.rules.List)
}

// OperationCatalog 返回会作用到外部的工具与它们操作的参数（规则页据它让人选工具与参数）。
func (s *Store) OperationCatalog() []registry.OperationSpec { return s.tools.Operations }

// CreateApprovalRule 新建一条审批规则。
func (s *Store) CreateApprovalRule(ctx context.Context, d approval.RuleDraft) (approval.Rule, error) {
	d, err := d.Normalize(s.tools.Operations)
	if err != nil {
		return approval.Rule{}, err
	}
	if err := s.checkRulesTotal(ctx, "", d); err != nil {
		return approval.Rule{}, err
	}
	r, err := s.rules.Create(ctx, d)
	if err != nil {
		return approval.Rule{}, err
	}
	s.cache.Invalidate(ctx, keyApprovalRules)
	return r, nil
}

// UpdateApprovalRule 修改一条审批规则（含出厂规则：改过的不再随新版更新）。
func (s *Store) UpdateApprovalRule(ctx context.Context, id string, d approval.RuleDraft) (approval.Rule, error) {
	d, err := d.Normalize(s.tools.Operations)
	if err != nil {
		return approval.Rule{}, err
	}
	if err := s.checkRulesTotal(ctx, id, d); err != nil {
		return approval.Rule{}, err
	}
	r, err := s.rules.Update(ctx, id, d)
	if err != nil {
		return approval.Rule{}, err
	}
	s.cache.Invalidate(ctx, keyApprovalRules)
	return r, nil
}

// checkRulesTotal 核对写入这一条（新建时 id 为空）之后，启用的审批规则合计不超上限（见
// approval.MaxRulesTotalRunes）；口径同 checkStandingTotal。
func (s *Store) checkRulesTotal(ctx context.Context, id string, d approval.RuleDraft) error {
	if !d.Enabled {
		return nil
	}
	all, err := s.ApprovalRules(ctx)
	if err != nil {
		return fmt.Errorf("读取审批规则: %w", err)
	}
	after := make([]approval.Rule, 0, len(all)+1)
	for _, r := range all {
		if r.ID != id {
			after = append(after, r)
		}
	}
	return approval.CheckRulesTotal(append(after, approval.Rule{Name: d.Name, Description: d.Description, Enabled: true}))
}

// SetApprovalRulesEnabled 一次启用或停用多条审批规则（一条语句：要么都改、要么都不改）。启用时按
// 改完之后的样子核对合计上限，超了一条都不改。返回实际改动的各条（被删除的、已经是这个状态的
// 不计）。
func (s *Store) SetApprovalRulesEnabled(ctx context.Context, ids []string, enabled bool) ([]approval.Rule, error) {
	if enabled {
		all, err := s.ApprovalRules(ctx)
		if err != nil {
			return nil, fmt.Errorf("读取审批规则: %w", err)
		}
		picked := make(map[string]bool, len(ids))
		for _, id := range ids {
			picked[id] = true
		}
		after := make([]approval.Rule, len(all))
		for i, r := range all {
			if picked[r.ID] {
				r.Enabled = true
			}
			after[i] = r
		}
		if err := approval.CheckRulesTotal(after); err != nil {
			return nil, err
		}
	}
	changed, err := s.rules.SetEnabled(ctx, ids, enabled)
	if err != nil {
		return nil, err
	}
	s.cache.Invalidate(ctx, keyApprovalRules)
	return changed, nil
}

// DeleteApprovalRules 一次删除多条审批规则（一条语句；出厂规则留删除标记、可恢复，自建规则直接
// 删除）。返回实际删掉的各条（已被删除的不计）。
func (s *Store) DeleteApprovalRules(ctx context.Context, ids []string) ([]approval.Rule, error) {
	deleted, err := s.rules.DeleteMany(ctx, ids)
	if err != nil {
		return nil, err
	}
	s.cache.Invalidate(ctx, keyApprovalRules)
	return deleted, nil
}

// DeleteApprovalRule 删除一条审批规则（出厂规则留删除标记、可恢复），返回被删的那一条。
func (s *Store) DeleteApprovalRule(ctx context.Context, id string) (approval.Rule, error) {
	deleted, err := s.rules.Delete(ctx, id)
	if err != nil {
		return approval.Rule{}, err
	}
	s.cache.Invalidate(ctx, keyApprovalRules)
	return deleted, nil
}

// RestoreApprovalRule 把被删除的出厂规则恢复成当前出厂内容（与出厂写入时一样停用），返回恢复之前
// 那一行的样子（编号、名称——审计据它认出恢复的是哪一条）。不是被删除的出厂规则返回
// approval.ErrRuleNotFound。规则直接读库、不经缓存：恢复按种子标识（Rule.SeedCode）找出厂内容，
// 而它不进 JSON，经缓存读回的规则上没有它。
func (s *Store) RestoreApprovalRule(ctx context.Context, id string) (approval.Rule, error) {
	all, err := s.rules.List(ctx)
	if err != nil {
		return approval.Rule{}, fmt.Errorf("读取审批规则: %w", err)
	}
	for _, r := range all {
		if r.ID != id {
			continue
		}
		if err := s.rules.Restore(ctx, r, BuiltinApprovalRules()); err != nil {
			return approval.Rule{}, err
		}
		s.cache.Invalidate(ctx, keyApprovalRules)
		return r, nil
	}
	return approval.Rule{}, approval.ErrRuleNotFound
}

// BuiltinApprovalRules 返回出厂审批规则（种子见 internal/builtin）。
func BuiltinApprovalRules() []approval.RuleSeed {
	src := builtin.ApprovalRules()
	out := make([]approval.RuleSeed, len(src))
	for i, r := range src {
		out[i] = approval.RuleSeed{Code: r.Code, Name: r.Name, Description: r.Description, Triggers: r.Triggers}
	}
	return out
}
