package evaluator

import (
	"context"
	"io"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"

	"github.com/V3teran/liusha/internal/bus"
	"github.com/V3teran/liusha/internal/explorationgraph"
)

// 验证锁只在验证结束时释放，不按时长过期：一次验证没有时长上限（长短由判定的步数封顶，每一步
// 各有超时），按时长判「卡死」会在慢而正当的验证还在跑时再派一个工人从头验一遍。
func TestVerifyLock_HeldUntilReleased(t *testing.T) {
	a := NewAgent(AgentConfig{TaskID: "t1", EventBus: bus.New(context.Background()), Graph: explorationgraph.NewMemoryStore(), Logger: zerolog.New(io.Discard)})

	ctx := context.Background()
	assert.True(t, a.tryAcquire(ctx, "obs-1"))
	assert.True(t, a.isVerifying("obs-1"))
	assert.False(t, a.tryAcquire(ctx, "obs-1"), "在途的假设不能再派一个工人")
	assert.True(t, a.tryAcquire(ctx, "obs-2"), "别的假设不受影响")

	a.release(ctx, "obs-1", -1)
	assert.False(t, a.isVerifying("obs-1"))
	assert.True(t, a.tryAcquire(ctx, "obs-1"), "释放之后可以重新获取")
}
