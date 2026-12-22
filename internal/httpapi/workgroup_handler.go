package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"github.com/V3teran/liusha/internal/agent"
	"github.com/V3teran/liusha/internal/assistant"
	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/conversation"
)

type WorkgroupAPI interface {
	Workgroup(ctx context.Context, id string, accountID int64) (conversation.Workgroup, error)
	AnnouncementHistory(ctx context.Context, id string) ([]conversation.Announcement, error)
	ChangeAnnouncement(ctx context.Context, id string, accountID, version int64, content *string) (int64, *conversation.Message, error)
}

type ConversationPublisher interface {
	PublishMessage(ctx context.Context, conversationID string, msg any) error
}

// 名册只选公开字段，绝不直接序列化配置。取四个工作成员的生效配置（见 agent.Team），读不到的沿用出厂名册。
type workgroupMember struct {
	Code        string `json:"code"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

func workgroupMembers(ctx context.Context, cfg ConfigAPI) ([]workgroupMember, error) {
	var configured []agent.Agent
	if cfg != nil {
		agents, err := cfg.Agents(ctx)
		if err != nil {
			return nil, err
		}
		configured = agents
	}
	team := agent.Team(configured)
	members := make([]workgroupMember, 0, len(team))
	for _, a := range team {
		members = append(members, workgroupMember{a.Code, a.Name, a.Description})
	}
	return members, nil
}

func workgroupHandler(api WorkgroupAPI, cfg ConfigAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		group, err := api.Workgroup(ctx, c.Param("id"), c.GetInt64(ctxAccountID))
		if err != nil {
			workgroupError(c, err)
			return
		}
		members, err := workgroupMembers(ctx, cfg)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, errors.New("读取工作群成员失败"))
			return
		}
		// 群主的职责是固定的产品定义，与助手看到的名册是同一句：成员抽屉里群主那一行读它，前端不另存一份。
		c.JSON(http.StatusOK, struct {
			conversation.Workgroup
			Members   []workgroupMember `json:"members"`
			OwnerDuty string            `json:"owner_duty"`
		}{group, members, assistant.OwnerDuty})
	}
}

func announcementHistoryHandler(api WorkgroupAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		items, err := api.AnnouncementHistory(c.Request.Context(), c.Param("id"))
		if err != nil {
			workgroupError(c, err)
			return
		}
		if items == nil {
			items = []conversation.Announcement{}
		}
		c.JSON(http.StatusOK, gin.H{"items": items})
	}
}

func changeAnnouncementHandler(api WorkgroupAPI, publisher ConversationPublisher, aud OpAudit) gin.HandlerFunc {
	return func(c *gin.Context) {
		version, content, err := announcementInput(c)
		if err != nil {
			respondErr(c, http.StatusBadRequest, err)
			return
		}
		ctx, id := c.Request.Context(), c.Param("id")
		version, event, err := api.ChangeAnnouncement(ctx, id, c.GetInt64(ctxAccountID), version, content)
		if err != nil {
			workgroupError(c, err)
			return
		}
		if event != nil {
			action := audit.ActionAnnouncementSet
			if content == nil {
				action = audit.ActionAnnouncementDelete
			}
			appendOpAudit(c, aud, action, "conversation", id, gin.H{"version": version})
			if publisher != nil {
				if err := publisher.PublishMessage(ctx, id, event); err != nil {
					apiLog.Warn().Err(err).Str("conversation_id", id).Msg("群公告通知推送失败")
				}
			}
		}
		c.JSON(http.StatusOK, gin.H{"version": version})
	}
}

func announcementInput(c *gin.Context) (int64, *string, error) {
	if c.Request.Method == http.MethodDelete {
		version, err := strconv.ParseInt(c.Query("version"), 10, 64)
		if err != nil || version < 0 {
			return 0, nil, errors.New("请提供有效的公告版本")
		}
		return version, nil, nil
	}
	var body struct {
		Content string `json:"content"`
		Version *int64 `json:"version"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || body.Version == nil || *body.Version < 0 {
		return 0, nil, errors.New("请提供公告内容及有效的版本")
	}
	body.Content = strings.TrimSpace(body.Content)
	if body.Content == "" || strings.ContainsRune(body.Content, 0) || utf8.RuneCountInString(body.Content) > 4000 {
		return 0, nil, errors.New("群公告须为 1 至 4000 字的文本")
	}
	return *body.Version, &body.Content, nil
}

func workgroupError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, conversation.ErrNotOwner):
		respondErr(c, http.StatusForbidden, err)
	case errors.Is(err, conversation.ErrNotWorkgroup), errors.Is(err, conversation.ErrAnnouncementConflict):
		respondErr(c, http.StatusConflict, err)
	default:
		respondErr(c, http.StatusInternalServerError, err)
	}
}
