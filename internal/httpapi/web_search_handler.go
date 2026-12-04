// Package httpapi: 网页检索的搜索服务 handler（前端「工具」页 web_search 详情里的「搜索服务」，
// /web-search 系列）。
//
// 搜索服务按顺序接入，可以接多个：一次检索从第一个开始，暂时不可用或接入有误就换下一个。
// 每个服务定三样：协议（支持的协议与接入要点随列表一起给出，页面据此渲染表单）、服务地址
// （有公共地址的协议留空即用缺省）、密钥（加密落库，与模型密钥同一套机制；前端直填的明文只在
// 本次请求内持有，响应里只给有没有设置与尾号）。runner 每轮运行开始时按当下的配置装配，保存
// 即在下一轮运行生效。

package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/V3teran/liusha/internal/websearch"
)

// WebSearchAPI 读写搜索服务的配置；*websearch.Store 满足。
type WebSearchAPI interface {
	List(ctx context.Context) ([]websearch.Record, error)
	Get(ctx context.Context, id string) (websearch.Record, error)
	Create(ctx context.Context, p websearch.Params) (websearch.Record, error)
	Update(ctx context.Context, id string, p websearch.Params) (websearch.Record, error)
	Delete(ctx context.Context, id string) error
	Reorder(ctx context.Context, ids []string) error
	AnyEnabled(ctx context.Context) (bool, error)
}

// KeyDecrypter 解开已存的密钥密文（*cryptx.Cipher 满足）：测试一个已保存的搜索服务时用。
type KeyDecrypter interface {
	Decrypt(sealed []byte) (string, error)
}

// diagnoseQuery 是测试搜索服务时发的查询：只看服务能不能完成一次检索，内容无所谓。
const diagnoseQuery = "open source software"

// webSearchServiceBody 是新建 / 修改一个搜索服务的请求体。修改时 api_key 留空 = 保留已存的密钥，
// clear_api_key 为真时清除（自建实例不再需要鉴权时）。enabled 不给 = 启用。
type webSearchServiceBody struct {
	Protocol    string `json:"protocol"`
	Endpoint    string `json:"endpoint"`
	APIKey      string `json:"api_key"`
	ClearAPIKey bool   `json:"clear_api_key"`
	Enabled     *bool  `json:"enabled"`
}

func registerWebSearchRoutes(r gin.IRouter, d Deps) {
	if d.WebSearch == nil {
		return
	}
	r.GET("/web-search", listWebSearchHandler(d.WebSearch))
	r.DELETE("/web-search/services/:id", uuidID, deleteWebSearchHandler(d.WebSearch))
	r.PUT("/web-search/order", reorderWebSearchHandler(d.WebSearch))
	// 保存路径必须能加密明文密钥才开
	if d.KeyEncrypter != nil {
		r.POST("/web-search/services", createWebSearchHandler(d.WebSearch, d.KeyEncrypter))
		r.PUT("/web-search/services/:id", uuidID, updateWebSearchHandler(d.WebSearch, d.KeyEncrypter))
	}
	if d.KeyDecrypter != nil {
		r.POST("/web-search/diagnose", diagnoseWebSearchHandler(d.WebSearch, d.KeyDecrypter))
	}
}

// listWebSearchHandler 处理 GET /web-search：按检索顺序列出搜索服务，附支持的协议与接入要点。
func listWebSearchHandler(api WebSearchAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		recs, err := api.List(c.Request.Context())
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		out := make([]gin.H, 0, len(recs))
		for _, r := range recs {
			out = append(out, webSearchServiceJSON(r))
		}
		c.JSON(http.StatusOK, gin.H{"services": out, "protocols": websearch.Protocols()})
	}
}

// createWebSearchHandler 处理 POST /web-search/services：新建一个搜索服务，排在最后。
func createWebSearchHandler(api WebSearchAPI, enc KeyEncrypter) gin.HandlerFunc {
	return func(c *gin.Context) {
		var b webSearchServiceBody
		if err := c.ShouldBindJSON(&b); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体非法: " + err.Error()})
			return
		}
		key := strings.TrimSpace(b.APIKey)
		p, ok := webSearchParams(c, b, key != "")
		if !ok {
			return
		}
		if !sealKey(c, enc, key, &p) {
			return
		}
		rec, err := api.Create(c.Request.Context(), p)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		c.JSON(http.StatusCreated, gin.H{"service": webSearchServiceJSON(rec)})
	}
}

// updateWebSearchHandler 处理 PUT /web-search/services/:id：修改一个搜索服务（顺序不在这里改）。
func updateWebSearchHandler(api WebSearchAPI, enc KeyEncrypter) gin.HandlerFunc {
	return func(c *gin.Context) {
		var b webSearchServiceBody
		if err := c.ShouldBindJSON(&b); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体非法: " + err.Error()})
			return
		}
		ctx, id := c.Request.Context(), c.Param("id")
		prev, err := api.Get(ctx, id)
		if errors.Is(err, websearch.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
			return
		}
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		key := strings.TrimSpace(b.APIKey)
		// 已存的密钥属于原来那家服务：换了协议而没有重填，就不能把它带去新的服务
		keepable := !b.ClearAPIKey && prev.HasKey() && websearch.Protocol(strings.TrimSpace(b.Protocol)) == prev.Protocol
		p, ok := webSearchParams(c, b, key != "" || keepable)
		if !ok {
			return
		}
		switch {
		case key != "":
			if !sealKey(c, enc, key, &p) {
				return
			}
		case keepable:
			p.KeepExistingKey = true
		default:
			// 以空密文落库即清除
		}
		rec, err := api.Update(ctx, id, p)
		if errors.Is(err, websearch.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
			return
		}
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"service": webSearchServiceJSON(rec)})
	}
}

