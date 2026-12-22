package main

import (
	"context"
	"fmt"

	"github.com/rs/zerolog"
)

// runProfiles 顺序跑被选的剧本（简报指向 target）：调 POST /conversations → 轮询探索图；自有流程的剧本
// 由它自己跑（见 profile.play）。
func runProfiles(ctx context.Context, profs []profile, target string, api taskAPI, logger zerolog.Logger) error {
	for _, p := range profs {
		if p.play != nil {
			if err := p.play(ctx, target, api, &logger); err != nil {
				return fmt.Errorf("profile %s: %w", p.name, err)
			}
			logger.Info().Str("profile", p.name).Msg("✓ profile PASS")
			fmt.Printf("✓ profile=%s PASS\n", p.name)
			continue
		}
		// 走会话入口（POST /conversations）
		conversationID, taskID, err := startConversation(api.base, api.session, p.brief(target), nil)
		if err != nil {
			return fmt.Errorf("profile %s: startConversation: %w", p.name, err)
		}
		logger.Info().
			Str("profile", p.name).
			Str("task_id", taskID).
			Str("conversation_id", conversationID).
			Int("min_objectives", p.acceptance.MinObjectives).
			Int("min_actions", p.acceptance.MinActions).
			Int("min_results", p.acceptance.MinResults).
			Msg("会话发起的扫描已下发")

		// 经公开 API 轮询探索图
		if err := pollTaskWithGraphStats(ctx, api, taskID, p.acceptance, &logger); err != nil {
			return fmt.Errorf("profile %s: %w", p.name, err)
		}

		logger.Info().Str("profile", p.name).Msg("✓ profile PASS")
		fmt.Printf("✓ profile=%s PASS\n", p.name)
	}
	return nil
}
