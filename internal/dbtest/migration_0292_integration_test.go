//go:build integration

package dbtest

import (
	"context"
	"testing"
)

const migration0292 uint = 292

// 迁移 0292：两个流量表各加两列截断处。存量行为 0（此前的截断已无从知道），之后的写入按实际
// 截断处记。
func TestMigration0292_TrafficBodyTruncatedAt(t *testing.T) {
	ctx := context.Background()
	pool := NewPgPoolBefore(t, migration0292)
	taskID := "02920000-0292-4292-8292-000000000001"
	SeedTask(t, pool, taskID)
	if _, err := pool.Exec(ctx, `INSERT INTO proxy_traffic (host, method) VALUES ('a.test', 'GET')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO agent_traffic (task_id, host, method) VALUES ($1, 'a.test', 'GET')`, taskID); err != nil {
		t.Fatal(err)
	}

	MigrateTo(t, pool, migration0292)

	for _, table := range []string{"proxy_traffic", "agent_traffic"} {
		var req, resp int
		if err := pool.QueryRow(ctx, `SELECT request_body_truncated_at, response_body_truncated_at FROM `+table).Scan(&req, &resp); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		if req != 0 || resp != 0 {
			t.Errorf("%s 存量行的截断处应为 0，实际 %d / %d", table, req, resp)
		}
	}
	var resp int
	if err := pool.QueryRow(ctx, `INSERT INTO proxy_traffic (host, method, response_body_truncated_at) VALUES ('b.test', 'GET', 8388608)
		RETURNING response_body_truncated_at`).Scan(&resp); err != nil || resp != 8388608 {
		t.Fatalf("新行应能记下截断处: %d %v", resp, err)
	}
}
