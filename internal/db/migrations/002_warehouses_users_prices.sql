-- Multi-warehouse, Tenant User Roles (admin / standard), and Price Types (sales / cost)

-- 1. Warehouses per tenant account
CREATE TABLE IF NOT EXISTS warehouses (
    id BIGSERIAL PRIMARY KEY,
    account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    code TEXT NOT NULL,
    name TEXT NOT NULL,
    address TEXT NOT NULL DEFAULT '',
    is_default BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (account_id, code)
);

CREATE INDEX IF NOT EXISTS idx_warehouses_account ON warehouses(account_id);

-- Backfill a default warehouse for every existing account that has none
INSERT INTO warehouses (account_id, code, name, address, is_default)
SELECT a.id, 'WH-MAIN', 'Main Warehouse', '', TRUE
FROM accounts a
WHERE NOT EXISTS (
    SELECT 1 FROM warehouses w WHERE w.account_id = a.id
);

-- 2. Per-warehouse stock levels
CREATE TABLE IF NOT EXISTS warehouse_stock (
    warehouse_id BIGINT NOT NULL REFERENCES warehouses(id) ON DELETE CASCADE,
    product_id BIGINT NOT NULL REFERENCES products(id) ON DELETE CASCADE,
    stock_qty INTEGER NOT NULL DEFAULT 0,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (warehouse_id, product_id)
);

CREATE INDEX IF NOT EXISTS idx_warehouse_stock_product ON warehouse_stock(product_id);

-- Backfill existing product stock into each account's default warehouse
INSERT INTO warehouse_stock (warehouse_id, product_id, stock_qty, updated_at)
SELECT w.id, p.id, p.stock_qty, NOW()
FROM products p
JOIN LATERAL (
    SELECT id FROM warehouses
    WHERE account_id = p.account_id
    ORDER BY is_default DESC, id ASC
    LIMIT 1
) w ON TRUE
ON CONFLICT (warehouse_id, product_id) DO NOTHING;

-- 3. Tenant users: admin (linked to any/all warehouses) vs standard (linked to a single warehouse)
ALTER TABLE account_members
    ADD COLUMN IF NOT EXISTS all_warehouses BOOLEAN NOT NULL DEFAULT FALSE;

ALTER TABLE account_members
    ADD COLUMN IF NOT EXISTS warehouse_id BIGINT REFERENCES warehouses(id) ON DELETE SET NULL;

-- Normalize legacy roles: owner -> admin (all_warehouses=true), operator -> standard
UPDATE account_members
SET role = 'admin', all_warehouses = TRUE
WHERE role IN ('owner', 'admin') AND all_warehouses = FALSE AND warehouse_id IS NULL;

UPDATE account_members
SET role = 'standard'
WHERE role = 'operator';

-- Ensure every standard user has a single default warehouse assigned if null
UPDATE account_members m
SET warehouse_id = (
    SELECT w.id FROM warehouses w
    WHERE w.account_id = m.account_id
    ORDER BY w.is_default DESC, w.id ASC
    LIMIT 1
)
WHERE m.role = 'standard' AND m.warehouse_id IS NULL;

-- Join table for admins linked to specific multiple warehouses
CREATE TABLE IF NOT EXISTS account_member_warehouses (
    account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    warehouse_id BIGINT NOT NULL REFERENCES warehouses(id) ON DELETE CASCADE,
    PRIMARY KEY (account_id, user_id, warehouse_id),
    FOREIGN KEY (account_id, user_id) REFERENCES account_members(account_id, user_id) ON DELETE CASCADE
);

-- 4. Link documents and inventory counts to warehouses
ALTER TABLE documents
    ADD COLUMN IF NOT EXISTS warehouse_id BIGINT REFERENCES warehouses(id) ON DELETE RESTRICT;

ALTER TABLE documents
    ADD COLUMN IF NOT EXISTS price_type TEXT NOT NULL DEFAULT 'cost';

UPDATE documents d
SET warehouse_id = (
    SELECT w.id FROM warehouses w
    WHERE w.account_id = d.account_id
    ORDER BY w.is_default DESC, w.id ASC
    LIMIT 1
)
WHERE d.warehouse_id IS NULL;

ALTER TABLE inventory_counts
    ADD COLUMN IF NOT EXISTS warehouse_id BIGINT REFERENCES warehouses(id) ON DELETE RESTRICT;

UPDATE inventory_counts c
SET warehouse_id = (
    SELECT w.id FROM warehouses w
    WHERE w.account_id = c.account_id
    ORDER BY w.is_default DESC, w.id ASC
    LIMIT 1
)
WHERE c.warehouse_id IS NULL;

-- 5. Product prices table with 2 price types: sales and cost
CREATE TABLE IF NOT EXISTS product_prices (
    id BIGSERIAL PRIMARY KEY,
    account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    product_id BIGINT NOT NULL REFERENCES products(id) ON DELETE CASCADE,
    price_type TEXT NOT NULL CHECK (price_type IN ('sales', 'cost')),
    amount NUMERIC(12,2) NOT NULL DEFAULT 0.00,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (account_id, product_id, price_type)
);

CREATE INDEX IF NOT EXISTS idx_product_prices_lookup ON product_prices(account_id, price_type, product_id);

-- Backfill sales and cost prices from existing products
INSERT INTO product_prices (account_id, product_id, price_type, amount, updated_at)
SELECT account_id, id, 'cost', cost_price, updated_at FROM products
ON CONFLICT (account_id, product_id, price_type) DO NOTHING;

INSERT INTO product_prices (account_id, product_id, price_type, amount, updated_at)
SELECT account_id, id, 'sales', sell_price, updated_at FROM products
ON CONFLICT (account_id, product_id, price_type) DO NOTHING;
