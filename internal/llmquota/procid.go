package llmquota

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"strconv"
	"time"
)

// startNanos 是进程启动时刻（随机源不可用时兜底用）。
var startNanos = time.Now().UnixNano

// newProcID 生成本进程的租约标识前缀：主机名 + PID + 一小段随机。
//
// 只用 PID 不够：容器里每个容器的 PID 都是 1，两个 runner 副本会撞上；只用主机名也不够：
// 同一台机器上跑两个实例（开发形态）会撞。撞了会怎样：一方的租约被另一方当成自己的释放掉，
// 名额提前空出、实际超卖——正好是这份账本要避免的事。
func newProcID() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "unknown"
	}
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		// 系统随机源不可用：退回「主机 + 进程 + 启动时刻派生值」，同一进程内仍然唯一
		return host + "-" + strconv.Itoa(os.Getpid()) + "-" + strconv.FormatInt(startNanos(), 36)
	}
	return host + "-" + strconv.Itoa(os.Getpid()) + "-" + hex.EncodeToString(b[:])
}
