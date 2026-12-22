package api

import (
	"context"
	"errors"
	"fmt"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/auth"
)

// ensureInitialAdmin 在账号表为空时用 admin.initial_password 建 admin（仅首启生效，
// 之后永久跳过，改密走前端）。凭据随进程启动即存在——不存在「服务已起、账号未建」的
// 公网抢占窗口，api 没有任何未认证的建号端点。
func ensureInitialAdmin(ctx context.Context, accounts *auth.Store, pw string, logger zerolog.Logger) error {
	n, err := accounts.CountAccounts(ctx)
	if err != nil {
		return fmt.Errorf("读取账号数: %w", err)
	}
	if n > 0 {
		return nil
	}
	if len(pw) < 8 || len(pw) > 72 {
		return errors.New("首次启动需要 admin.initial_password（LIUSHA_ADMIN_INITIAL_PASSWORD，8-72 字节）初始化 admin 账号；仅首启生效，之后改密走前端")
	}
	hash, err := auth.HashPassword(pw)
	if err != nil {
		return fmt.Errorf("初始密码哈希: %w", err)
	}
	if _, err := accounts.CreateAccountIfAbsent(ctx, auth.InitialUsername, hash); err != nil {
		return fmt.Errorf("建立初始管理员: %w", err)
	}
	logger.Info().Str("username", auth.InitialUsername).Msg("初始管理员已建立，建议登录后立即修改密码")
	return nil
}
