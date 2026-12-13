package leader

import (
	"testing"
)

// 锁名映射：同一名字总是同一个键，不同名字不同键（不同角色的循环各管各的锁）。
func TestKey(t *testing.T) {
	first := Key(RunnerLoops)
	if Key(RunnerLoops) != first {
		t.Fatal("同一个名字应映射到同一个键")
	}
	if Key(APIScheduler) == first {
		t.Fatal("不同角色的锁不应落到同一个键上")
	}
	if Key(RunnerLoops) == Key("another") {
		t.Fatal("不同名字不应映射到同一个键")
	}
}
