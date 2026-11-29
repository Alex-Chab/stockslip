-- Connectors, several barcodes per product, optional barcodes and decimal
-- quantities. Every migration runs at each start, so each step must be
-- repeatable.

-- 1. Quantities become NUMERIC(14,3). Only columns still INTEGER are changed.
DO $$
DECLARE c RECORD;
BEGIN
    FOR c IN
        SELECT table_name, column_name
        FROM information_schema.columns
        WHERE table_schema = current_schema()
          AND data_type = 'integer'
          AND (table_name, column_name) IN (
              ('products', 'stock_qty'), ('products', 'min_stock'),
              ('warehouse_stock', 'stock_qty'), ('document_lines', 'qty'),
              ('inventory_count_lines', 'system_qty'), ('inventory_count_lines', 'counted_qty'))
    LOOP
        EXECUTE format('ALTER TABLE %I ALTER COLUMN %I TYPE NUMERIC(14,3)', c.table_name, c.column_name);
    END LOOP;
END $$;

-- 2. A product may have no barcode; barcodes that exist stay unique.
ALTER TABLE products DROP CONSTRAINT IF EXISTS products_account_id_barcode_key;
CREATE UNIQUE INDEX IF NOT EXISTS idx_products_account_barcode
    ON products(account_id, barcode) WHERE barcode <> '';

-- 3. Additional barcodes, for example a box that holds several units.
CREATE TABLE IF NOT EXISTS product_barcodes (
    account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    product_id BIGINT NOT NULL REFERENCES products(id) ON DELETE CASCADE,
    barcode    TEXT NOT NULL CHECK (barcode <> ''),
    unit       TEXT NOT NULL DEFAULT 'pcs',
    qty_per    NUMERIC(14,3) NOT NULL DEFAULT 1 CHECK (qty_per > 0),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (account_id, barcode)
);
CREATE INDEX IF NOT EXISTS idx_product_barcodes_product ON product_barcodes(product_id);

-- 4. Connectors and the mapping between their records and ours.
CREATE TABLE IF NOT EXISTS connectors (
    id           BIGSERIAL PRIMARY KEY,
    account_id   BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    type         TEXT NOT NULL,
    name         TEXT NOT NULL,
    token_hash   TEXT NOT NULL UNIQUE,
    version      TEXT NOT NULL DEFAULT '',
    last_seen_at TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_connectors_account ON connectors(account_id);

CREATE TABLE IF NOT EXISTS external_links (
    connector_id BIGINT NOT NULL REFERENCES connectors(id) ON DELETE CASCADE,
    entity_type  TEXT NOT NULL,
    local_id     BIGINT NOT NULL,
    external_id  TEXT NOT NULL,
    synced_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (connector_id, entity_type, external_id),
    UNIQUE (connector_id, entity_type, local_id)
);
