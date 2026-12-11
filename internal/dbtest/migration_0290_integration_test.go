//go:build integration

package dbtest

import (
	"context"
	"testing"

	"github.com/V3teran/liusha/internal/approval"
)

const migration0290 uint = 290

// 迁移 0290：审批记下人驳回时连动作一起否决（veto_action）。存量驳回都只是驳回那一调用，落成 false；
// 约束 ck_approval_veto_action 把它钉在「执行者的已驳回审批」上。读审批的列清单（approval.Columns）
// 与迁移后的表对得上。
func TestMigration0290_ApprovalVetoAction(t *testing.T) {
	ctx := context.Background()
	pool := NewPgPoolBefore(t, migration0290)
	const (
		taskID = "e5f1c2a3-0290-4290-8290-000000000001"
		nodeID = "e5f1c2a3-0290-4290-8290-000000000002"
	)
	SeedTask(t, pool, taskID)
	if _, err := pool.Exec(ctx, `INSERT INTO exploration_node (id, task_id, kind, state, content)
		VALUES ($1, $2, 'action', 'open', '{"instruction":"x"}')`, nodeID, taskID); err != nil {
		t.Fatal(err)
	}
	seed := func(requestedBy, status string) string {
		var id string
		err := pool.QueryRow(ctx, `INSERT INTO approval (task_id, node_id, requested_by, rule_code, rule_name, reason, call,
			operations, status, note, decided_by, decided_at)
			VALUES ($1, $2, $3, 'H1', '写操作', '比中 H1', '{"tool":"echo","arguments":{}}',
			'[{"tool":"echo","fields":{}}]', $4, '理由', 'user:admin', now()) RETURNING id::text`,
			taskID, nodeID, requestedBy, status).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	rejected := seed("executor", "rejected")
	approved := seed("executor", "approved")
	claim := seed("evaluator", "rejected")

	MigrateTo(t, pool, migration0290)

	for name, id := range map[string]string{"驳回": rejected, "批准": approved, "假设的驳回": claim} {
		var veto bool
		if err := pool.QueryRow(ctx, `SELECT veto_action FROM approval WHERE id = $1`, id).Scan(&veto); err != nil {
			t.Fatal(err)
		}
		if veto {
			t.Errorf("存量的%s落成了连动作一起否决", name)
		}
	}

	setVeto := func(id string) error {
		_, err := pool.Exec(ctx, `UPDATE approval SET veto_action = true WHERE id = $1`, id)
		return err
	}
	if err := setVeto(rejected); err != nil {
		t.Errorf("执行者的已驳回审批可以连动作一起否决: %v", err)
	}
	if err := setVeto(approved); err == nil {
		t.Error("已批准的审批不能连动作一起否决：约束没拦")
	}
	if err := setVeto(claim); err == nil {
		t.Error("假设的申请不能连动作一起否决：约束没拦")
	}

	// 读审批的列清单与迁移后的表一致
	rows, err := pool.Query(ctx, `SELECT `+approval.Columns("")+` FROM approval WHERE id = $1`, rejected)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatal("读不出刚迁移的审批")
	}
	var r approval.Request
	dest, decode := approval.ScanInto(&r)
	if err := rows.Scan(dest...); err != nil {
		t.Fatal(err)
	}
	if err := decode(); err != nil {
		t.Fatal(err)
	}
	if !r.VetoAction || r.Status != approval.StatusRejected {
		t.Errorf("读出的审批 = %+v", r)
	}
}
