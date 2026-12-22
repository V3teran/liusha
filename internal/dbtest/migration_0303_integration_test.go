//go:build integration

package dbtest

import (
	"context"
	"testing"
)

const migration0303 uint = 303

// 迁移 0303：模型池的角色与调用记录的调用方标签 chat 改名 assistant（会话里回答问题的成员统一叫
// 助手），词表约束按新名字重建——旧名不再写得进去，其余角色原样。
func TestMigration0303_AssistantRole(t *testing.T) {
	ctx := context.Background()
	pool := NewPgPoolBefore(t, migration0303)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO llm_provider (code, type, base_url, default_model, display_name, auth_scheme, supports_vision)
		VALUES ('p', 'anthropic_messages', 'https://x', 'm', '测试', 'bearer', false)`)
	exec(`INSERT INTO llm_pool_member (role, provider_code, tier) VALUES ('chat', 'p', 1)`)
	exec(`INSERT INTO llm_pool_member (role, provider_code, tier) VALUES ('planner', 'p', 2)`)
	exec(`INSERT INTO llm_invocation (provider, model, role) VALUES ('p', 'm', 'chat')`)
	exec(`INSERT INTO llm_invocation (provider, model, role) VALUES ('p', 'm', 'planner')`)

	MigrateTo(t, pool, migration0303)

	roles := func(table string) []string {
		rows, err := pool.Query(ctx, `SELECT role FROM `+table+` ORDER BY role`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var role string
			if err := rows.Scan(&role); err != nil {
				t.Fatal(err)
			}
			out = append(out, role)
		}
		return out
	}
	for table, want := range map[string][]string{
		"llm_pool_member": {"assistant", "planner"},
		"llm_invocation":  {"assistant", "planner"},
	} {
		got := roles(table)
		if len(got) != len(want) {
			t.Fatalf("%s 的角色 = %v，期望 %v", table, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("%s 的角色 = %v，期望 %v", table, got, want)
				break
			}
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO llm_pool_member (role, provider_code, tier) VALUES ('chat', 'p', 3)`); err == nil {
		t.Error("模型池里不该再写得进旧名 chat：约束没拦")
	}
}
