package websearch

import "context"

// Source 按当下的接入配置装配检索链：每轮运行开始时取一次（页面上改了配置，下一轮运行即用新的），
// 冷却登记跨运行共享。
type Source struct {
	store  *Store
	dec    KeyDecrypter
	health *Health
}

// NewSource 构造 Source。
func NewSource(store *Store, dec KeyDecrypter) *Source {
	return &Source{store: store, dec: dec, health: NewHealth()}
}

// Chain 取启用中的搜索服务装配检索链；一个都没有时返回 nil（web_search 不可用）。部分服务的密钥
// 解不开时其余照常装配，原因一并交回。
func (s *Source) Chain(ctx context.Context) (*Chain, error) {
	services, err := s.store.Services(ctx, s.dec)
	if len(services) == 0 {
		return nil, err
	}
	return NewChain(services, s.health), err
}
