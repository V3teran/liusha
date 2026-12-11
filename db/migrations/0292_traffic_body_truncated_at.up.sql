-- 0292 流量的消息体被采集上限截断时，记下截断处。
--
-- 代理采集与沙盒回灌的流量都只存消息体的前若干字节（代理按 proxy.max_request_body_bytes /
-- max_response_body_bytes，沙盒回灌的按 32 KiB）。此前截断不留痕迹：报文里的 Content-Length 还按
-- 截断后的长度重写，智能体与人看到的是一份「完整」的报文，而它其实只是开头。现在截断处记在两列
-- 里（只采了前这么多字节；0 = 采全了），详情接口、traffic_view 与流量页据此写明。存量为 0：
-- 此前的截断已无从知道。

ALTER TABLE public.proxy_traffic
    ADD COLUMN request_body_truncated_at integer DEFAULT 0 NOT NULL,
    ADD COLUMN response_body_truncated_at integer DEFAULT 0 NOT NULL;

ALTER TABLE public.agent_traffic
    ADD COLUMN request_body_truncated_at integer DEFAULT 0 NOT NULL,
    ADD COLUMN response_body_truncated_at integer DEFAULT 0 NOT NULL;

COMMENT ON COLUMN public.proxy_traffic.request_body_truncated_at IS '请求体被采集上限截断处：报文里的请求体只是前这么多字节；0 = 采全了';
COMMENT ON COLUMN public.proxy_traffic.response_body_truncated_at IS '响应体被采集上限截断处：报文里的响应体只是前这么多字节（已解压）；0 = 采全了';
COMMENT ON COLUMN public.agent_traffic.request_body_truncated_at IS '请求体被截断处：request_body 只是前这么多字节；0 = 存全了';
COMMENT ON COLUMN public.agent_traffic.response_body_truncated_at IS '响应体被截断处：response_body 只是前这么多字节；0 = 存全了';
