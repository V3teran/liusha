// Package httpapi: 搜索服务 handler（前端「工具」页 web_search、code_search 详情里的「搜索服务」，
// /search-services 系列）。
//
// 搜索服务按协议接入，检索对象（网页 / 代码）由协议决定；同一种对象的服务按顺序接入，一次检索
// 从第一个开始，暂时不可用或接入有误就换下一个。每个服务定四样：协议（支持的协议与接入要点随
// 列表一起给出，页面据此渲染表单）、服务地址（有公共地址的协议留空即用缺省）、代理（连不上的
// 服务经它访问）、密钥（加密落库，与模型密钥同一套机制；前端直填的明文只在本次请求内持有，响应
// 里只给有没有设置与尾号）。runner 每轮运行开始时按当下的配置装配，保存即在下一轮运行生效。
//
// 操作审计：新建、修改、删除与调整先后顺序成功后各落一条（Deps.OpAudit），详情里只有协议、地址、
// 代理、启用状态与密钥的情形，密钥本身与它的尾号不进审计。
//
// 已存的密钥只属于它原来那家服务：修改时换了协议、主机或端口而没有重填密钥，不沿用（400）；
// 测试一个已保存的服务时同理，表单的地址须与已存的同源（llmconfig.StoredKeyError）——否则带着
// 密钥的请求会发往另一家。

package httpapi

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/llmconfig"
	"github.com/V3teran/liusha/internal/search"
)

// SearchServicesAPI 读写搜索服务的配置；*search.Store 满足。
type SearchServicesAPI interface {
	List(ctx context.Context) ([]search.Record, error)
	Get(ctx context.Context, id string) (search.Record, error)
	Create(ctx context.Context, p search.Params) (search.Record, error)
	Update(ctx context.Context, id string, p search.Params) (search.Record, error)
	Delete(ctx context.Context, id string) (search.Record, error)
	Reorder(ctx context.Context, ids []string) error
	AnyEnabled(ctx context.Context, t search.Target) (bool, error)
}

// KeyDecrypter 解开已存的密钥密文（*cryptx.Cipher 满足）：测试一个已保存的搜索服务时用。
type KeyDecrypter interface {
	Decrypt(sealed []byte) (string, error)
}

// diagnoseQueries 是测试搜索服务时发的查询：只看服务能不能完成一次检索，内容无所谓——按检索对象
// 写成它接受的样子（代码检索要写代码里会出现的内容）。
var diagnoseQueries = map[search.Target]string{
	search.TargetWeb:  "open source software",
	search.TargetCode: "fmt.Println language:go",
}

// searchServiceBody 是新建 / 修改一个搜索服务的请求体。修改时 api_key 留空 = 保留已存的密钥，
// clear_api_key 为真时清除（自建实例不再需要鉴权时）。enabled 不给 = 启用。
type searchServiceBody struct {
	Protocol    string `json:"protocol"`
	Endpoint    string `json:"endpoint"`
	Proxy       string `json:"proxy"`
	APIKey      string `json:"api_key"`
	ClearAPIKey bool   `json:"clear_api_key"`
	Enabled     *bool  `json:"enabled"`
}

func registerSearchServiceRoutes(r gin.IRouter, d Deps) {
	if d.SearchServices == nil {
		return
	}
	r.GET("/search-services", listSearchServicesHandler(d.SearchServices))
	r.DELETE("/search-services/:id", uuidID, deleteSearchServiceHandler(d.SearchServices, d.OpAudit))
	r.PUT("/search-services/order", reorderSearchServicesHandler(d.SearchServices, d.OpAudit))
	// 保存路径必须能加密明文密钥才开
	if d.KeyEncrypter != nil {
		r.POST("/search-services", createSearchServiceHandler(d.SearchServices, d.KeyEncrypter, d.OpAudit))
		r.PUT("/search-services/:id", uuidID, updateSearchServiceHandler(d.SearchServices, d.KeyEncrypter, d.OpAudit))
	}
	if d.KeyDecrypter != nil {
		r.POST("/search-services/diagnose", diagnoseSearchServiceHandler(d.SearchServices, d.KeyDecrypter))
	}
}

