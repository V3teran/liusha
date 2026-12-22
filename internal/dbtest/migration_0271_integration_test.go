//go:build integration

package dbtest

import (
	"context"
	"strings"
	"testing"
)

const migration0271 uint = 271

// 迁移 0271：对话记下标题是不是人改的。存量按推断回填：没有任务的对话，标题与首条消息摘要
// （前 40 字；纯附件消息取「[附件] 文件名、…」）不同的记人工；有任务的对话、没有标题的对话一律
// 按自动记。
func TestMigration0271_ConversationTitleManual(t *testing.T) {
	ctx := context.Background()
	pool := NewPgPoolBefore(t, migration0271)

	assignment := SeedAssignment(t, pool)
	var taskID string
	if err := pool.QueryRow(ctx, `INSERT INTO task (assignment_id, goal) VALUES ($1, 'test') RETURNING id`, assignment).Scan(&taskID); err != nil {
		t.Fatal(err)
	}

	long := strings.Repeat("长", 50) // 首条消息超过 40 字：建对话时的标题是前 40 字
	type message struct {
		content  string
		metadata string // 空 = NULL
	}
	cases := []struct {
		name     string
		title    string // 空 = NULL
		task     bool
		messages []message
		want     bool
	}{
		{"标题是首条消息摘要", strings.Repeat("长", 40), false, []message{{long, ""}, {"第二条", ""}}, false},
		{"短消息原样作标题", "你好", false, []message{{"你好", ""}}, false},
		{"纯附件消息的摘要", "[附件] a.txt、b.png", false,
			[]message{{"", `{"attachments":[{"name":"a.txt","size":1,"path":"p"},{"name":"b.png","size":2,"path":"q"}]}`}}, false},
		{"改过名的普通会话", "我改的名字", false, []message{{"你好", ""}}, true},
		{"改过名的纯附件的普通会话", "我改的名字", false,
			[]message{{"", `{"attachments":[{"name":"a.txt","size":1,"path":"p"}]}`}}, true},
		{"有任务的对话分不清，按自动", "生成的标题", true, []message{{"扫一下靶机", ""}}, false},
		{"没有标题", "", false, nil, false},
	}
	ids := make([]string, len(cases))
	for i, tc := range cases {
		var taskArg any
		if tc.task {
			taskArg = taskID
		}
		if err := pool.QueryRow(ctx, `INSERT INTO conversation (title, task_id) VALUES (NULLIF($1, ''), $2) RETURNING id`,
			tc.title, taskArg).Scan(&ids[i]); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		for _, m := range tc.messages {
			if _, err := pool.Exec(ctx, `INSERT INTO message (conversation_id, role, kind, content, metadata)
				VALUES ($1, 'user', 'message', $2, NULLIF($3, '')::jsonb)`, ids[i], m.content, m.metadata); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
		}
	}

	MigrateTo(t, pool, migration0271)

	for i, tc := range cases {
		var got bool
		if err := pool.QueryRow(ctx, `SELECT title_manual FROM conversation WHERE id = $1`, ids[i]).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Errorf("%s：title_manual 应为 %v，得 %v", tc.name, tc.want, got)
		}
	}

	var fresh bool
	if err := pool.QueryRow(ctx, `INSERT INTO conversation (title) VALUES ('新对话') RETURNING title_manual`).Scan(&fresh); err != nil {
		t.Fatal(err)
	}
	if fresh {
		t.Error("新建的对话标题应按自动记")
	}
}