// deleteWebSearchHandler 处理 DELETE /web-search/services/:id。
func deleteWebSearchHandler(api WebSearchAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		err := api.Delete(c.Request.Context(), c.Param("id"))
		if errors.Is(err, websearch.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
			return
		}
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	}
}

// reorderWebSearchHandler 处理 PUT /web-search/order {ids}：ids 是全部搜索服务的新顺序。
// 没有恰好列出全部服务（列表在别处被改过）→ 409，页面刷新后再排。
func reorderWebSearchHandler(api WebSearchAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		var b struct {
			IDs []string `json:"ids"`
		}
		if err := c.ShouldBindJSON(&b); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体非法: " + err.Error()})
			return
		}
		for _, id := range b.IDs {
			if _, err := uuid.Parse(id); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "ids 里有不是搜索服务编号的值"})
				return
			}
		}
		err := api.Reorder(c.Request.Context(), b.IDs)
		if errors.Is(err, websearch.ErrOrderMismatch) {
			c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
			return
		}
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	}
}

// diagnoseWebSearchHandler 处理 POST /web-search/diagnose：按表单当前值实测一次检索（不落库）。
// 密钥：api_key 非空测它；为空且给了 id 时测那个服务已存的密钥。实测结果（成功、暂时不可用、
// 接入有误）都以 200 返回；表单本身不合法才 400。
func diagnoseWebSearchHandler(api WebSearchAPI, dec KeyDecrypter) gin.HandlerFunc {
	return func(c *gin.Context) {
		var b struct {
			webSearchServiceBody
			ID string `json:"id"`
		}
		if err := c.ShouldBindJSON(&b); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体非法: " + err.Error()})
			return
		}
		ctx := c.Request.Context()
		key := strings.TrimSpace(b.APIKey)
		protocol := websearch.Protocol(strings.TrimSpace(b.Protocol))
		if key == "" && b.ID != "" && !b.ClearAPIKey {
			if _, err := uuid.Parse(b.ID); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "id 不是搜索服务编号"})
				return
			}
			prev, err := api.Get(ctx, b.ID)
			if errors.Is(err, websearch.ErrNotFound) {
				c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
				return
			}
			if err != nil {
				respondErr(c, http.StatusInternalServerError, err)
				return
			}
			if prev.HasKey() && prev.Protocol == protocol { // 已存的密钥只发给它原来那家服务
				if key, err = dec.Decrypt(prev.EncryptedAPIKey); err != nil {
					respondErr(c, http.StatusInternalServerError, errors.New("已存的密钥解不开，请重新填写"))
					return
				}
			}
		}
		endpoint, err := websearch.Validate(protocol, strings.TrimSpace(b.Endpoint), key != "")
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		svc := websearch.Service{Protocol: protocol, Endpoint: endpoint, APIKey: key}
		actx, cancel := context.WithTimeout(ctx, websearch.AttemptTimeout)
		defer cancel()
		start := time.Now()
		res, err := svc.Search(actx, diagnoseQuery, 5)
		out := gin.H{"duration_ms": time.Since(start).Milliseconds()}
		var f *websearch.Failure
		switch {
		case err == nil:
			titles := make([]string, 0, len(res))
			for _, r := range res {
				titles = append(titles, r.Title)
			}
			out["ok"], out["result_count"], out["titles"] = true, len(res), titles
		case errors.As(err, &f):
			out["ok"], out["failure"], out["reason"] = false, failureKind(f.Kind), f.Reason
		case actx.Err() != nil && ctx.Err() == nil:
			out["ok"], out["failure"], out["reason"] = false, failureKind(websearch.Unavailable), "请求超时"
		default:
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		c.JSON(http.StatusOK, out)
	}
}

// failureKind 是测试结果里故障性质的取值（前端据此给出说法）。
func failureKind(k websearch.FailureKind) string {
	switch k {
	case websearch.Misconfigured:
		return "misconfigured"
	case websearch.QueryRefused:
		return "query_refused"
	}
	return "unavailable"
}

// webSearchParams 校验表单并组出入参（密钥另由调用方处理）。不合法时已写 400，返回 ok=false。
func webSearchParams(c *gin.Context, b webSearchServiceBody, hasKey bool) (websearch.Params, bool) {
	protocol := websearch.Protocol(strings.TrimSpace(b.Protocol))
	endpoint, err := websearch.Validate(protocol, strings.TrimSpace(b.Endpoint), hasKey)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return websearch.Params{}, false
	}
	enabled := b.Enabled == nil || *b.Enabled
	return websearch.Params{Protocol: protocol, Endpoint: endpoint, Enabled: enabled}, true
}

// sealKey 加密明文密钥写进入参；key 为空时什么都不做。加密失败已写 500，返回 false。
func sealKey(c *gin.Context, enc KeyEncrypter, key string, p *websearch.Params) bool {
	if key == "" {
		return true
	}
	sealed, err := enc.Encrypt(key)
	if err != nil {
		respondErr(c, http.StatusInternalServerError, errors.New("加密密钥失败"))
		return false
	}
	p.EncryptedAPIKey, p.APIKeyLast4 = sealed, keyLast4(key)
	return true
}

// webSearchServiceJSON 是搜索服务响应的单一序列化点。绝不回显明文或密文。
func webSearchServiceJSON(r websearch.Record) gin.H {
	return gin.H{
		"id":          r.ID,
		"protocol":    r.Protocol,
		"label":       r.Protocol.Label(),
		"endpoint":    r.Endpoint,
		"key_present": r.HasKey(),
		"key_last4":   r.APIKeyLast4,
		"enabled":     r.Enabled,
		"position":    r.Position,
		"updated_at":  r.UpdatedAt,
	}
}
