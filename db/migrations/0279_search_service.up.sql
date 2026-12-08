-- 0279 搜索服务不再只为网页检索接入：代码检索（code_search）也按协议接入同一张表，检索对象由协议
-- 决定（internal/search 的 Protocols），表改名 search_service。
--
-- 新增协议：搜狗、360 搜索、DuckDuckGo 的结果页（不要密钥），GitHub 代码搜索（要令牌）。每个服务
-- 可单独设代理（连不上的服务经代理访问，如国内访问 DuckDuckGo）。出厂接入三个不要密钥的网页搜索
-- 并启用，排在已接入的服务之后：没配任何密钥也能检索网页，已有的接入顺序不变。
ALTER TABLE public.web_search_service RENAME TO search_service;
ALTER TABLE public.search_service RENAME CONSTRAINT web_search_service_pkey TO search_service_pkey;
ALTER TABLE public.search_service DROP CONSTRAINT ck_web_search_service_protocol;
ALTER TABLE public.search_service ADD CONSTRAINT ck_search_service_protocol CHECK (protocol IN (
    'tavily_search', 'bocha_web_search', 'searxng_search',
    'sogou_web_search', '360_web_search', 'duckduckgo_html_search',
    'github_code_search'));
ALTER TABLE public.search_service ADD COLUMN proxy text DEFAULT ''::text NOT NULL;

COMMENT ON TABLE public.search_service IS '公开检索接入的搜索服务：检索对象（网页 / 代码）由协议决定，同一种对象的服务按 position 顺序尝试，前一个暂时不可用或接入有误时换下一个（某种对象没有启用的服务 = 对应的工具不可用）';
COMMENT ON COLUMN public.search_service.protocol IS '搜索服务的协议（厂商 + 接口名），取值与 internal/search 的 Protocols 一致';
COMMENT ON COLUMN public.search_service.proxy IS '经它访问这个服务的代理（http / https / socks5，不带账号密码）；空 = 直连';

INSERT INTO public.search_service (protocol, endpoint, position)
SELECT p.protocol, p.endpoint, COALESCE((SELECT MAX(position) FROM public.search_service), 0) + p.ord
  FROM (VALUES ('sogou_web_search', 'https://www.sogou.com/web', 1),
               ('360_web_search', 'https://www.so.com/s', 2),
               ('duckduckgo_html_search', 'https://html.duckduckgo.com/html/', 3)) AS p(protocol, endpoint, ord);