// listSearchServicesHandler 处理 GET /search-services：按检索顺序列出全部搜索服务，附支持的协议与
// 接入要点（每个协议带着它检索的对象，页面按对象分组）。
func listSearchServicesHandler(api SearchServicesAPI) gin.HandlerFunc {
	return func(c *gin.Context) {
		recs, err := api.List(c.Request.Context())
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		out := make([]gin.H, 0, len(recs))
		for _, r := range recs {
			out = append(out, searchServiceJSON(r))
		}
		c.JSON(http.StatusOK, gin.H{"services": out, "protocols": search.Protocols()})
	}
}

// createSearchServiceHandler 处理 POST /search-services：新建一个搜索服务，排在最后。
func createSearchServiceHandler(api SearchServicesAPI, enc KeyEncrypter, aud OpAudit) gin.HandlerFunc {
	return func(c *gin.Context) {
		var b searchServiceBody
		if err := c.ShouldBindJSON(&b); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体非法: " + err.Error()})
			return
		}
		key := strings.TrimSpace(b.APIKey)
		p, ok := searchServiceParams(c, b, key != "")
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
		appendOpAudit(c, aud, audit.ActionSearchServiceSet, "search_service", rec.ID,
			searchServiceAuditMeta(rec, keyStateOf(key != "", false, rec.HasKey())))
		c.JSON(http.StatusCreated, gin.H{"service": searchServiceJSON(rec)})
	}
}

// updateSearchServiceHandler 处理 PUT /search-services/:id：修改一个搜索服务（顺序不在这里改）。
func updateSearchServiceHandler(api SearchServicesAPI, enc KeyEncrypter, aud OpAudit) gin.HandlerFunc {
	return func(c *gin.Context) {
		var b searchServiceBody
		if err := c.ShouldBindJSON(&b); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体非法: " + err.Error()})
			return
		}
		ctx, id := c.Request.Context(), c.Param("id")
		prev, err := api.Get(ctx, id)
		if errors.Is(err, search.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
			return
		}
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		key := strings.TrimSpace(b.APIKey)
		protocol := search.Protocol(strings.TrimSpace(b.Protocol))
		// 已存的密钥只属于它原来那家服务：换了协议，或同协议换了主机、端口，而没有重填，就不能
		// 把它带过去
		keepable := !b.ClearAPIKey && prev.HasKey() && prev.Protocol == protocol
		if key == "" && keepable {
			if err := llmconfig.StoredKeyError(prev.Endpoint, serviceEndpoint(protocol, b.Endpoint)); err != nil {
				respondErr(c, http.StatusBadRequest, err)
				return
			}
		}
		p, ok := searchServiceParams(c, b, key != "" || keepable)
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
		if errors.Is(err, search.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
			return
		}
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		appendOpAudit(c, aud, audit.ActionSearchServiceSet, "search_service", rec.ID,
			searchServiceAuditMeta(rec, keyStateOf(key != "", prev.HasKey(), rec.HasKey())))
		c.JSON(http.StatusOK, gin.H{"service": searchServiceJSON(rec)})
	}
}

// deleteSearchServiceHandler 处理 DELETE /search-services/:id。
func deleteSearchServiceHandler(api SearchServicesAPI, aud OpAudit) gin.HandlerFunc {
	return func(c *gin.Context) {
		deleted, err := api.Delete(c.Request.Context(), c.Param("id"))
		if errors.Is(err, search.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
			return
		}
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		appendOpAudit(c, aud, audit.ActionSearchServiceDelete, "search_service", deleted.ID, searchServiceAuditMeta(deleted, ""))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	}
}

