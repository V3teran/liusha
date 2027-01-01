//go:build integration

package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/assistant"
	"github.com/V3teran/liusha/internal/cachestore"
	"github.com/V3teran/liusha/internal/conversation"
	fwllm "github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/llmconfig"
	"github.com/V3teran/liusha/internal/llmstore"
	"github.com/V3teran/liusha/internal/llmtest"
)

type unavailableModelCatalog struct{ err error }

func (c unavailableModelCatalog) ListProviders(context.Context, bool) ([]llmconfig.Provider, error) {
	return nil, c.err
}

func TestAssistantChoiceReadFailureLeavesConversationUnchanged(t *testing.T) {
	env := newAddressingEnv(t)
	ctx := t.Context()
	conv, err := env.convs.CreateConversation(ctx, "", "")
	require.NoError(t, err)
	failure := errors.New("读取模型显示名失败")
	svc := &Service{Conversations: env.convs, Models: unavailableModelCatalog{failure}}
	_, _, err = svc.SetAssistantModel(ctx, conv.ID, conversation.AssistantChoice{ReasoningEffort: "high"})
	require.ErrorIs(t, err, failure)
	got, err := env.convs.GetConversation(ctx, conv.ID)
	require.NoError(t, err)
	require.Equal(t, conv.AssistantChoice, got.AssistantChoice, "请求失败时不能已经改变会话选择")
}

func TestAssistantChoiceConcurrentWrite(t *testing.T) {
	env := newAddressingEnv(t)
	ctx := t.Context()
	svc := &Service{Conversations: env.convs}
	for _, tc := range []struct{ name, sql string }{
		{"修改", `UPDATE conversation SET assistant_reasoning_effort='low' WHERE id=$1`},
		{"删除", `DELETE FROM conversation WHERE id=$1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conv, err := env.convs.CreateConversation(ctx, "", "")
			require.NoError(t, err)
			tx, err := env.pool.Begin(ctx)
			require.NoError(t, err)
			defer func() { _ = tx.Rollback(ctx) }()
			_, err = tx.Exec(ctx, tc.sql, conv.ID)
			require.NoError(t, err)

			// 让第二次保存确实等在会话行上，再提交第一次变更。
			saveCtx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			done := make(chan struct{})
			var change conversation.AssistantChoiceChange
			var saveErr error
			go func() {
				defer close(done)
				_, change, saveErr = svc.SetAssistantModel(saveCtx, conv.ID, conversation.AssistantChoice{ReasoningEffort: "high"})
			}()
			require.Eventually(t, func() bool {
				var waiting bool
				err := env.pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity
					WHERE $1::int = ANY(pg_blocking_pids(pid)))`, tx.Conn().PgConn().PID()).Scan(&waiting)
				return err == nil && waiting
			}, 5*time.Second, 10*time.Millisecond)
			require.NoError(t, tx.Commit(ctx))
			<-done
			if tc.name == "删除" {
				require.ErrorIs(t, saveErr, pgx.ErrNoRows)
				return
			}
			require.NoError(t, saveErr)
			require.Equal(t, "low", change.Before.ReasoningEffort)
			require.Equal(t, "high", change.After.ReasoningEffort)
		})
	}
}

// newModelServer 起一行模型的替身：一律答「好」，密钥按这一行的编号给。
func newModelServer(t *testing.T, code string) *llmtest.Model {
	t.Helper()
	m := llmtest.New(llmtest.WithKey("k-" + code))
	for range 5 {
		m.Reply("好")
	}
	m.Server(t)
	return m
}

// efforts 是每个请求下发的思考深度（没带为空串），按先后。
func efforts(m *llmtest.Model) []string {
	var out []string
	for _, c := range m.Calls() {
		out = append(out, string(c.ReasoningEffort))
	}
	return out
}

// modelRows 是两行模型的路由配置：助手池里是 pool；pinned 不在池里也能点名；refused 里的成员报「用不了」。
type modelRows struct {
	urls    map[string]string
	refused map[string]error
}

func (f modelRows) Pools(context.Context) (map[fwllm.CallRole][]fwllm.PoolMember, error) {
	one := fwllm.PoolMember{Code: "pool", Tier: 1, Enabled: true, HasKey: true, ContextWindow: 64000}
	return map[fwllm.CallRole][]fwllm.PoolMember{fwllm.CallAssistant: {one}, fwllm.CallDefault: {one}}, nil
}

func (f modelRows) GetProviderSpec(_ context.Context, code string) (fwllm.ProviderSpec, error) {
	if err, ok := f.refused[code]; ok {
		return fwllm.ProviderSpec{}, err
	}
	return fwllm.ProviderSpec{
		Code: code, Type: fwllm.ProviderTypeOpenAIChatCompletions, BaseURL: f.urls[code],
		Model: "m-" + code, APIKey: "k-" + code, MaxTokens: 4096, ContextWindow: 64000,
	}, nil
}

