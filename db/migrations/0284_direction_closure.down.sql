-- 0284 的回退：关闭的理由搬回 state_reason，批注去掉。被系统改写过、迁移时重开的方向不再收回
-- （那份改写本就不是谁的结论）。
UPDATE exploration_node
   SET metadata = (metadata - 'direction_closed')
                  || jsonb_build_object('state_reason', metadata->'direction_closed'->>'reason')
 WHERE kind = 'objective' AND metadata ? 'direction_closed';
