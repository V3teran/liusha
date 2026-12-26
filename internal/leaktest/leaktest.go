// Package leaktest 是包测试的 TestMain 助手：测试结束断言本进程没有泄漏的 goroutine。
// 会起后台协程的包在自己的一行 TestMain 里调用：func TestMain(m *testing.M) { leaktest.TestMain(m) }。
// 起协程的职责归测试自己：要么是生产代码该停而没停（真泄漏，修生产），要么是测试没等它收尾（补清理）。
package leaktest

import (
	"testing"

	"go.uber.org/goleak"
)

// TestMain 跑测试并在结束时检查 goroutine 泄漏，把泄漏当作包的测试失败。
// 它自己结束进程，不返回。
//
// 两类第三方协程按设计常驻到进程结束，豁免：
//   - testcontainers 的回收器（reaper）连接：dbtest 靠它在测试进程退出后回收容器，
//     手动关掉它容器会留到人肉清理（见 internal/dbtest 开头注释）；
//   - go-redis 的维护通知管理协程：客户端 Close 之后它还活着，这是这个版本的库自身
//     的行为，不是本仓代码能收的。
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m,
		goleak.IgnoreTopFunction("github.com/testcontainers/testcontainers-go.(*Reaper).connect.func1"),
		goleak.IgnoreTopFunction("github.com/redis/go-redis/v9/maintnotifications.(*CircuitBreakerManager).cleanupLoop"),
	)
}
