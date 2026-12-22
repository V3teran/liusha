//go:build integration

package conversation_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/task"
)

// 同一对话的「为对话建任务」互斥：普通会话里接连发两条要执行的消息，两次分流都读到
// 对话还没有任务，各建一个——对话只连得上后建的那个，先建的任务在后台跑着、对话里却
// 停不掉。锁跨进程（api 多副本），不同对话互不阻塞。
func TestExclusiveDispatch_SerializesPerConversation(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	ctx := context.Background()
	store := conversation.NewStore(pool)
	a, err := store.CreateConversation(ctx, "a", "")
	if err != nil {
		t.Fatal(err)
	}
	b, err := store.CreateConversation(ctx, "b", "")
	if err != nil {
		t.Fatal(err)
	}

	var inside, maxInside atomic.Int32
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := store.ExclusiveDispatch(ctx, a.ID, func(context.Context) error {
				n := inside.Add(1)
				for {
					m := maxInside.Load()
					if n <= m || maxInside.CompareAndSwap(m, n) {
						break
					}
				}
				time.Sleep(50 * time.Millisecond)
				inside.Add(-1)
				return nil
			})
			if err != nil {
				t.Error(err)
			}
		}()
	}
	// 另一个对话不受影响：a 的锁被占着时 b 照样进得去
	entered := make(chan struct{})
	go func() {
		_ = store.ExclusiveDispatch(ctx, b.ID, func(context.Context) error { close(entered); return nil })
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("别的对话不应被阻塞")
	}
	wg.Wait()
	if maxInside.Load() != 1 {
		t.Fatalf("同一对话同时只能有一个分流在建任务，最多同时 %d 个", maxInside.Load())
	}
	// fn 的错误原样交还
	sentinel := errors.New("x")
	if err := store.ExclusiveDispatch(ctx, a.ID, func(context.Context) error { return sentinel }); !errors.Is(err, sentinel) {
		t.Fatalf("应交还 fn 的错误，得 %v", err)
	}
}

// 删除对话以任务行为准、与续接串行：任务进行中拒删；判定与删除之间任务被续接（对话里
// 追加要求重开任务，先锁任务行）不会留下一个正在跑、对话却没了的任务。
func TestDeleteConversation(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	ctx := context.Background()
	store := conversation.NewStore(pool)
	tasks := task.NewStore(pool)
	tk, err := tasks.Create(ctx, task.NewParams{Sandbox: "main", AssignmentID: dbtest.SeedAssignment(t, pool), Goal: "扫描 http://a.test"})
	if err != nil {
		t.Fatal(err)
	}
	c, err := store.CreateConversation(ctx, "c", tk.ID)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := store.DeleteConversation(ctx, c.ID); !errors.Is(err, conversation.ErrTaskActive) {
		t.Fatalf("任务进行中应拒删，得 %v", err)
	}
	if _, err := tasks.Abort(ctx, tk.ID, task.EndingStopped, "停"); err != nil {
		t.Fatal(err)
	}
	deleted, err := store.DeleteConversation(ctx, c.ID)
	if err != nil {
		t.Fatalf("任务已结束应可删，得 %v", err)
	}
	// 返回被删的对话：行已经不在了，操作审计靠它说清删的是哪一个
	if deleted.ID != c.ID || deleted.Title != "c" || deleted.TaskID != tk.ID {
		t.Fatalf("应返回被删的对话（编号、标题、关联任务），得 %+v", deleted)
	}
	if _, err := store.GetConversation(ctx, c.ID); err == nil {
		t.Fatal("对话应已删除")
	}

	// 普通会话（无任务）照常删，返回的那一份没有关联任务
	conv, err := store.CreateConversation(ctx, "assistant", "")
	if err != nil {
		t.Fatal(err)
	}
	if deleted, err := store.DeleteConversation(ctx, conv.ID); err != nil || deleted.TaskID != "" {
		t.Fatalf("无任务的对话应可删且返回的那一份没有任务，得 %+v %v", deleted, err)
	}
}

// 自动生成的标题不覆盖人改的标题：普通会话先被改过名、之后在对话里升级成任务，生成开始时
// 读到的已经是手工标题，按「标题仍是生成开始时那一版」判定拦不住它（曾经如此）；生成期间改名
// 同理。没被人改过的照常回填；把标题清空即撤销人工标记。
func TestSetGeneratedTitle_NeverOverwritesManualTitle(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	ctx := context.Background()
	store := conversation.NewStore(pool)
	title := func(id string) string {
		t.Helper()
		got, err := store.GetConversation(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return got.Title
	}

	auto, err := store.CreateConversation(ctx, "首条消息摘要", "")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := store.SetGeneratedTitle(ctx, auto.ID, "生成的标题"); err != nil || !ok {
		t.Fatalf("没被人改过的标题应回填，得 ok=%v err=%v", ok, err)
	}
	if got := title(auto.ID); got != "生成的标题" {
		t.Fatalf("应回填生成的标题，得 %q", got)
	}

	manual, err := store.CreateConversation(ctx, "首条消息摘要", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetTitle(ctx, manual.ID, "我改的名字"); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.SetGeneratedTitle(ctx, manual.ID, "生成的标题"); err != nil || ok {
		t.Fatalf("人改过的标题不应被回填，得 ok=%v err=%v", ok, err)
	}
	if got := title(manual.ID); got != "我改的名字" {
		t.Fatalf("手工标题应保留，得 %q", got)
	}

	if err := store.SetTitle(ctx, manual.ID, ""); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.SetGeneratedTitle(ctx, manual.ID, "生成的标题"); err != nil || !ok {
		t.Fatalf("清空标题后没有手工标题可保护，应回填，得 ok=%v err=%v", ok, err)
	}
}
