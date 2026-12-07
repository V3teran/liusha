-- 0278 出厂审批规则写入时停用：哪些操作要先问人是部署方的取舍，出厂只给出可选的规则，由部署方
-- 在「审批规则」页自行启用。同步写入出厂规则与恢复已删除的出厂规则都取这个列缺省（见
-- internal/builtinsync）；自建规则的启停由写入方显式给出，不受影响。
ALTER TABLE approval_rule ALTER COLUMN enabled SET DEFAULT false;
COMMENT ON COLUMN approval_rule.enabled IS '是否启用；缺省停用——出厂规则写入（与恢复）时停用，由部署方自行启用';
