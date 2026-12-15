package httpapi

import (
	"context"

	"github.com/gin-gonic/gin"

	"github.com/V3teran/liusha/internal/agent"
	"github.com/V3teran/liusha/internal/audit"
)

// 出厂可自定义的内容（智能体、场景、技能、系统设置）与其它按字段编辑的资源落操作审计时共用的写法。

// targetAll 是对一组资源整体做的操作在审计里的目标编号：没有单独的一个资源可指（导入知识库、
// 调整搜索服务的顺序）。
const targetAll = "all"

// auditChanges 落一条「改了哪些字段」的操作审计，详情是各字段写入前后的值（audit.Diff）：before、
// after 是同一个资源写入前、写入后的生效值。生效值没变的写入不算发生过的操作，不落。
func auditChanges(c *gin.Context, aud OpAudit, action, kind, id string, before, after any) {
	if changes := audit.Diff(before, after); len(changes) > 0 {
		appendOpAudit(c, aud, action, kind, id, gin.H{"changes": changes})
	}
}

// contentMeta 是场景、技能这类可编辑内容在审计详情里的身份：名称、说明与正文的预览（正文可以很长，
// 审计里只留认得出是哪一份的开头）、是不是内置、启没启用。新建、删除、恢复内置记这一份——删除
// 之后行就不在了，这是它唯一的痕迹。
func contentMeta(name, description, body string, builtin, enabled bool) gin.H {
	return gin.H{
		"name": name, "description": audit.Preview(description), "body": audit.Preview(body),
		"builtin": builtin, "enabled": enabled,
	}
}

// agentOf 取一个智能体当前的生效配置（装配前后的对比用）。名单里没有它时返回零值：是不是真的
// 不存在由随后的写入报出（404），这里不另判。
func agentOf(ctx context.Context, agents func(context.Context) ([]agent.Agent, error), code string) (agent.Agent, error) {
	all, err := agents(ctx)
	if err != nil {
		return agent.Agent{}, err
	}
	for _, a := range all {
		if a.Code == code {
			return a, nil
		}
	}
	return agent.Agent{}, nil
}

// auditAssignment 落一条「把一个工具或技能装配给某智能体，或从它卸载」的操作审计。装配态没变的
// （本来就装着，或本来就没装）不算发生过的操作，不落。
func auditAssignment(c *gin.Context, aud OpAudit, action, kind, id, agentCode string, before, after agent.Agent, assigned bool) {
	if len(audit.Diff(before, after)) == 0 {
		return
	}
	appendOpAudit(c, aud, action, kind, id, gin.H{"agent": agentCode, "assigned": assigned})
}
