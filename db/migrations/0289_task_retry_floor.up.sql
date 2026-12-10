-- 0289 中断次数从哪里数起。
--
-- 恢复监控按任务的中断次数（error run）决定还重不重投，达到上限就把任务落 aborted。此前数的是
-- 任务有史以来的全部 error run：因中断达上限被中止的任务，在对话里续接之后，第一次中断就又被中止
-- ——旧的次数还在账上，续接等于没有给它任何余量。现在续接（task.ReopenTx）把起点推到那一刻最大的
-- run 序号，只数之后的 error run。按序号划线、不按时间，与沙盒的 run 栅栏同理（墙上时钟会回拨，
-- 序号只增不减，见 0272）。存量为 0：照旧从头数。

ALTER TABLE public.task ADD COLUMN retry_floor_seq bigint NOT NULL DEFAULT 0;

COMMENT ON COLUMN public.task.retry_floor_seq IS '中断次数的起点：恢复监控只数 seq 大于它的 error run；任务续接时推到当时最大的 run 序号';
