package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/workgroup"
)

// 只依赖会话存储和时间线发布器；不接入普通消息的意图判断与续接入口。
// 讨论发布之后谁该回应（被点到的工作成员公开回应，被点到的助手回答）由发布之后的处理方决定
// （DiscussionPoster）；没装配时讨论只是落库与广播。
type discussionStore interface {
	PostDiscussion(ctx context.Context, id string, accountID int64, draft workgroup.Discussion) (conversation.Message, error)
	WithdrawDiscussion(ctx context.Context, id string, accountID, seq int64) (conversation.Message, *conversation.Message, error)
}

func registerDiscussionRoutes(r gin.IRouter, d Deps) {
	store, ok := d.Conversations.(discussionStore)
	if !ok {
		return
	}
	h := discussionHandler{store: store, publisher: d.ConversationPublisher, conversations: d.Conversations, workItems: d.WorkItems}
	h.poster, _ = d.FollowUp.(DiscussionPoster)
	r.POST("/conversations/:id/discussions", uuidID, h.post)
	r.DELETE("/conversations/:id/discussions/:seq", uuidID, h.withdraw)
}

type discussionHandler struct {
	store         discussionStore
	publisher     ConversationPublisher
	conversations ConversationsAPI
	workItems     WorkItemResolver
	// poster 处理发布之后的点名（nil = 没有装配，讨论不触发回应）。
	poster DiscussionPoster
}

func (h discussionHandler) post(c *gin.Context) {
	var draft workgroup.Discussion
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20))
	dec.DisallowUnknownFields()
	if dec.Decode(&draft) != nil || dec.Decode(new(any)) != io.EOF || draft.Mentions == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请提交讨论正文、提及列表和可选的回复序号"})
		return
	}
	// 引用的工作项先核对再落消息：消息里不留指向别的任务、或根本不存在的引用。
	refs, err := h.resolveRefs(c.Request.Context(), c.Param("id"), draft.RefIDs)
	if err != nil {
		discussionError(c, err)
		return
	}
	draft.Refs = refs
	msg, err := h.store.PostDiscussion(c.Request.Context(), c.Param("id"), c.GetInt64(ctxAccountID), draft)
	if err != nil {
		discussionError(c, err)
		return
	}
	h.publish(c, &msg)
	if h.poster != nil {
		h.poster.DiscussionPosted(c.Request.Context(), c.Param("id"), msg)
	}
	c.JSON(http.StatusOK, msg)
}

// resolveRefs 把讨论消息引用的工作项对着会话绑定的任务核对。没装配探索图、或会话还没有任务，
// 都没有可引用的东西。
func (h discussionHandler) resolveRefs(ctx context.Context, conversationID string, ids []string) ([]workgroup.Ref, error) {
	ids, err := workgroup.NormalizeRefIDs(ids)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	if h.workItems == nil || h.conversations == nil {
		return nil, workgroup.ErrNoWorkItems
	}
	fetched, err := h.conversations.GetConversation(ctx, conversationID)
	if err != nil {
		return nil, err
	}
	if fetched.TaskID == "" {
		return nil, workgroup.ErrNoWorkItems
	}
	return h.workItems.WorkItems(ctx, fetched.TaskID, ids)
}

func (h discussionHandler) withdraw(c *gin.Context) {
	seq, err := strconv.ParseInt(c.Param("seq"), 10, 64)
	if err != nil || seq < 1 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "消息序号必须是正整数"})
		return
	}
	msg, notice, err := h.store.WithdrawDiscussion(c.Request.Context(), c.Param("id"), c.GetInt64(ctxAccountID), seq)
	if err != nil {
		discussionError(c, err)
		return
	}
	h.publish(c, notice)
	c.JSON(http.StatusOK, msg)
}

func (h discussionHandler) publish(c *gin.Context, msg *conversation.Message) {
	if h.publisher == nil || msg == nil {
		return
	}
	// 入库已提交，发送者关闭窗口不应影响其他订阅者。
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 3*time.Second)
	defer cancel()
	if err := h.publisher.PublishMessage(ctx, msg.ConversationID, msg); err != nil {
		apiLog.Warn().Str("conversation_id", msg.ConversationID).Int64("seq", msg.Seq).Msg("讨论事件推送失败，重连时可补回")
	}
}

func discussionError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, workgroup.ErrInvalid), errors.Is(err, workgroup.ErrRefInvalid),
		errors.Is(err, explorationgraph.ErrNotWorkItem):
		respondErr(c, http.StatusBadRequest, err)
	case errors.Is(err, conversation.ErrNotDiscussionAuthor):
		respondErr(c, http.StatusForbidden, err)
	default:
		respondErr(c, http.StatusInternalServerError, err)
	}
}
