package llmconfig

import (
	"errors"
	"testing"
)

// 一个角色的池是一份完整的次序：顺位从 1 起连续，同一顺位可以并行好几名成员。
func TestValidatePoolMembers(t *testing.T) {
	for name, tc := range map[string]struct {
		members []PoolMemberParams
		wantErr string
	}{
		"空表（清空）":    {members: nil},
		"一名成员":      {members: []PoolMemberParams{{ProviderCode: "a", Tier: 1}}},
		"同一顺位并行":    {members: []PoolMemberParams{{ProviderCode: "a", Tier: 1}, {ProviderCode: "b", Tier: 1}, {ProviderCode: "c", Tier: 2}}},
		"顺位不在请求次序里": {members: []PoolMemberParams{{ProviderCode: "a", Tier: 3}, {ProviderCode: "b", Tier: 1}, {ProviderCode: "c", Tier: 2}}},
		"顺位从 2 起":   {members: []PoolMemberParams{{ProviderCode: "a", Tier: 2}}, wantErr: "顺位须从 1 起连续，得到 [2]"},
		"中间留空档":     {members: []PoolMemberParams{{ProviderCode: "a", Tier: 1}, {ProviderCode: "b", Tier: 3}}, wantErr: "顺位须从 1 起连续，得到 [1 3]"},
		"顺位是 0":     {members: []PoolMemberParams{{ProviderCode: "a", Tier: 0}}, wantErr: "顺位须从 1 起连续，得到 [0]"},
		"成员重复":      {members: []PoolMemberParams{{ProviderCode: "a", Tier: 1}, {ProviderCode: "a", Tier: 2}}, wantErr: `provider "a" 在同一个池里出现了两次`},
	} {
		err := validatePoolMembers(tc.members)
		if tc.wantErr == "" {
			if err != nil {
				t.Errorf("%s: 应通过，got %v", name, err)
			}
			continue
		}
		if !errors.Is(err, ErrInvalid) || err.Error() != tc.wantErr {
			t.Errorf("%s: got %v，要 ErrInvalid 且文案是 %q", name, err, tc.wantErr)
		}
	}
}
