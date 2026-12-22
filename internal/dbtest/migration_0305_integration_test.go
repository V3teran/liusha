//go:build integration

package dbtest

import (
	"context"
	"testing"
)

const migration0305 uint = 305

// 迁移 0305：会话记下它选定的场景。升级前建立的会话没有选过，升级后是从没选过（NULL，跟随缺省场景）；
// 明确选了无场景存空串，与从没选过分得开。回退只去掉这一列，再升级时旧会话仍是从没选过。
func TestMigration0305_ConversationScenario(t *testing.T) {
	ctx := context.Background()
	pool := NewPgPoolBefore(t, migration0305)
	var legacy string
	if err := pool.QueryRow(ctx, `INSERT INTO conversation (title) VALUES ('升级前的会话') RETURNING id`).Scan(&legacy); err != nil {
		t.Fatal(err)
	}
	scenario := func(step string) *string {
		t.Helper()
		var got *string
		if err := pool.QueryRow(ctx, `SELECT scenario FROM conversation WHERE id=$1`, legacy).Scan(&got); err != nil {
			t.Fatalf("%s：读场景 %v", step, err)
		}
		return got
	}

	MigrateTo(t, pool, migration0305)
	if got := scenario("升级后"); got != nil {
		t.Errorf("升级前的会话应是从没选过（NULL），实际 %q", *got)
	}
	if _, err := pool.Exec(ctx, `UPDATE conversation SET scenario='' WHERE id=$1`, legacy); err != nil {
		t.Fatal(err)
	}
	if got := scenario("选了无场景"); got == nil || *got != "" {
		t.Errorf("明确选了无场景应存空串，与从没选过分得开，实际 %v", got)
	}

	MigrateTo(t, pool, migration0305-1)
	if _, err := pool.Exec(ctx, `SELECT scenario FROM conversation`); err == nil {
		t.Error("回退后 scenario 列应当不在")
	}
	MigrateTo(t, pool, migration0305)
	if got := scenario("回退后再升级"); got != nil {
		t.Errorf("回退去掉了这一列，再升级后旧会话应是从没选过，实际 %q", *got)
	}
}
