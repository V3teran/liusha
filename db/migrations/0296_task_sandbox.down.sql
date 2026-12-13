-- 0296 回滚：去掉任务所属的沙盒
DROP INDEX IF EXISTS public.idx_task_sandbox_active;
ALTER TABLE public.task DROP CONSTRAINT IF EXISTS ck_task_sandbox;
ALTER TABLE public.task DROP COLUMN IF EXISTS sandbox;
