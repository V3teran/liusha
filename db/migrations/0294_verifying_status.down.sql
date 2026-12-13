-- 0294 回滚：去掉 verifying 状态（把 verifying 的假设交还 pending）。
UPDATE public.exploration_node
   SET metadata = (metadata - 'verify_claimed_by')
                  || jsonb_build_object('verification_status', 'pending')
 WHERE kind = 'observation'
   AND metadata->>'verification_status' = 'verifying';

ALTER TABLE public.exploration_node DROP CONSTRAINT ck_exploration_node_verification_status;
ALTER TABLE public.exploration_node
    ADD CONSTRAINT ck_exploration_node_verification_status CHECK (
        NOT (metadata ? 'verification_status')
        OR (kind = 'observation'
            AND metadata->>'verification_status' IN (
                'pending', 'awaiting_approval',
                'confirmed', 'refuted', 'inconclusive'
            )));
