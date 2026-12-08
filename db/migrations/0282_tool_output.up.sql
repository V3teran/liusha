-- 0282 工具调用的输出按内容只存一份。每次调用照旧留下完整输出（0280），但同样的内容此前每次都
-- 存一遍：web_fetch 每读一段（含按词找）都留整页，存下的份数随读的次数成倍增长——实测一页 13.8
-- 万字的通告在一个任务里读了 7 次就存了 7 份，网页至多 100 万字，从头读到尾是几十份整页。
--
-- 输出移进 tool_output，按内容的 SHA-256 寻址；调用记下它的输出是哪一份（output_digest）。每次
-- 调用都有它的完整输出这一点不变，读的一方看不出区别。字数随内容存一次：列清单不必为了数字数把
-- 每份输出解压读一遍。没有调用引用的内容由 runner 的留存清理删掉。
CREATE TABLE public.tool_output (
    digest bytea PRIMARY KEY CHECK (octet_length(digest) = 32),
    content text NOT NULL,
    chars integer NOT NULL
);

COMMENT ON TABLE public.tool_output IS '工具调用的输出，按内容只存一份：同样的输出被多次调用交回时，这些调用指向同一行；没有调用引用的由留存清理删除';
COMMENT ON COLUMN public.tool_output.digest IS '内容（UTF-8 字节）的 SHA-256';
COMMENT ON COLUMN public.tool_output.content IS '输出的全文（超过留存上限的调用存的是截断后的开头，截断记在调用上）';
COMMENT ON COLUMN public.tool_output.chars IS '全文的字符数';

INSERT INTO public.tool_output (digest, content, chars)
SELECT DISTINCT ON (d) d, output, char_length(output)
  FROM (SELECT sha256(convert_to(output, 'UTF8')) AS d, output FROM public.tool_invocation) s;

ALTER TABLE public.tool_invocation ADD COLUMN output_digest bytea;
UPDATE public.tool_invocation SET output_digest = sha256(convert_to(output, 'UTF8'));
ALTER TABLE public.tool_invocation
    ALTER COLUMN output_digest SET NOT NULL,
    ADD CONSTRAINT tool_invocation_output_digest_fkey FOREIGN KEY (output_digest) REFERENCES public.tool_output(digest),
    DROP COLUMN output;

-- 清理没人引用的内容时按它反查（anti-join），也是按内容找引用它的调用的入口。
CREATE INDEX tool_invocation_output_digest_idx ON public.tool_invocation USING btree (output_digest);

-- 删列不回收已经存下的数据，上面那一遍改写还留下了整表的旧版本：全文搬走之后它们照样占着空间，
-- 而这张表以后只存短字段，空出来的地方用不上。重写一遍整表（指定表名的 CLUSTER 可以在迁移的事务
-- 里执行，VACUUM FULL 不行），删掉的列与旧版本都不再占地方。
CLUSTER public.tool_invocation USING tool_invocation_pkey;

COMMENT ON TABLE public.tool_invocation IS '每次工具调用的记录：哪个工具、参数、耗时、这次调用的完整输出（存在 tool_output，同样的内容只存一份）、错误。智能体按编号读某一次调用的输出（invocation_read）——别人已经取回的内容不必重新去取';
COMMENT ON COLUMN public.tool_invocation.output_digest IS '这次调用的完整输出在 tool_output 里是哪一份：多数工具就是交给模型的那一份，工具取回得多、只给模型看一段时是取回的全部';
