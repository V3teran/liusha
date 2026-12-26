//go:build integration

package dbtest

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const migration0276 uint = 276

// 迁移 0276：假设的「无定论」从「已证伪」里拆出来。validation_status=refuted 且 refute_reason
// 属于（judge_unavailable / not_approved）的观察改写为 inconclusive（原因与说明搬到新键）；其它
// refuted（真证伪）不动。验证结果的 outcome 同口径改写。
func TestMigration0276_InconclusiveClaims(t *testing.T) {
	ctx := t.Context()
	pool := NewPgPoolBefore(t, migration0276)
	assignment := SeedAssignment(t, pool)
	var taskID string
	if err := pool.QueryRow(ctx, `INSERT INTO task (assignment_id, goal) VALUES ($1, 'x') RETURNING id`, assignment).Scan(&taskID); err != nil {
		t.Fatal(err)
	}

	seedObs := func(id, status, meta string) {
		t.Helper()
		_, err := pool.Exec(ctx, `INSERT INTO exploration_node (id, task_id, kind, content, metadata, version)
			VALUES ($1,$2,'observation',$3::jsonb,$4::jsonb,1)`,
			id, taskID, `{"category":"hypothesis","statement":"主张"}`, meta)
		require.NoError(t, err)
	}
	// 评估环节没跑通：judge_unavailable → inconclusive。
	seedObs("11111111-1111-4111-8111-000000000001", "refuted",
		`{"verification_status":"refuted","refute_reason":"judge_unavailable","refute_detail":"评估超时"}`)
	// 人不允许复现：not_approved → inconclusive。
	seedObs("11111111-1111-4111-8111-000000000002", "refuted",
		`{"verification_status":"refuted","refute_reason":"not_approved"}`)
	// 真证伪（配方执行了、主张没成立）：不动。
	seedObs("11111111-1111-4111-8111-000000000003", "refuted",
		`{"verification_status":"refuted","refute_reason":"claim_invalid","refute_detail":"证据不足"}`)

	MigrateTo(t, pool, migration0276)

	read := func(id string) map[string]any {
		t.Helper()
		var raw json.RawMessage
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT metadata FROM exploration_node WHERE id=$1`, id).Scan(&raw))
		var meta map[string]any
		require.NoError(t, json.Unmarshal(raw, &meta))
		return meta
	}

	meta := read("11111111-1111-4111-8111-000000000001")
	assert.Equal(t, "inconclusive", meta["verification_status"], "评估没跑通：无定论")
	assert.Equal(t, "judge_unavailable", meta["inconclusive_reason"], "原因搬到新键")
	assert.Equal(t, "评估超时", meta["inconclusive_detail"])
	_, has := meta["refute_reason"]
	assert.False(t, has, "旧键删除")

	meta = read("11111111-1111-4111-8111-000000000002")
	assert.Equal(t, "inconclusive", meta["verification_status"])
	assert.Equal(t, "not_approved", meta["inconclusive_reason"])

	meta = read("11111111-1111-4111-8111-000000000003")
	assert.Equal(t, "refuted", meta["verification_status"], "真证伪不动")
	assert.Equal(t, "claim_invalid", meta["refute_reason"], "证伪的原因仍在旧键")
}
