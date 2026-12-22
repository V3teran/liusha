-- 0306 会话给助手选的模型。
--
-- 对话里可以给助手另选模型与思考深度：模型页的模型池是所有会话的缺省，这里是某一份会话的事，记在
-- 会话上——刷新、隔天再来、换一个窗口，仍是它。assistant_model 是模型配置里的一行（llm_provider.code），
-- NULL 是没另选、跟随助手的模型池；assistant_reasoning_effort 是另选的思考深度，NULL 是用那一行自己
-- 设的缺省。
--
-- 那一行被删除时会话整个回到跟随缺省：模型这一列由外键置空，另选的思考深度随删那一行的事务一并清掉
-- （选择是冲着这个模型做的）。停用或清掉密钥不动这里：选它的人会看到「这个模型现在用不了」，而不是
-- 悄悄换成别的模型。

ALTER TABLE public.conversation
    ADD COLUMN assistant_model text REFERENCES public.llm_provider(code) ON DELETE SET NULL,
    ADD COLUMN assistant_reasoning_effort text,
    ADD CONSTRAINT ck_conversation_assistant_reasoning_effort
        CHECK (assistant_reasoning_effort IS NULL OR assistant_reasoning_effort IN ('low', 'medium', 'high', 'max'));
