-- 0274 网页检索的搜索服务改为在「工具」页接入：可按顺序接入多个，排在前面的暂时不可用或接入
-- 有误时，同一次检索自动换下一个。原先经配置文件 web_search 段接入一个服务的路径删除。
-- 密钥与模型密钥同一套机制：AES-256-GCM 加密落库，加密密钥是 llm.encryption_key。
CREATE TABLE public.web_search_service (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    protocol text NOT NULL,
    endpoint text NOT NULL,
    encrypted_api_key bytea DEFAULT ''::bytea NOT NULL,
    api_key_last4 text DEFAULT ''::text NOT NULL,
    position integer NOT NULL,
    enabled boolean DEFAULT true NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT web_search_service_pkey PRIMARY KEY (id),
    CONSTRAINT ck_web_search_service_protocol CHECK (protocol IN ('tavily_search', 'bocha_web_search', 'searxng_search'))
);

COMMENT ON TABLE public.web_search_service IS '网页检索接入的搜索服务：按 position 顺序尝试，前一个暂时不可用或接入有误时换下一个（无行 = 未接入，web_search 不可用）';
COMMENT ON COLUMN public.web_search_service.protocol IS '搜索服务的协议（厂商 + 接口名），取值与 internal/websearch 的 Protocols 一致';
COMMENT ON COLUMN public.web_search_service.encrypted_api_key IS '密钥密文（AES-256-GCM）；空 = 未设置（自建实例可不设）';
COMMENT ON COLUMN public.web_search_service.position IS '检索顺序：小的先试';
