DELETE FROM public.search_service
 WHERE protocol IN ('sogou_web_search', '360_web_search', 'duckduckgo_html_search', 'github_code_search');
ALTER TABLE public.search_service DROP COLUMN proxy;
ALTER TABLE public.search_service DROP CONSTRAINT ck_search_service_protocol;
ALTER TABLE public.search_service ADD CONSTRAINT ck_web_search_service_protocol
    CHECK (protocol IN ('tavily_search', 'bocha_web_search', 'searxng_search'));
ALTER TABLE public.search_service RENAME CONSTRAINT search_service_pkey TO web_search_service_pkey;
ALTER TABLE public.search_service RENAME TO web_search_service;
COMMENT ON TABLE public.web_search_service IS '网页检索接入的搜索服务：按 position 顺序尝试，前一个暂时不可用或接入有误时换下一个（无行 = 未接入，web_search 不可用）';
