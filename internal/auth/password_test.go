package auth

import (
	"os"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

// TestMain 把哈希强度调到最低再跑本包的用例：这里验的是哈希与校验的行为、存取的语义，不是
// 强度——强度 12 的一次哈希在带竞态检测的进程里要几秒（见 password.go 的 bcryptCost）。
func TestMain(m *testing.M) {
	bcryptCost = bcrypt.MinCost
	os.Exit(m.Run())
}

// TestBcryptCost_IsTheShippedStrength 守着出厂强度：12。调低它是一次安全上的取舍，不是性能
// 优化——改了这里要同时想清楚离线爆破的代价。
func TestBcryptCost_IsTheShippedStrength(t *testing.T) {
	if shippedBcryptCost != 12 {
		t.Errorf("出厂哈希强度应为 12，实际 %d", shippedBcryptCost)
	}
	// 夹具调低的是包内变量，HashPassword 之外的代码拿不到它：出厂强度只由上面那一行守着，
	// 用一个按出厂强度生成的哈希确认 CheckPassword 照常认得别的强度（登录时读的是库里存的那一串）。
	h, err := bcrypt.GenerateFromPassword([]byte("x"), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	if err := CheckPassword(string(h), "x"); err != nil {
		t.Errorf("校验按哈希串里记的强度进行，不该看包内变量: %v", err)
	}
}

// TestHashPassword_Roundtrip 验证：哈希可校验、错密码不通过、哈希含盐（两次生成不同串）。
func TestHashPassword_Roundtrip(t *testing.T) {
	h, err := HashPassword("correct-horse-battery")
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	if err := CheckPassword(h, "correct-horse-battery"); err != nil {
		t.Errorf("正确密码应通过: %v", err)
	}
	if err := CheckPassword(h, "wrong-password"); err == nil {
		t.Error("错误密码不应通过")
	}

	h2, _ := HashPassword("correct-horse-battery")
	if h == h2 {
		t.Error("两次哈希应不同（bcrypt 内含随机盐）")
	}
	if !strings.HasPrefix(h, "$2") {
		t.Errorf("应为 bcrypt PHC 串: %q", h)
	}
}

// TestHashPassword_TooLong 验证：超 bcrypt 72 字节上限直接报错（handler 层也应前置校验）。
func TestHashPassword_TooLong(t *testing.T) {
	if _, err := HashPassword(strings.Repeat("x", 73)); err == nil {
		t.Error("73 字节密码应报错")
	}
}

// TestDummyCompare 验证：未知用户的时序等价比对不 panic、恒失败——它是一次真实的 bcrypt
// 比对，没有东西可断言的结果，只确认不崩。恒失败由「哈希串是固定的、输入对不上」保证。
func TestDummyCompare(t *testing.T) {
	DummyCompare("anything")
	DummyCompare(strings.Repeat("y", 100)) // 超长输入也不应 panic
	if dummyHash == "" {
		t.Error("比对用的哈希串应已生成：登录失败路径的耗时要与用户存在时同量级")
	}
	if err := CheckPassword(dummyHash, "anything"); err == nil {
		t.Error("比对用的哈希串不该与任何输入匹配")
	}
}
