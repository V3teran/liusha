//go:build integration

package leader

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/dbtest"
)

// 一个部署只有一份领导权：两个副本同时竞选，只有一个能拿到；在任者让位（ctx 取消、连接关掉）
// 之后另一个立刻抢得到。这是多副本部署里「单实例循环只跑一份」的全部依据。
func TestRun_OneLeaderAcrossReplicas(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	ctx, cancel := context.WithCancel(context.Background())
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
