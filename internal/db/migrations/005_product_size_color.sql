-- Add size and color variant attributes to products for shopping-floor variant checks

ALTER TABLE products
    ADD COLUMN IF NOT EXISTS size TEXT NOT NULL DEFAULT '';

ALTER TABLE products
    ADD COLUMN IF NOT EXISTS color TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_products_account_name_lower
    ON products(account_id, LOWER(name));
