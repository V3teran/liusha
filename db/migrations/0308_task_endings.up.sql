-- 每次 active → 终态迁移独立留档；任务重开后历史仍保留。
CREATE TABLE task_ending (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    task_id uuid NOT NULL REFERENCES task(id) ON DELETE CASCADE,
    status text NOT NULL,
    ending text NOT NULL,
    ending_note text NOT NULL DEFAULT '',
    ended_at timestamptz NOT NULL DEFAULT now(),
    outstanding jsonb,
    disputed jsonb,
    wrap_up_objection text,
    CONSTRAINT ck_task_ending_reason_status CHECK (
        (status = 'completed' AND ending IN ('converged', 'budget')) OR
        (status = 'aborted' AND ending IN ('timeout', 'stopped', 'failed', 'retries'))
    ),
    CONSTRAINT ck_task_ending_wrap_up_objection CHECK (ending = 'converged' OR wrap_up_objection IS NULL)
);
CREATE INDEX task_ending_task_ended_idx ON task_ending(task_id, ended_at DESC, id DESC);

-- 迁移前的终态没有可复原的收口快照，保留为空表示未知，而不是伪造为零。
INSERT INTO task_ending (task_id, status, ending, ending_note, ended_at)
SELECT id, status, ending, ending_note, ended_at
FROM task
WHERE status <> 'active' AND ended_at IS NOT NULL;
