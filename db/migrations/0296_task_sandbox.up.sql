-- 0296 任务钉在沙盒池里的一台沙盒上（task.sandbox，配置 sandboxes 里的名字）。
--
-- 任务建立时由下发方挑负载最轻的一台（进行中的任务最少）写入，此后不变：命令、浏览器、发往目标的
-- 流量与任务文件都只在这一台上；那台不在配置里了任务不迁移、以明确原因失败。升级之前只有一台沙盒，
-- 存量任务全部记为 main（出厂配置里唯一那台的名字）。

ALTER TABLE public.task ADD COLUMN sandbox text;
UPDATE public.task SET sandbox = 'main';
ALTER TABLE public.task ALTER COLUMN sandbox SET NOT NULL;
ALTER TABLE public.task
    ADD CONSTRAINT ck_task_sandbox CHECK (sandbox ~ '^[a-z0-9][a-z0-9-]{0,31}$');

-- 挑负载最轻的一台时按沙盒数进行中的任务
CREATE INDEX idx_task_sandbox_active ON public.task (sandbox) WHERE status = 'active';

COMMENT ON COLUMN public.task.sandbox IS '任务所属的沙盒（配置 sandboxes 里的名字）：建立时挑定，此后不变，沙盒不在了不迁移';
