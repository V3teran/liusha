-- 0272 run 的序号：同一任务各 run 的先后。
--
-- 被恢复监控回收的旧 run 察觉之前还会向沙盒发命令与释放请求，沙盒要据此认出它已被后继 run
-- 接手（任务的 run 栅栏，见 internal/sandbox/server/fence.go）。先后不能取 created_at：它是数据库
-- 的墙上时钟，校时回拨时后建的 run 可能更早；序列只增不减，后建的 run 一定更大。
--
-- 存量按建行先后（同一时刻再按 id）回填，再把列接到 identity 上，之后的值接着存量往上走。

ALTER TABLE public.agent_run ADD COLUMN seq bigint;

UPDATE public.agent_run r
SET seq = o.n
FROM (SELECT id, row_number() OVER (ORDER BY created_at, id) AS n FROM public.agent_run) o
WHERE r.id = o.id;

ALTER TABLE public.agent_run ALTER COLUMN seq SET NOT NULL;
ALTER TABLE public.agent_run ALTER COLUMN seq ADD GENERATED ALWAYS AS IDENTITY;
SELECT setval(pg_get_serial_sequence('public.agent_run', 'seq'), coalesce(max(seq), 0) + 1, false)
FROM public.agent_run;

COMMENT ON COLUMN public.agent_run.seq IS 'run 的序号（identity，只增不减）：同一任务里后建的 run 更大，沙盒的 run 栅栏据此判定先后';
