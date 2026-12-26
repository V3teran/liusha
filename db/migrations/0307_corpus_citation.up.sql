-- 一条采用回执仍只算一个动作；被合并到一起的原始引用分别保留，仅供人工回看。
CREATE TABLE public.corpus_citation (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entry_id uuid NOT NULL,
    action_id uuid NOT NULL,
    original_seq bigint CHECK (original_seq > 0),
    adopted_at timestamptz NOT NULL,
    snapshot jsonb,
    FOREIGN KEY (entry_id, action_id) REFERENCES public.corpus_adoption(entry_id, action_id) ON DELETE CASCADE,
    UNIQUE (action_id, original_seq),
    CHECK (snapshot IS NULL OR (original_seq IS NOT NULL AND jsonb_typeof(snapshot) = 'object'))
);

CREATE INDEX corpus_citation_entry_action_idx ON public.corpus_citation (entry_id, action_id);

-- 旧回执可能已经转移过归属，不能把当前条目的编号或正文当作当时的引用。
INSERT INTO public.corpus_citation (entry_id, action_id, adopted_at)
SELECT entry_id, action_id, created_at FROM public.corpus_adoption;
