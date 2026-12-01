-- 0270 知识条目记下向量是哪个模型算的。
--
-- 不同向量模型的向量不在一个空间里，旧模型的向量对新模型是错的。此前换模型时由保存配置的一方
-- 另外清空全部向量：清空与保存配置不在一个事务里，换模型之前开始的补齐在清空之后才写回，旧模型
-- 的向量就留下来、此后再没人纠正。改为每条向量带上算它的模型名：召回只用当前模型的向量，当前
-- 模型之外的都算待补齐——换模型就是配置里那一行，没有第二步可以错开。
--
-- 存量向量都是按迁移时生效的向量模型算的（配置空 = 出厂默认）。

ALTER TABLE public.corpus ADD COLUMN embedding_model text;

UPDATE public.corpus
SET embedding_model = coalesce(
    (SELECT nullif(embedding_model, '') FROM public.retrieval_model LIMIT 1),
    'jina-embeddings-v5-text-small')
WHERE embedding IS NOT NULL;

ALTER TABLE public.corpus ADD CONSTRAINT corpus_embedding_model_check
    CHECK ((embedding IS NULL) = (embedding_model IS NULL));

COMMENT ON COLUMN public.corpus.embedding_model IS '算出 embedding 的向量模型名（与 embedding 同空同有）；不是当前向量模型的向量不参与召回、按待补齐处理';
