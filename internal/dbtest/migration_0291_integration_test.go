//go:build integration

package dbtest

import (
	"context"
	"testing"
)

const migration0291 uint = 291

// 迁移 0291：删除提示词归档（表 agent_prompt_archive）。升级前库里还挂着的归档随表删除；其余表不动。
func TestMigration0291_DropsPromptArchive(t *testing.T) {
	ctx := context.Background()
	pool := NewPgPoolBefore(t, migration0291)
	SeedTask(t, pool, "02910000-0291-4291-8291-000000000001")
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('public.agent_prompt_archive') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		t.Fatalf("迁移前应有归档表: exists=%v err=%v", exists, err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO agent_prompt_archive (agent_code, prompt) VALUES ('monitor', '我自己写的监察提示词')`); err != nil {
		t.Fatal(err)
	}

	MigrateTo(t, pool, migration0291)

	if err := pool.QueryRow(ctx, `SELECT to_regclass('public.agent_prompt_archive') IS NOT NULL`).Scan(&exists); err != nil || exists {
		t.Errorf("归档表应已删除: exists=%v err=%v", exists, err)
	}
	// 用户层不受影响：表还在、读得出
	if err := pool.QueryRow(ctx, `SELECT to_regclass('public.agent_override') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		t.Errorf("agent_override 应保留: exists=%v err=%v", exists, err)
	}
}
