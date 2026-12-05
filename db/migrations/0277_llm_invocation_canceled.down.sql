UPDATE llm_invocation SET error_kind = 'error' WHERE error_kind = 'canceled';
ALTER TABLE llm_invocation DROP CONSTRAINT llm_invocation_error_kind_check;
ALTER TABLE llm_invocation ADD CONSTRAINT llm_invocation_error_kind_check
    CHECK (error_kind IN ('', 'rate_limited', 'server', 'network', 'error'));