// reorderSearchServicesHandler 处理 PUT /search-services/order {ids}：ids 是全部搜索服务的新顺序
// （各检索对象的都在；页面只调整一组时其余原样列出）。没有恰好列出全部服务（列表在别处被改过）
// → 409，页面刷新后再排。顺序变了才落操作审计，详情是新的顺序。
func reorderSearchServicesHandler(api SearchServicesAPI, aud OpAudit) gin.HandlerFunc {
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
		ctx := c.Request.Context()
		current, err := api.List(ctx)
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		// 有没有变按排之前的顺序判断；审计等排成了再落
		reordered := !sameOrder(current, b.IDs)
		err = api.Reorder(ctx, b.IDs)
		if errors.Is(err, search.ErrOrderMismatch) {
			c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
			return
		}
		if err != nil {
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		if reordered {
			appendOpAudit(c, aud, audit.ActionSearchServiceReorder, "search_service", targetAll, gin.H{"order": searchOrderMeta(current, b.IDs)})
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	}
}

// sameOrder 报告服务按位置排起来之后是不是恰好这个顺序。
func sameOrder(current []search.Record, ids []string) bool {
	if len(current) != len(ids) {
		return false
	}
	byPos := slices.Clone(current)
	slices.SortFunc(byPos, func(a, b search.Record) int { return cmp.Compare(a.Position, b.Position) })
	for i, r := range byPos {
		if r.ID != ids[i] {
			return false
		}
	}
	return true
}

// searchOrderMeta 是新的顺序在审计详情里的写法：逐个列出协议与地址（按新顺序；编号在审计页的
// 行内认不出是哪个服务）。
func searchOrderMeta(current []search.Record, ids []string) []gin.H {
	byID := make(map[string]search.Record, len(current))
	for _, r := range current {
		byID[r.ID] = r
	}
	order := make([]gin.H, 0, len(ids))
	for _, id := range ids {
		r := byID[id]
		item := gin.H{"protocol": string(r.Protocol)}
		putURL(item, "endpoint", r.Endpoint)
		order = append(order, item)
	}
	return order
}

// diagnoseSearchServiceHandler 处理 POST /search-services/diagnose：按表单当前值实测一次检索（不落库）。
// 密钥：api_key 非空测它；为空且给了 id 时测那个服务已存的密钥。实测结果（成功、暂时不可用、
// 接入有误）都以 200 返回；表单本身不合法才 400。
func diagnoseSearchServiceHandler(api SearchServicesAPI, dec KeyDecrypter) gin.HandlerFunc {
	return func(c *gin.Context) {
		var b struct {
			searchServiceBody
			ID string `json:"id"`
		}
		if err := c.ShouldBindJSON(&b); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求体非法: " + err.Error()})
			return
		}
		ctx := c.Request.Context()
		key := strings.TrimSpace(b.APIKey)
		protocol := search.Protocol(strings.TrimSpace(b.Protocol))
		if key == "" && b.ID != "" && !b.ClearAPIKey {
			if _, err := uuid.Parse(b.ID); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "id 不是搜索服务编号"})
				return
			}
			prev, err := api.Get(ctx, b.ID)
			if errors.Is(err, search.ErrNotFound) {
				c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
				return
			}
			if err != nil {
				respondErr(c, http.StatusInternalServerError, err)
				return
			}
			if prev.HasKey() && prev.Protocol == protocol { // 已存的密钥只发给它原来那家服务
				// 「那家服务」按同源认（协议、主机、端口都相同）：换了协议本来就换了一家（上面已挡），
				// 同协议换了主机或端口也一样
				if err := llmconfig.StoredKeyError(prev.Endpoint, serviceEndpoint(protocol, b.Endpoint)); err != nil {
					respondErr(c, http.StatusBadRequest, err)
					return
				}
				if key, err = dec.Decrypt(prev.EncryptedAPIKey); err != nil {
					respondErr(c, http.StatusInternalServerError, errors.New("已存的密钥解不开，请重新填写"))
					return
				}
			}
		}
		cfg, err := search.Validate(search.Config{Protocol: protocol, Endpoint: b.Endpoint, Proxy: b.Proxy, HasKey: key != ""})
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		svc := search.Service{Protocol: protocol, Endpoint: cfg.Endpoint, Proxy: cfg.Proxy, APIKey: key}
		actx, cancel := context.WithTimeout(ctx, search.AttemptTimeout)
		defer cancel()
		start := time.Now()
		batch, err := svc.Search(actx, diagnoseQueries[protocol.Target()])
		out := gin.H{"duration_ms": time.Since(start).Milliseconds()}
		var f *search.Failure
		switch {
		case err == nil:
			titles := make([]string, 0, min(len(batch.Results), 5))
			for _, r := range batch.Results[:min(len(batch.Results), 5)] {
				titles = append(titles, r.Title)
			}
			out["ok"], out["result_count"], out["titles"] = true, len(batch.Results), titles
		case errors.As(err, &f):
			out["ok"], out["failure"], out["reason"] = false, failureKind(f.Kind), f.Reason
		case actx.Err() != nil && ctx.Err() == nil:
			out["ok"], out["failure"], out["reason"] = false, failureKind(search.Unavailable), "请求超时"
		default:
			respondErr(c, http.StatusInternalServerError, err)
			return
		}
		c.JSON(http.StatusOK, out)
	}
}

