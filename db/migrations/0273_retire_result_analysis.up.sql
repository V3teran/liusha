-- 0273 结果的分析水位退役：方向改由常规规划提出，结果不再经单独的分析环节。
--
-- 分析水位（结果节点 metadata 的 analyzed）是那个环节的一次性批注，用来防止同一结果被
-- 分析两遍。环节退役后它既没有写入方也没有读取方：存量里的键一并清掉，列注释里不再列它。

UPDATE exploration_node
   SET metadata = metadata - 'analyzed'
 WHERE metadata ? 'analyzed';

COMMENT ON COLUMN public.exploration_node.metadata IS '节点元数据：来源 source_type、动作调度（complexity/claimed_by）、规划者给动作标的加急 urgent（见 ck_exploration_node_urgent）、当前状态的原因 state_reason、动作的否决方 rejected_by（monitor/user）、主张的优先级 priority（假设带，坐实后随结果；只属于 observation / result，见 ck_exploration_node_priority）、假设观察的验证状态 verification_status（pending/confirmed/refuted，见 ck_exploration_node_verification_status）与证伪原因 refute_reason、事实观察的线索 lead（下一步 / 要弄清的结论 / 推进价值，见 ck_exploration_node_lead）与规划层的关闭批注 lead_closed';