// 会话给助手选的模型：能选的与缺省的列得对；没另选走模型池；选了就照它（不在池里的也能点名，深度照另选的）；
// 点名的模型用不了时明说、不换成池里的别人；选不了的当场拒绝；新会话随首条消息带上选择。整条链路
// 走到发出去的请求：两行模型各是一个替身服务，看谁的请求、带没带深度。
func TestAssistantModelChoice(t *testing.T) {
	env := newAddressingEnv(t)
	ctx := t.Context()
	poolModel, pinnedModel := newModelServer(t, "pool"), newModelServer(t, "pinned")
	rows := modelRows{
		urls:    map[string]string{"pool": poolModel.Server(t).URL, "pinned": pinnedModel.Server(t).URL},
		refused: map[string]error{},
	}
	router := fwllm.NewRouterWithOpts(rows, fwllm.RetryOptions{})
	// 模型配置是库里的真行、经运行期同一个读法（llmstore）：会话上记的选择有外键，指向的就是这些行
	models := llmconfig.NewStore(env.pool)
	keyed := []byte("encrypted")
	for _, row := range []llmconfig.ProviderParams{
		{Code: "pool", DisplayName: "模型甲", EncryptedAPIKey: keyed},
		{Code: "pinned", DisplayName: "模型乙", EncryptedAPIKey: keyed},
		{Code: "nokey", DisplayName: "没密钥的"},
	} {
		row.Type, row.BaseURL, row.DefaultModel, row.MaxTokens, row.ContextWindow, row.Enabled =
			llmconfig.ProviderTypeOpenAIChatCompletions, "https://model.invalid", "m-"+row.Code, 4096, 64000, true
		if _, err := models.CreateProvider(ctx, row); err != nil {
			t.Fatalf("建一行模型配置: %v", err)
		}
	}
	svc := &Service{
		Conversations: env.convs, Publisher: env.pub,
		Router: &RoleRouter{Router: router},
		Models: llmstore.New(env.pool, cachestore.New(env.rdb, 0)),
	}
	conv, err := env.convs.CreateConversation(ctx, "", "")
	require.NoError(t, err)
	question, err := env.convs.AppendMessage(ctx, conv.ID, conversation.RoleUser, conversation.KindMessage, "在吗", nil)
	require.NoError(t, err)

	// ask 让助手回答那条提问，交回落下的回答；没落下来时交回错误。
	ask := func(t *testing.T, convID string) (conversation.Message, error) {
		t.Helper()
		if err := svc.answer(t.Context(), convID, "", nil, func(a *assistant.Service) error {
			return a.Answer(t.Context(), convID, question.Seq, "在吗")
		}); err != nil {
			return conversation.Message{}, err
		}
		msgs, err := env.convs.ListMessages(t.Context(), convID, 0, 50)
		require.NoError(t, err)
		var last conversation.Message
		for _, m := range msgs {
			if m.Role == conversation.RoleAssistant && m.Kind == conversation.KindMessage && m.Seq > question.Seq {
				last = m // 取最后一次回答：前几步也可能答过
			}
		}
		if last.Seq == 0 {
			return conversation.Message{}, errors.New("助手没有落下回答")
		}
		return last, nil
	}
	answeredBy := func(m conversation.Message) assistant.AnsweredBy {
		t.Helper()
		var meta struct {
			Model assistant.AnsweredBy `json:"model"`
		}
		require.NoError(t, json.Unmarshal(m.Metadata, &meta))
		return meta.Model
	}

	t.Run("能选的与缺省的", func(t *testing.T) {
		options, err := svc.AssistantModelOptions(ctx)
		require.NoError(t, err)
		require.Len(t, options.Models, 2, "没密钥的行选了也用不了，不该列")
		names := make([]string, 0, 2)
		for _, m := range options.Models {
			names = append(names, m.Name)
		}
		require.ElementsMatch(t, []string{"模型甲", "模型乙"}, names)
		require.Len(t, options.Defaults, 1, "没人另选时是助手池里顺位最小的那一档")
		require.Equal(t, "pool", options.Defaults[0].Code)
	})

	t.Run("没另选时走模型池，深度用那一行的缺省", func(t *testing.T) {
		answer, err := ask(t, conv.ID)
		require.NoError(t, err)
		require.Equal(t, assistant.AnsweredBy{Code: "pool", ID: "m-pool", Name: "模型甲"}, answeredBy(answer), "回答上应记下是模型池里的那名成员答的，连同显示名")
		require.Equal(t, []string{""}, efforts(poolModel))
		require.Empty(t, efforts(pinnedModel), "没点名就不该找池外的模型")
	})

	t.Run("选了模型与深度就照它，不在池里的也能点名", func(t *testing.T) {
		saved, change, err := svc.SetAssistantModel(ctx, conv.ID, conversation.AssistantChoice{ProviderCode: " pinned ", ReasoningEffort: "max"})
		require.NoError(t, err)
		require.Equal(t, conversation.AssistantChoice{ProviderCode: "pinned", ReasoningEffort: "max"}, saved, "两头的空白去掉后记下")
		require.Equal(t, conversation.AssistantChoiceChange{
			Before: conversation.AssistantChoiceView{},
			After:  conversation.AssistantChoiceView{ProviderDisplayName: "模型乙", ReasoningEffort: "max"},
		}, change, "交回写入前后的选择，模型写显示名")
		got, err := env.convs.GetConversation(ctx, conv.ID)
		require.NoError(t, err)
		require.Equal(t, saved, got.AssistantChoice, "选择记在会话上")

		answer, err := ask(t, conv.ID)
		require.NoError(t, err)
		require.Equal(t, assistant.AnsweredBy{Code: "pinned", ID: "m-pinned", Name: "模型乙"}, answeredBy(answer))
		require.Equal(t, []string{"max"}, efforts(pinnedModel), "请求应带着另选的深度发给点名的模型")
		require.Len(t, efforts(poolModel), 1, "点名之后不再找模型池")
	})

	t.Run("改回跟随缺省：交回的前后看得出改回了什么；再记一次相同的，前后一样", func(t *testing.T) {
		_, change, err := svc.SetAssistantModel(ctx, conv.ID, conversation.AssistantChoice{})
		require.NoError(t, err)
		require.Equal(t, conversation.AssistantChoiceView{ProviderDisplayName: "模型乙", ReasoningEffort: "max"}, change.Before)
		require.Equal(t, conversation.AssistantChoiceView{}, change.After)
		got, err := env.convs.GetConversation(ctx, conv.ID)
		require.NoError(t, err)
		require.Equal(t, conversation.AssistantChoice{}, got.AssistantChoice)

		_, change, err = svc.SetAssistantModel(ctx, conv.ID, conversation.AssistantChoice{})
		require.NoError(t, err)
		require.Equal(t, change.Before, change.After, "内容没变时前后相同")
	})

	t.Run("选不了的当场拒绝", func(t *testing.T) {
		for name, choice := range map[string]conversation.AssistantChoice{
			"不存在的":    {ProviderCode: "gone"},
			"没密钥的":    {ProviderCode: "nokey"},
			"深度不在档位里": {ProviderCode: "pool", ReasoningEffort: "none"},
		} {
			_, _, err := svc.SetAssistantModel(ctx, conv.ID, choice)
			require.ErrorIs(t, err, conversation.ErrInvalidChoice, name)
		}
		_, _, err := svc.SetAssistantModel(ctx, "00000000-0000-4000-8000-000000000000", conversation.AssistantChoice{ProviderCode: "pool"})
		require.ErrorIs(t, err, pgx.ErrNoRows)
	})

	t.Run("点名的模型用不了时明说，不换成池里的别人", func(t *testing.T) {
		_, _, err := svc.SetAssistantModel(ctx, conv.ID, conversation.AssistantChoice{ProviderCode: "pinned", ReasoningEffort: "high"})
		require.NoError(t, err)
		rows.refused["pinned"] = fmt.Errorf("%w: provider %q 已停用", fwllm.ErrNotConfigured, "pinned")
		router.InvalidateAll()

		_, err = ask(t, conv.ID)
		require.ErrorIs(t, err, errAssistantModelUnavailable)
		require.Contains(t, answerFailureNotice(err), "给助手选的模型现在用不了")
		require.Len(t, efforts(poolModel), 1, "点名的模型用不了也不该换成模型池")
	})

	t.Run("新会话随首条消息带上选择", func(t *testing.T) {
		delete(rows.refused, "pinned") // 路由器手里是同一张表：原地删，换个新表它看不到
		router.InvalidateAll()
		convID, taskID, err := svc.StartConversation(ctx, "在吗", nil, nil, true, nil, conversation.AssistantChoice{ProviderCode: "pinned", ReasoningEffort: "low"})
		require.NoError(t, err)
		require.Empty(t, taskID, "问助手不建任务")
		got, err := env.convs.GetConversation(ctx, convID)
		require.NoError(t, err)
		require.Equal(t, conversation.AssistantChoice{ProviderCode: "pinned", ReasoningEffort: "low"}, got.AssistantChoice)

		// 回答是异步生成的：等它落下来，应是点名的模型带着另选的深度答的
		var by string
		require.Eventually(t, func() bool {
			msgs, err := env.convs.ListMessages(ctx, convID, 0, 10)
			if err != nil {
				return false
			}
			for _, m := range msgs {
				if m.Role == conversation.RoleAssistant && m.Kind == conversation.KindMessage {
					by = answeredBy(m).Code
					return true
				}
			}
			return false
		}, 10*time.Second, 50*time.Millisecond, "助手应落下回答")
		require.Equal(t, "pinned", by)
		require.Equal(t, []string{"max", "low"}, efforts(pinnedModel), "最后一次请求应带着新会话另选的深度")
	})
}
