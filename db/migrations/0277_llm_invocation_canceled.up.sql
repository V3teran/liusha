-- 0277 LLM 调用的类别新增 canceled：调用方主动放弃了这次调用（任务停止、收敛、停驻时在途的
-- 调用）。它不是故障——此前记成 error，概览的失败数与审计页的「只看失败」都把它算进去，每次
-- 正常收尾都多出几条假失败。记录照常留档（中途取消的生成照样计费），只是不再计入失败。
-- 存量里因取消落成 error 的（错误正文以 context canceled 收尾）一并改正。
ALTER TABLE llm_invocation DROP CONSTRAINT llm_invocation_error_kind_check;
ALTER TABLE llm_invocation ADD CONSTRAINT llm_invocation_error_kind_check
    CHECK (error_kind IN ('', 'rate_limited', 'server', 'network', 'error', 'canceled'));

UPDATE llm_invocation SET error_kind = 'canceled'
 WHERE error_kind = 'error' AND error_message LIKE '%context canceled';
