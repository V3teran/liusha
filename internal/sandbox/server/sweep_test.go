package server

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func mkFile(t *testing.T, p string, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func setDirTimes(t *testing.T, root string, mtime time.Time) {
	t.Helper()
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err == nil && info.IsDir() {
			_ = os.Chtimes(p, mtime, mtime)
		}
		return nil
	})
}

// 同一批次里：久无活动的任务被清扫，近期续跑写过证据的任务保留（即便批次目录本身很旧）。
func TestSweepExpiredTaskDirs_PerTaskActivity(t *testing.T) {
	root := t.TempDir()
	old := time.Now().AddDate(0, 0, -30)
	recent := time.Now().Add(-time.Hour)

	mkFile(t, filepath.Join(root, "asg-1", "task-old", "out", "report.md"), old)
	mkFile(t, filepath.Join(root, "asg-1", "task-active", "out", "evidence.txt"), recent)
	mkFile(t, filepath.Join(root, "asg-2", "task-gone", "out", "x"), old)
	mkFile(t, filepath.Join(root, ".staging", "pending", "u", "f"), old)
	setDirTimes(t, root, old) // 所有目录 mtime 都很旧：只能靠子树内文件判断活动

	removed := sweepExpiredTaskDirs(root, time.Now().AddDate(0, 0, -7))

	exists := func(rel string) bool { _, err := os.Stat(filepath.Join(root, rel)); return err == nil }
	if exists("asg-1/task-old") {
		t.Error("久无活动的任务应被清扫")
	}
	if !exists("asg-1/task-active/out/evidence.txt") {
		t.Error("近期有写入的任务不应被清扫")
	}
	if !exists("asg-1") {
		t.Error("仍有任务的批次目录应保留")
	}
	if exists("asg-2") {
		t.Error("任务全部清空的批次目录应删除")
	}
	if !exists(".staging/pending/u/f") {
		t.Error("点前缀目录（附件暂存）不归本清扫器处理")
	}
	if len(removed) != 3 {
		t.Errorf("应删除 3 项（task-old、task-gone、asg-2），得 %v", removed)
	}
}

// 留存清扫循环：启动即扫一轮（不等首个周期）；retentionDays ≤ 0 = 永久保留直接返回；
// ctx 取消即退出。周期本体（6 小时）不测，清扫的判定逻辑由 sweepExpiredTaskDirs 的用例守住。
func TestRunWorkspaceSweep(t *testing.T) {
	root := t.TempDir()
	expired := filepath.Join(root, "w", "old-task")
	fresh := filepath.Join(root, "w", "new-task")
	for _, dir := range []string{expired, fresh} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().AddDate(0, 0, -30)
	if err := os.Chtimes(expired, old, old); err != nil {
		t.Fatal(err)
	}

	// 永久保留：直接返回，什么都不动。
	RunWorkspaceSweep(t.Context(), root, 0)
	if _, err := os.Stat(expired); err != nil {
		t.Fatalf("retentionDays=0 不应清扫: %v", err)
	}

	// 启动即扫：过期目录被清掉、新目录保留；随后阻塞在周期上，取消即退出。
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunWorkspaceSweep(ctx, root, 7)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(expired); os.IsNotExist(err) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(expired); !os.IsNotExist(err) {
		t.Fatal("启动即扫应清掉过期目录")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("未过期目录不应受影响: %v", err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("取消后清扫循环未退出")
	}
}
