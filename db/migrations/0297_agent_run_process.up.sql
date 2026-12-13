-- 0297 run 记下跑它的那份进程（agent_run.process）。
--
-- 多副本部署里「这个任务跑在哪一份上」此前只能靠翻日志猜：日志每行带 pid@主机名，但 pid 每次重启
-- 都变，串不起来。记下日志标识（logx.Instance()，单份是 runner、多副本是 runner-<名字>）之后，
-- 一轮 run 直接指向它的日志文件（logs/<process>.log），故障现场从任务页一步可达。
--
-- 存量 run 留空：它们的执行者无从考证，硬填一个值只会让人误以为可查。

ALTER TABLE public.agent_run ADD COLUMN process text NOT NULL DEFAULT '';

COMMENT ON COLUMN public.agent_run.process IS '跑这一轮 run 的进程的日志标识（日志文件名去掉 .log）：单份是 runner，多副本是 runner-<名字>；pending 与存量 run 为空';
