package httpapi

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLoginLimiter_ComboDimension 验证组合维度：同 username+IP 连续 5 次尝试（未成功）锁定该组合，
// 换 IP 即新组合（各自独立计数），成功登录清零。
func TestLoginLimiter_ComboDimension(t *testing.T) {
	l := newLoginLimiter()
	for i := 0; i < comboLockFails; i++ {
		if !l.admit("admin", "1.1.1.1") {
			t.Fatalf("第 %d 次尝试应放行", i+1)
		}
	}
	if l.admit("admin", "1.1.1.1") {
		t.Fatal("达阈值后同组合应锁定")
	}
	if l.retryAfter("admin", "1.1.1.1") <= 0 {
		t.Fatal("锁定中 retryAfter 应大于 0")
	}
	if !l.admit("admin", "2.2.2.2") {
		t.Fatal("换源 IP 是新组合，不应被原组合锁定连坐")
	}

	l.reset("admin", "1.1.1.1")
	if !l.admit("admin", "1.1.1.1") {
		t.Fatal("成功登录应清零组合维度")
	}
}

// TestLoginLimiter_AccountDimension 验证账号维度：轮换源 IP 绕过组合维度后，
// 同一账号累计 20 次失败仍会被硬锁定（所有来源一律拒绝）。
func TestLoginLimiter_AccountDimension(t *testing.T) {
	l := newLoginLimiter()
	// 每源 4 次（不触组合阈值 5），5 个源累计 20 = 账号阈值。
	for i := 0; i < 5; i++ {
		ip := fmt.Sprintf("10.0.0.%d", i+1)
		for j := 0; j < 4; j++ {
			if !l.admit("admin", ip) {
				t.Fatalf("组合未达阈值却被拒（ip=%s, 第 %d 次）", ip, j+1)
			}
		}
	}
	if l.admit("admin", "9.9.9.9") {
		t.Fatal("账号维度达阈值后，任何来源都应被拒")
	}
	if l.admit("admin", "8.8.8.8") {
		t.Fatal("账号锁定对新来源同样生效")
	}
	// 其他账号不受连坐。
	if !l.admit("other", "1.1.1.1") {
		t.Fatal("账号维度只锁目标账号，不得连坐其他账号")
	}
}

// TestLoginLimiter_SourceDimension 验证来源维度：单源轮换用户名打（组合/账号维度
// 键恒新、恒放行）累计 30 次后，该来源任何用户名都被拒——封死未鉴权端点上
// 无限烧 bcrypt CPU 的路径；换源不受连坐。
func TestLoginLimiter_SourceDimension(t *testing.T) {
	l := newLoginLimiter()
	for i := 0; i < ipLockFails; i++ {
		username := fmt.Sprintf("spray-user-%d", i)
		if !l.admit(username, "6.6.6.6") {
			t.Fatalf("第 %d 个用户名在来源锁定前应放行", i+1)
		}
	}
	if l.admit("brand-new-user", "6.6.6.6") {
		t.Fatal("来源达阈值后，换任何用户名都应被拒")
	}
	if !l.admit("anyone", "7.7.7.7") {
		t.Fatal("来源维度只锁该来源，不得连坐其他来源")
	}
}

// 锁定期按出厂的 15 分钟走（假时钟，不等真实时间），到期自动恢复，不需要后台任务。
// 到阈值的那一次尝试是放行的（它通过了检查才记账），从下一次起才拒绝。
func TestLoginLimiter_LockoutExpiresAfterTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLoginLimiter()
		for i := 0; i < comboLockFails; i++ {
			require.True(t, l.admit("admin", "1.1.1.1"), "第 %d 次应放行", i+1)
		}
		require.False(t, l.admit("admin", "1.1.1.1"), "达阈值后锁定")
		require.Equal(t, 901, l.retryAfter("admin", "1.1.1.1"), "Retry-After：剩余秒数取整再加一")

		synctest.Sleep(loginLockoutTTL / 2)
		assert.False(t, l.admit("admin", "1.1.1.1"), "锁定期过半仍拒绝")
		assert.Equal(t, 451, l.retryAfter("admin", "1.1.1.1"))

		synctest.Sleep(loginLockoutTTL / 2)
		assert.False(t, l.admit("admin", "1.1.1.1"), "到期的那一刻仍在锁定期内")
		synctest.Sleep(time.Nanosecond)
		assert.True(t, l.admit("admin", "1.1.1.1"), "过了一瞬即恢复放行")
	})
}

