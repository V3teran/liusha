ALTER TABLE public.agent_traffic
    DROP COLUMN response_body_truncated_at,
    DROP COLUMN request_body_truncated_at;

ALTER TABLE public.proxy_traffic
    DROP COLUMN response_body_truncated_at,
    DROP COLUMN request_body_truncated_at;
