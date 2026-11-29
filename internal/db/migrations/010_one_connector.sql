-- A workspace has one connector, because the connected system owns stock and
-- prices. If a workspace already has several, the rule is left off until the
-- extras are disconnected, so startup never fails.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM connectors GROUP BY account_id HAVING COUNT(*) > 1) THEN
        CREATE UNIQUE INDEX IF NOT EXISTS idx_connectors_one_per_account ON connectors(account_id);
    END IF;
END $$;
