-- 0299 回滚：删除采用回执表与知识的永久编号（回到按 UUID 引用知识）
DROP TABLE IF EXISTS public.corpus_adoption;
ALTER TABLE public.corpus DROP CONSTRAINT IF EXISTS corpus_seq_key;
ALTER TABLE public.corpus DROP COLUMN IF EXISTS seq;
