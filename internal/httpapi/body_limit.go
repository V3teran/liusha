package httpapi

import (
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
)

// defaultMaxBodyBytes 是 /api 下请求体的缺省上限。此前只有登录、讨论、附件与知识库导入各挂了
// 上限，其余几十个 JSON 端点裸读：一个带着会话的请求（会话被劫持、前端缺陷、误操作）就能让
// api 进程把任意大的请求体全量读进内存。JSON 端点里最大的合法请求是讨论消息（1 MiB），缺省
// 给到 2 MiB 留足余量；要接收更大的端点用 limitBody 按自己的上限另包一层。
const defaultMaxBodyBytes = 2 << 20

// ctxRawBody 存未经缺省上限限制的请求体：超过缺省上限的端点从它取回原请求体再按自己的上限包一层
// （直接在已受限的请求体上再包，生效的仍是较小的那个）。
const ctxRawBody = "httpapi.raw_body"

// limitRequestBody 给请求体设上限：读取超过 n 字节即报 *http.MaxBytesError，不会把超限的内容读进内存。
func limitRequestBody(n int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set(ctxRawBody, c.Request.Body)
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, n)
		c.Next()
	}
}

// limitBody 把请求体限到 n 字节以内，给需要超过缺省上限的端点用。
func limitBody(c *gin.Context, n int64) {
	body, ok := c.Get(ctxRawBody)
	raw, isReader := body.(io.ReadCloser)
	if !ok || !isReader {
		raw = c.Request.Body
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, raw, n)
}
