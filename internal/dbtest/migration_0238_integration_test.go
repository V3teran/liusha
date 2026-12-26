//go:build integration

package dbtest

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const migration0238 uint = 238

// seedTaskGoal 按 0237 时点的表形状插一个任务，返回任务编号。
func seedTaskGoal(t *testing.T, pool *pgxpool.Pool, goal, targetHost string) string {
	t.Helper()
	var id string
	require.NoError(t, pool.QueryRow(t.Context(),
		`INSERT INTO task (assignment_id, goal, target_host) VALUES ($1, $2, $3) RETURNING id`,
		SeedAssignment(t, pool), goal, targetHost).Scan(&id))
	return id
}

// 迁移 0238 的目标回填：goal 里的 URL 优先、裸 IPv4（带不带端口）次之、含点且带端口的主机名
// 最后；认不出的保持空串。此前只认带 scheme 的 URL，无 URL 的任务交付兜底全空。
func TestMigration0238_TargetHostBackfill(t *testing.T) {
	ctx := t.Context()
	pool := NewPgPoolBefore(t, migration0238)

	cases := []struct {
		goal   string
		target string
		note   string
	}{
		{"对 https://target.example.com:8443 做测试", "target.example.com:8443", "带 scheme 的 URL 原样取主机段"},
		{"对 10.0.0.5:8080 做测试", "10.0.0.5:8080", "裸 IPv4 带端口"},
		{"对 10.0.0.6 做测试", "10.0.0.6", "裸 IPv4 无端口"},
		{"对 host.example.com:9000 做测试", "host.example.com:9000", "含点的主机名带端口"},
		{"不写任何地址", "", "认不出的保持空"},
	}
	ids := map[string]string{}
	for _, c := range cases {
		ids[c.goal] = seedTaskGoal(t, pool, c.goal, "")
	}

	MigrateTo(t, pool, migration0238)

	for _, c := range cases {
		var got string
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT target_host FROM task WHERE id=$1`, ids[c.goal]).Scan(&got), c.note)
		assert.Equal(t, c.target, got, c.note)
	}
}

// 迁移 0238 的假设恢复：交付失败被错驳（refute_reason=not_reproducible、failure_reason 提到
// 交付失败、且验证链里有过 confirmed 判定）的观察恢复为已坐实，错驳的原因与失败说明清掉；
// 没有过 confirmed 判定的真证伪不动。
func TestMigration0238_RestoresDeliveryMisjudgedHypotheses(t *testing.T) {
	ctx := t.Context()
	pool := NewPgPoolBefore(t, migration0238)
	taskID := uuid.NewString()
	SeedTask(t, pool, taskID)

	seedObs := func(id string, meta string) {
		t.Helper()
		_, err := pool.Exec(ctx, `INSERT INTO exploration_node (id, task_id, kind, content, metadata, version)
			VALUES ($1,$2,'observation','{"category":"hypothesis","statement":"主张"}',$3::jsonb,1)`,
			id, taskID, meta)
		require.NoError(t, err)
	}
	misjudged := uuid.NewString()
	trulyRefuted := uuid.NewString()
	seedObs(misjudged, `{"verification_status":"refuted","refute_reason":"not_reproducible",
		"failure_reason":"复现步骤第 2 步交付失败：Host 必填","verify_attempts":3}`)
	seedObs(trulyRefuted, `{"verification_status":"refuted","refute_reason":"not_reproducible",
		"failure_reason":"复现步骤第 2 步没看到预期响应","verify_attempts":3}`)

	seedVerif := func(nodeID string, outcome string) {
		t.Helper()
		_, err := pool.Exec(ctx, `INSERT INTO exploration_verification (id, task_id, node_id, outcome)
			VALUES ($1,$2,$3,$4)`, uuid.NewString(), taskID, nodeID, outcome)
		require.NoError(t, err)
	}
	seedVerif(misjudged, "confirmed")

	MigrateTo(t, pool, migration0238)

	read := func(id string) map[string]any {
		t.Helper()
		var raw json.RawMessage
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT metadata FROM exploration_node WHERE id=$1`, id).Scan(&raw))
		var meta map[string]any
		require.NoError(t, json.Unmarshal(raw, &meta))
		return meta
	}
	got := read(misjudged)
	assert.Equal(t, "confirmed", got["verification_status"], "曾被 confirmed 判定过：恢复为已坐实")
	for _, gone := range []string{"refute_reason", "failure_reason", "verify_attempts"} {
		assert.NotContains(t, got, gone, "错驳的痕迹清掉")
	}

	assert.Equal(t, "refuted", read(trulyRefuted)["verification_status"], "没有 confirmed 判定的真证伪不动")
}
