//go:build integration

package leader

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/dbtest"
)

// 不取消调用方，只断开本用例独占的持锁连接。旧工作应自行停止，另一个连接随后能接手。
func TestRunOnce_LostConnectionReleasesLeadership(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*pingEvery)
	defer cancel()
	key := Key("test-connection-loss")
	started := make(chan context.Context, 1)
	finished := make(chan bool, 1)
	go func() {
		finished <- runOnce(ctx, pool, key, zerolog.Nop(), func(work context.Context) { started <- work })
	}()
	var work context.Context
	select {
	case work = <-started:
	case <-ctx.Done():
		t.Fatal("未取得初始领导权")
	}
	// 按当前测试库和完整的单键咨询锁定位，不能断开同容器里别的用例的连接。
	var terminated bool
	err := pool.QueryRow(ctx, `SELECT pg_terminate_backend(pid) FROM pg_locks
		WHERE database = (SELECT oid FROM pg_database WHERE datname = current_database())
		AND locktype = 'advisory' AND granted AND objsubid = 1
		AND classid = (($1::bigint >> 32) & 4294967295)::oid
		AND objid = ($1::bigint & 4294967295)::oid`, key).Scan(&terminated)
	require.NoError(t, err)
	require.True(t, terminated)
	select {
	case held := <-finished:
		require.True(t, held)
	case <-ctx.Done():
		t.Fatal("持锁连接断开后旧工作未结束")
	}
	require.NoError(t, ctx.Err())
	require.ErrorIs(t, work.Err(), context.Canceled)
	next, stop := context.WithCancel(ctx)
	defer stop()
	require.True(t, runOnce(next, pool, key, zerolog.Nop(), func(context.Context) { stop() }))
}

// 两个副本同时竞选，只有一个能拿到领导权。
func TestRun_OneLeaderAcrossReplicas(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	lease := make(chan string, 8)
	// 每个副本用一条自己的连接池（与真实部署一致：各进程各一个池）
	newReplica := func(name string) *pgxpool.Pool {
		p, err := pgxpool.New(ctx, pool.Config().ConnString())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Close)
		Run(ctx, p, RunnerLoops, zerolog.Nop(), func(ctx context.Context) {
			select {
			case lease <- name:
			default:
			}
			<-ctx.Done()
		})
		return p
	}
	newReplica("replica-a")
	newReplica("replica-b")

	// 只有一个副本会成为在任者（多出来的那条说明两个都以为自己是主）
	var leaders []string
	deadline := time.After(20 * time.Second)
	for len(leaders) == 0 {
		select {
		case n := <-lease:
			leaders = append(leaders, n)
		case <-deadline:
			t.Fatal("两个副本都没有抢到领导权")
		}
	}
	// 再等一等，确认没有第二个副本也把自己当成主
	time.Sleep(2 * time.Second)
	select {
	case n := <-lease:
		t.Fatalf("两个副本同时持有了领导权：%v 与 %s", leaders, n)
	default:
	}
	cancel()
}
