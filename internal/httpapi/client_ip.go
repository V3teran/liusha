package httpapi

import "github.com/gin-gonic/gin"

// trustProxies 让 ClientIP 只采信 trusted（IP 或 CIDR，配置 api.trusted_proxies）内的对端追加的
// X-Forwarded-For，其余对端按连接地址算；登录限流与审计里的来源地址都取 ClientIP。
//
// 名单无效时一个反代都不信：gin 缺省信任全部来源，设置失败若退回缺省，任何直连客户端都能伪造
// 来源地址。配置加载时已校验过名单，这里是最后一道兜底。
func trustProxies(r *gin.Engine, trusted []string) {
	if err := r.SetTrustedProxies(trusted); err != nil {
		apiLog.Error().Err(err).Strs("trusted_proxies", trusted).Msg("可信反代名单无效，不采信任何 X-Forwarded-For")
		_ = r.SetTrustedProxies(nil) // nil 不会出错：清空名单
	}
}