// flood 往限流器里灌入别的账号与来源，直到条目数超过清理线：每次放行新增三个键。
// 循环有上限：清理若把窗口内的条目也清掉，条目数永远过不了线，用例要当场失败而不是卡住。
func flood(t *testing.T, l *loginLimiter, octet byte) {
	t.Helper()
	for i := 0; len(l.fails) <= pruneThreshold && i < pruneThreshold; i++ {
		require.True(t, l.admit(fmt.Sprintf("flood-%d", i), fmt.Sprintf("10.%d.%d.%d", octet, i/250, i%250)), "涌入的第 %d 次", i)
	}
	require.Greater(t, len(l.fails), pruneThreshold, "条目数应超过清理线")
}

// 清理只丢掉没有记忆价值的条目。别的键涌入触发清理时，正在被试探的来源与账号的计数必须留着：
// 两个维度的上限靠的都是计数跨请求累计，清理把它们抹掉，上限就形同虚设——攻击者每灌进来一千
// 个别的键，就重新换到一整轮猜测。此前清理把「从未锁定过」的条目一律当作无记忆价值。
func TestLoginLimiter_PruneKeepsRecentCounters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLoginLimiter()
		for i := 0; i < ipLockFails-1; i++ {
			require.True(t, l.admit(fmt.Sprintf("victim-%d", i), "6.6.6.6"))
		}
		// 同一个账号轮换来源，每个来源 4 次（不触组合阈值）：账号维度累计到阈值减一。
		for i := 0; i < usernameLockFails-1; i++ {
			require.True(t, l.admit("admin", fmt.Sprintf("10.9.%d.%d", i/250, i%250)))
		}

		flood(t, l, 1)

		assert.True(t, l.admit("victim-again", "6.6.6.6"), "来源维度的第 30 次：到阈值的那一次放行")
		assert.False(t, l.admit("victim-once-more", "6.6.6.6"), "来源维度已锁定")
		assert.True(t, l.admit("admin", "10.8.0.1"), "账号维度的第 20 次放行")
		assert.False(t, l.admit("admin", "10.8.0.2"), "账号维度已锁定，换来源也不放行")
	})
}

// 锁定是最强的记忆：清理一条都不动。
func TestLoginLimiter_PruneKeepsLockedEntries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLoginLimiter()
		for i := 0; i < comboLockFails; i++ {
			require.True(t, l.admit("root", "1.1.1.1"))
		}
		for i := 0; i < usernameLockFails/4; i++ { // 每源 4 次：只锁账号，不锁组合
			for j := 0; j < 4; j++ {
				require.True(t, l.admit("admin", fmt.Sprintf("10.0.%d.1", i)))
			}
		}
		for i := 0; i < ipLockFails; i++ {
			require.True(t, l.admit(fmt.Sprintf("spray-%d", i), "6.6.6.6"))
		}

		flood(t, l, 2)

		assert.False(t, l.admit("root", "1.1.1.1"), "锁定的组合")
		assert.False(t, l.admit("admin", "9.9.9.9"), "锁定的账号，换来源也不放行")
		assert.False(t, l.admit("anyone", "6.6.6.6"), "锁定的来源，换账号也不放行")
	})
}

// 一个窗口过去，失败都失去了记忆价值：再有放行时全部清掉，只剩这一次的三个键。
func TestLoginLimiter_PruneDropsForgottenEntries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLoginLimiter()
		flood(t, l, 3)

		synctest.Sleep(loginLockoutTTL + time.Second)
		require.True(t, l.admit("late", "10.3.0.1"))
		assert.Len(t, l.fails, 3, "窗口之外的条目全部清掉")
	})
}

// 放行即记一次尝试：并发的一批请求不能在任何一次失败记账之前全部放进高成本的密码校验——
// 否则同时发 1000 个请求就是 1000 次猜测，限流形同虚设。
func TestLoginLimiter_ConcurrentAttemptsAreCapped(t *testing.T) {
	l := newLoginLimiter()
	var admitted atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if l.admit("admin", "1.1.1.1") {
				admitted.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := admitted.Load(); got != comboLockFails {
		t.Fatalf("并发尝试应只放行 %d 次，得 %d", comboLockFails, got)
	}
}
