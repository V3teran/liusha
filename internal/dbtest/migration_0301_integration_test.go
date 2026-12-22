//go:build integration

package dbtest

import (
	"context"
	"testing"
)

const migration0301 uint = 301

// 迁移 0301：会话记下群主（账号主键），群公告按版本留存。升级前建立的会话没有记下创建者——控制面是
// 单管理员的，账号表里恰好只有一行时这些会话归它（否则升级后它们都停在「群主待确认」，谁都没法在
// 这些工作群里发公告）；账号不是恰好一个的没有可靠的归属，留空。同一条迁移在三种账号情形下各跑一遍。
func TestMigration0301_ConversationOwner(t *testing.T) {
	ctx := context.Background()
	pool := NewPgPoolBefore(t, migration0301)
	conversations := make([]string, 0, 2)
	for _, title := range []string{"升级前的普通会话", "升级前的工作群"} {
		var id string
		if err := pool.QueryRow(ctx, `INSERT INTO conversation (title) VALUES ($1) RETURNING id`, title).Scan(&id); err != nil {
			t.Fatal(err)
		}
		conversations = append(conversations, id)
	}
	addAccount := func(username string) int64 {
		var id int64
		if err := pool.QueryRow(ctx, `INSERT INTO account (username, password_hash) VALUES ($1, 'x') RETURNING id`, username).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	owners := func() map[string]*int64 {
		out := map[string]*int64{}
		rows, err := pool.Query(ctx, `SELECT id::text, owner_account_id FROM conversation`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var owner *int64
			if err := rows.Scan(&id, &owner); err != nil {
				t.Fatal(err)
			}
			out[id] = owner
		}
		return out
	}
	assertOwner := func(step string, want *int64) {
		t.Helper()
		got := owners()
		for _, id := range conversations {
			a, b := got[id], want
			switch {
			case a == nil && b == nil:
			case a == nil || b == nil || *a != *b:
				t.Errorf("%s：会话 %s 的群主 = %v，期望 %v", step, id, a, b)
			}
		}
	}

	MigrateTo(t, pool, migration0301)
	assertOwner("账号表是空的", nil)

	solo := addAccount("admin")
	MigrateTo(t, pool, migration0301-1)
	MigrateTo(t, pool, migration0301)
	assertOwner("账号表里只有一个账号", &solo)

	addAccount("someone")
	MigrateTo(t, pool, migration0301-1)
	MigrateTo(t, pool, migration0301)
	assertOwner("账号表里不止一个账号", nil)

	if _, err := pool.Exec(ctx, `INSERT INTO conversation_announcement (conversation_id, version, content, actor, deleted)
		VALUES ($1, 1, '还有正文', 'admin', true)`, conversations[0]); err == nil {
		t.Error("已删除的公告不能带着正文：约束没拦")
	}
}