// failureKind 是测试结果里故障性质的取值（前端据此给出说法）。
func failureKind(k search.FailureKind) string {
	switch k {
	case search.Misconfigured:
		return "misconfigured"
	case search.QueryRefused:
		return "query_refused"
	}
	return "unavailable"
}

// serviceEndpoint 是一个搜索服务这次要用的地址：表单没填即协议的公共地址（与校验落定的同一个值）。
// 判断已存的密钥能不能带到这个地址时用它比。
func serviceEndpoint(protocol search.Protocol, endpoint string) string {
	if endpoint = strings.TrimSpace(endpoint); endpoint != "" {
		return endpoint
	}
	if spec, ok := protocol.Spec(); ok {
		return spec.DefaultEndpoint
	}
	return ""
}

// searchServiceParams 校验表单并组出入参（密钥另由调用方处理）。不合法时已写 400，返回 ok=false。
func searchServiceParams(c *gin.Context, b searchServiceBody, hasKey bool) (search.Params, bool) {
	cfg, err := search.Validate(search.Config{
		Protocol: search.Protocol(strings.TrimSpace(b.Protocol)), Endpoint: b.Endpoint, Proxy: b.Proxy, HasKey: hasKey,
	})
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return search.Params{}, false
	}
	enabled := b.Enabled == nil || *b.Enabled
	return search.Params{Protocol: cfg.Protocol, Endpoint: cfg.Endpoint, Proxy: cfg.Proxy, Enabled: enabled}, true
}

// sealKey 加密明文密钥写进入参；key 为空时什么都不做。加密失败已写 500，返回 false。
func sealKey(c *gin.Context, enc KeyEncrypter, key string, p *search.Params) bool {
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

// searchServiceAuditMeta 是搜索服务的写操作进审计详情的内容：协议、服务地址、代理、启没启用、
// 密钥的情形。keyState 为空表示这次操作不涉及密钥的去留（删除：那一行连同密钥一起没了）。
func searchServiceAuditMeta(r search.Record, keyState string) gin.H {
	meta := gin.H{"protocol": string(r.Protocol), "enabled": r.Enabled}
	putURL(meta, "endpoint", r.Endpoint)
	putURL(meta, "proxy", r.Proxy)
	if keyState != "" {
		meta["key_state"] = keyState
	}
	return meta
}

// searchServiceJSON 是搜索服务响应的单一序列化点。绝不回显明文或密文。
func searchServiceJSON(r search.Record) gin.H {
	return gin.H{
		"id":          r.ID,
		"protocol":    r.Protocol,
		"label":       r.Protocol.Label(),
		"target":      r.Protocol.Target(),
		"endpoint":    r.Endpoint,
		"proxy":       r.Proxy,
		"key_present": r.HasKey(),
		"key_last4":   r.APIKeyLast4,
		"enabled":     r.Enabled,
		"position":    r.Position,
		"updated_at":  r.UpdatedAt,
	}
}
