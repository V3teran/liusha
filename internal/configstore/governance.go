package configstore

import (
	"context"
	"fmt"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/cachestore"
	"github.com/V3teran/liusha/internal/constraint"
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
	return c, s.cache.Invalidate(ctx, keyStandingConstraints)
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
	return c, s.cache.Invalidate(ctx, keyStandingConstraints)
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

// DeleteStandingConstraint 删除一条通用约束。
func (s *Store) DeleteStandingConstraint(ctx context.Context, id string) error {
	if err := s.constraints.Delete(ctx, id); err != nil {
		return err
	}
	return s.cache.Invalidate(ctx, keyStandingConstraints)
}

// ── 审批规则 ─────────────────────────────────────────────────────────

// ApprovalRules 返回全部审批规则（含停用的，按编号）。
func (s *Store) ApprovalRules(ctx context.Context) ([]approval.Rule, error) {
	return cachestore.ReadThrough(ctx, s.cache, keyApprovalRules,
		func([]approval.Rule) []string { return []string{keyApprovalRules} },
		s.rules.List)
}

// CreateApprovalRule 新建一条审批规则。
func (s *Store) CreateApprovalRule(ctx context.Context, d approval.RuleDraft) (approval.Rule, error) {
	d, err := d.Normalize()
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
	return r, s.cache.Invalidate(ctx, keyApprovalRules)
}

// UpdateApprovalRule 修改一条审批规则。
func (s *Store) UpdateApprovalRule(ctx context.Context, id string, d approval.RuleDraft) (approval.Rule, error) {
	d, err := d.Normalize()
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
	return r, s.cache.Invalidate(ctx, keyApprovalRules)
}

// checkRulesTotal 核对启用的审批规则合计不超上限（见 approval.MaxRulesTotalRunes）；口径同
// checkStandingTotal。
func (s *Store) checkRulesTotal(ctx context.Context, id string, d approval.RuleDraft) error {
	if !d.Enabled {
		return nil
	}
	all, err := s.ApprovalRules(ctx)
	if err != nil {
		return fmt.Errorf("读取审批规则: %w", err)
	}
	others := make([]approval.Rule, 0, len(all))
	for _, r := range all {
		if r.ID != id {
			others = append(others, r)
		}
	}
	return approval.CheckRulesTotal(others, d)
}

// DeleteApprovalRule 删除一条审批规则。
func (s *Store) DeleteApprovalRule(ctx context.Context, id string) error {
	if err := s.rules.Delete(ctx, id); err != nil {
		return err
	}
	return s.cache.Invalidate(ctx, keyApprovalRules)
}
