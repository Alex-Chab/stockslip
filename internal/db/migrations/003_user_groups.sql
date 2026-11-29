-- User Groups for Standard Users with PWA Scanner module & Scan Price field permissions

CREATE TABLE IF NOT EXISTS user_groups (
    id BIGSERIAL PRIMARY KEY,
    account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    is_default BOOLEAN NOT NULL DEFAULT FALSE,
    can_price_check BOOLEAN NOT NULL DEFAULT TRUE,
    can_purchase_order BOOLEAN NOT NULL DEFAULT TRUE,
    can_goods_in BOOLEAN NOT NULL DEFAULT TRUE,
    can_stock_take BOOLEAN NOT NULL DEFAULT TRUE,
    show_sales_price BOOLEAN NOT NULL DEFAULT TRUE,
    show_cost_price BOOLEAN NOT NULL DEFAULT TRUE,
    show_warehouse_stock BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (account_id, name)
);

CREATE INDEX IF NOT EXISTS idx_user_groups_account ON user_groups(account_id);

-- Backfill a default user group with all available permissions for every existing account
INSERT INTO user_groups (
    account_id, name, is_default,
    can_price_check, can_purchase_order, can_goods_in, can_stock_take,
    show_sales_price, show_cost_price, show_warehouse_stock
)
SELECT a.id, 'Default Operators', TRUE, TRUE, TRUE, TRUE, TRUE, TRUE, TRUE, TRUE
FROM accounts a
WHERE NOT EXISTS (
    SELECT 1 FROM user_groups g WHERE g.account_id = a.id
);

-- Link standard users to a single user group
ALTER TABLE account_members
    ADD COLUMN IF NOT EXISTS user_group_id BIGINT REFERENCES user_groups(id) ON DELETE SET NULL;

-- Assign existing standard users with no group to their account's default group
UPDATE account_members m
SET user_group_id = (
    SELECT g.id FROM user_groups g
    WHERE g.account_id = m.account_id
    ORDER BY g.is_default DESC, g.id ASC
    LIMIT 1
)
WHERE m.role = 'standard' AND m.user_group_id IS NULL;
