ALTER TABLE approval_rule ALTER COLUMN enabled SET DEFAULT true;
COMMENT ON COLUMN approval_rule.enabled IS NULL;
