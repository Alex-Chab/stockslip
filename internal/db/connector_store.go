package db

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"inventory-saas/internal/models"
)

// RecordError is a problem with one record that its sender can fix. Any other
// error from an upsert is a server fault.
type RecordError string

func (e RecordError) Error() string { return string(e) }

func recordErrorf(format string, args ...any) error {
	return RecordError(fmt.Sprintf(format, args...))
}

// --- Registration ---

const connectorColumns = `id, account_id, type, name, version, last_seen_at, created_at`

func scanConnector(row pgx.Row) (*models.Connector, error) {
	var c models.Connector
	err := row.Scan(&c.ID, &c.AccountID, &c.Type, &c.Name, &c.Version, &c.LastSeenAt, &c.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// CreateConnector registers the workspace's connector. It returns (nil, nil)
// when the workspace already has one.
func (s *Store) CreateConnector(ctx context.Context, accountID int64, kind, name, tokenHash string) (*models.Connector, error) {
	return scanConnector(s.Pool.QueryRow(ctx, `
		INSERT INTO connectors (account_id, type, name, token_hash)
		SELECT $1, $2, $3, $4
		WHERE NOT EXISTS (SELECT 1 FROM connectors WHERE account_id = $1)
		ON CONFLICT DO NOTHING
		RETURNING `+connectorColumns, accountID, kind, name, tokenHash))
}

func (s *Store) ListConnectors(ctx context.Context, accountID int64) ([]models.Connector, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+connectorColumns+` FROM connectors WHERE account_id = $1 ORDER BY id`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []models.Connector
	index := map[int64]int{}
	for rows.Next() {
		c, err := scanConnector(rows)
		if err != nil {
			return nil, err
		}
		c.Linked = map[string]int{}
		index[c.ID] = len(list)
		list = append(list, *c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	counts, err := s.Pool.Query(ctx, `
		SELECT l.connector_id, l.entity_type, COUNT(*)::int
		FROM external_links l JOIN connectors c ON c.id = l.connector_id
		WHERE c.account_id = $1 GROUP BY 1, 2`, accountID)
	if err != nil {
		return nil, err
	}
	defer counts.Close()
	for counts.Next() {
		var id int64
		var entity string
		var n int
		if err := counts.Scan(&id, &entity, &n); err != nil {
			return nil, err
		}
		if i, ok := index[id]; ok {
			list[i].Linked[entity] = n
		}
	}
	return list, counts.Err()
}

// RotateConnectorToken replaces a connector's token, keeping its record links.
func (s *Store) RotateConnectorToken(ctx context.Context, accountID, id int64, tokenHash string) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `UPDATE connectors SET token_hash = $3 WHERE id = $1 AND account_id = $2`, id, accountID, tokenHash)
	return tag.RowsAffected() == 1, err
}

// DeleteConnector removes a connector and its links. Synced records remain.
func (s *Store) DeleteConnector(ctx context.Context, accountID, id int64) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM connectors WHERE id = $1 AND account_id = $2`, id, accountID)
	return err
}

// AuthenticateConnector returns the connector owning the token and records that
// it was seen. It returns (nil, nil) for an unknown token.
func (s *Store) AuthenticateConnector(ctx context.Context, tokenHash string) (*models.Connector, error) {
	return scanConnector(s.Pool.QueryRow(ctx, `
		UPDATE connectors SET last_seen_at = NOW() WHERE token_hash = $1 RETURNING `+connectorColumns, tokenHash))
}

func (s *Store) SetConnectorVersion(ctx context.Context, id int64, version string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE connectors SET version = $2 WHERE id = $1`, id, version)
	return err
}

// ConnectorWorkspace returns what a connector may know about its workspace.
func (s *Store) ConnectorWorkspace(ctx context.Context, accountID int64) (*models.Account, error) {
	a := models.Account{ID: accountID}
	err := s.Pool.QueryRow(ctx, `SELECT slug, name, currency FROM accounts WHERE id = $1`, accountID).Scan(&a.Slug, &a.Name, &a.Currency)
	return &a, err
}

// --- Record upserts ---

// entityTables maps a link's entity type to the table holding the record.
var entityTables = map[string]string{"warehouse": "warehouses", "supplier": "suppliers", "product": "products"}

// connectorTx runs one record in its own transaction and translates constraint
// violations into messages for the sender.
func (s *Store) connectorTx(ctx context.Context, fn func(pgx.Tx) (bool, error)) (bool, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	created, err := fn(tx)
	if err == nil {
		err = tx.Commit(ctx)
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		switch {
		case pg.Code == "23505":
			return false, RecordError("a code, SKU or barcode in this record is already used by another record")
		case strings.HasPrefix(pg.Code, "22"), strings.HasPrefix(pg.Code, "23"):
			return false, RecordError("a value in this record is not valid")
		}
	}
	if err != nil {
		return false, err
	}
	return created, nil
}

// linkedID returns our ID for an external record, or 0. A link to a record that
// has since been deleted is removed.
func linkedID(ctx context.Context, tx pgx.Tx, c models.Connector, entity, externalID string) (int64, error) {
	var id int64
	var exists bool
	err := tx.QueryRow(ctx, `
		SELECT l.local_id, EXISTS (SELECT 1 FROM `+entityTables[entity]+` t WHERE t.id = l.local_id AND t.account_id = $4)
		FROM external_links l
		WHERE l.connector_id = $1 AND l.entity_type = $2 AND l.external_id = $3`,
		c.ID, entity, externalID, c.AccountID).Scan(&id, &exists)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil || exists {
		return id, err
	}
	_, err = tx.Exec(ctx, `DELETE FROM external_links WHERE connector_id = $1 AND entity_type = $2 AND external_id = $3`, c.ID, entity, externalID)
	return 0, err
}

func saveLink(ctx context.Context, tx pgx.Tx, c models.Connector, entity, externalID string, localID int64) error {
	var other string
	err := tx.QueryRow(ctx, `SELECT external_id FROM external_links WHERE connector_id = $1 AND entity_type = $2 AND local_id = $3`,
		c.ID, entity, localID).Scan(&other)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err == nil && other != externalID {
		return recordErrorf("this %s is already linked to external ID %q", entity, other)
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO external_links (connector_id, entity_type, external_id, local_id)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (connector_id, entity_type, external_id) DO UPDATE SET local_id = EXCLUDED.local_id, synced_at = NOW()`,
		c.ID, entity, externalID, localID)
	return err
}

// matchID finds a record by its natural key, for the first sync of a record
// that already exists here. It returns 0 when there is none.
func matchID(ctx context.Context, tx pgx.Tx, query string, accountID int64, key string) (int64, error) {
	if key == "" {
		return 0, nil
	}
	var id int64
	err := tx.QueryRow(ctx, query, accountID, key).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

func trimmed(p *string) *string {
	if p == nil {
		return nil
	}
	v := strings.TrimSpace(*p)
	return &v
}

func (s *Store) UpsertConnectorWarehouse(ctx context.Context, c models.Connector, r models.ConnectorWarehouse) (bool, error) {
	ext, code, name := strings.TrimSpace(r.ExternalID), strings.ToUpper(strings.TrimSpace(r.Code)), strings.TrimSpace(r.Name)
	if ext == "" {
		return false, RecordError("external_id is required")
	}
	return s.connectorTx(ctx, func(tx pgx.Tx) (bool, error) {
		id, err := linkedID(ctx, tx, c, "warehouse", ext)
		if err == nil && id == 0 {
			id, err = matchID(ctx, tx, `SELECT id FROM warehouses WHERE account_id = $1 AND UPPER(code) = $2 LIMIT 1`, c.AccountID, code)
		}
		if err != nil {
			return false, err
		}
		created := id == 0
		if created {
			if code == "" || name == "" {
				return false, RecordError("code and name are required for a new warehouse")
			}
			err = tx.QueryRow(ctx, `INSERT INTO warehouses (account_id, code, name, address) VALUES ($1, $2, $3, COALESCE($4, '')) RETURNING id`,
				c.AccountID, code, name, trimmed(r.Address)).Scan(&id)
		} else {
			_, err = tx.Exec(ctx, `UPDATE warehouses SET code = COALESCE(NULLIF($3, ''), code), name = COALESCE(NULLIF($4, ''), name),
				address = COALESCE($5, address) WHERE id = $1 AND account_id = $2`, id, c.AccountID, code, name, trimmed(r.Address))
		}
		if err != nil {
			return false, err
		}
		return created, saveLink(ctx, tx, c, "warehouse", ext, id)
	})
}

func (s *Store) UpsertConnectorSupplier(ctx context.Context, c models.Connector, r models.ConnectorSupplier) (bool, error) {
	ext, code, name := strings.TrimSpace(r.ExternalID), strings.ToUpper(strings.TrimSpace(r.Code)), strings.TrimSpace(r.Name)
	if ext == "" {
		return false, RecordError("external_id is required")
	}
	return s.connectorTx(ctx, func(tx pgx.Tx) (bool, error) {
		id, err := linkedID(ctx, tx, c, "supplier", ext)
		if err == nil && id == 0 {
			id, err = matchID(ctx, tx, `SELECT id FROM suppliers WHERE account_id = $1 AND UPPER(code) = $2 LIMIT 1`, c.AccountID, code)
		}
		if err != nil {
			return false, err
		}
		created := id == 0
		if created {
			if code == "" || name == "" {
				return false, RecordError("code and name are required for a new supplier")
			}
			err = tx.QueryRow(ctx, `INSERT INTO suppliers (account_id, code, name, email, phone, address)
				VALUES ($1, $2, $3, COALESCE($4, ''), COALESCE($5, ''), COALESCE($6, '')) RETURNING id`,
				c.AccountID, code, name, trimmed(r.Email), trimmed(r.Phone), trimmed(r.Address)).Scan(&id)
		} else {
			_, err = tx.Exec(ctx, `UPDATE suppliers SET code = COALESCE(NULLIF($3, ''), code), name = COALESCE(NULLIF($4, ''), name),
				email = COALESCE($5, email), phone = COALESCE($6, phone), address = COALESCE($7, address), updated_at = NOW()
				WHERE id = $1 AND account_id = $2`, id, c.AccountID, code, name, trimmed(r.Email), trimmed(r.Phone), trimmed(r.Address))
		}
		if err != nil {
			return false, err
		}
		return created, saveLink(ctx, tx, c, "supplier", ext, id)
	})
}

// barcodeOwner returns the product, other than exceptID, that uses code as its
// main or an additional barcode. It returns 0 when the code is free.
func barcodeOwner(ctx context.Context, tx pgx.Tx, accountID, exceptID int64, code string) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `
		SELECT id FROM products WHERE account_id = $1 AND LOWER(barcode) = LOWER($2) AND id <> $3
		UNION ALL
		SELECT product_id FROM product_barcodes WHERE account_id = $1 AND LOWER(barcode) = LOWER($2) AND product_id <> $3
		LIMIT 1`, accountID, code, exceptID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

func (s *Store) UpsertConnectorProduct(ctx context.Context, c models.Connector, r models.ConnectorProduct) (bool, error) {
	ext, sku, name := strings.TrimSpace(r.ExternalID), strings.TrimSpace(r.SKU), strings.TrimSpace(r.Name)
	if ext == "" {
		return false, RecordError("external_id is required")
	}
	if r.MinStock != nil && *r.MinStock < 0 {
		return false, RecordError("min_stock cannot be negative")
	}
	barcode := trimmed(r.Barcode)
	return s.connectorTx(ctx, func(tx pgx.Tx) (bool, error) {
		id, err := linkedID(ctx, tx, c, "product", ext)
		if err == nil && id == 0 {
			key := sku
			if key == "" {
				key = ext
			}
			id, err = matchID(ctx, tx, `SELECT id FROM products WHERE account_id = $1 AND LOWER(product_id) = LOWER($2) ORDER BY id LIMIT 1`, c.AccountID, key)
		}
		if err != nil {
			return false, err
		}
		if barcode != nil && *barcode != "" {
			owner, err := barcodeOwner(ctx, tx, c.AccountID, id, *barcode)
			if err != nil {
				return false, err
			}
			if owner != 0 {
				return false, recordErrorf("barcode %q belongs to another product", *barcode)
			}
		}
		created := id == 0
		if created {
			if name == "" {
				return false, RecordError("name is required for a new product")
			}
			if sku == "" {
				sku = ext
			}
			err = tx.QueryRow(ctx, `
				INSERT INTO products (account_id, product_id, barcode, name, category, size, color, unit, min_stock)
				VALUES ($1, $2, COALESCE($3, ''), $4, COALESCE(NULLIF($5, ''), 'General'), COALESCE($6, ''), COALESCE($7, ''), COALESCE(NULLIF($8, ''), 'pcs'), COALESCE($9, 0))
				RETURNING id`, c.AccountID, sku, barcode, name, trimmed(r.Category), trimmed(r.Size), trimmed(r.Color), trimmed(r.Unit), r.MinStock).Scan(&id)
			if err == nil {
				_, err = tx.Exec(ctx, `INSERT INTO product_prices (account_id, product_id, price_type, amount)
					VALUES ($1, $2, 'cost', 0), ($1, $2, 'sales', 0)`, c.AccountID, id)
			}
		} else {
			_, err = tx.Exec(ctx, `
				UPDATE products SET product_id = COALESCE(NULLIF($3, ''), product_id), barcode = COALESCE($4, barcode),
					name = COALESCE(NULLIF($5, ''), name), category = COALESCE(NULLIF($6, ''), category), size = COALESCE($7, size),
					color = COALESCE($8, color), unit = COALESCE(NULLIF($9, ''), unit), min_stock = COALESCE($10, min_stock), updated_at = NOW()
				WHERE id = $1 AND account_id = $2`,
				id, c.AccountID, sku, barcode, name, trimmed(r.Category), trimmed(r.Size), trimmed(r.Color), trimmed(r.Unit), r.MinStock)
		}
		if err != nil {
			return false, err
		}
		// An additional barcode promoted to main barcode is no longer additional.
		if barcode != nil && *barcode != "" {
			if _, err := tx.Exec(ctx, `DELETE FROM product_barcodes WHERE account_id = $1 AND LOWER(barcode) = LOWER($2)`, c.AccountID, *barcode); err != nil {
				return false, err
			}
		}
		return created, saveLink(ctx, tx, c, "product", ext, id)
	})
}

// requireLinked resolves a reference to a record the connector sent earlier.
func requireLinked(ctx context.Context, tx pgx.Tx, c models.Connector, entity, externalID string) (int64, error) {
	ext := strings.TrimSpace(externalID)
	if ext == "" {
		return 0, recordErrorf("%s_external_id is required", entity)
	}
	id, err := linkedID(ctx, tx, c, entity, ext)
	if err == nil && id == 0 {
		return 0, recordErrorf("unknown %s_external_id %q: send the %s first", entity, ext, entity)
	}
	return id, err
}

func touchProduct(ctx context.Context, tx pgx.Tx, accountID, id int64) error {
	_, err := tx.Exec(ctx, `UPDATE products SET updated_at = NOW() WHERE id = $1 AND account_id = $2`, id, accountID)
	return err
}

func (s *Store) UpsertConnectorBarcode(ctx context.Context, c models.Connector, r models.ConnectorBarcode) (bool, error) {
	code, unit := strings.TrimSpace(r.Barcode), strings.TrimSpace(r.Unit)
	if code == "" {
		return false, RecordError("barcode is required")
	}
	per := models.WholeQty(1)
	if r.QtyPer != nil {
		per = *r.QtyPer
	}
	if per <= 0 {
		return false, RecordError("qty_per must be greater than zero")
	}
	if unit == "" {
		unit = "pcs"
	}
	return s.connectorTx(ctx, func(tx pgx.Tx) (bool, error) {
		id, err := requireLinked(ctx, tx, c, "product", r.ProductExternalID)
		if err != nil {
			return false, err
		}
		var isMain bool
		if err := tx.QueryRow(ctx, `SELECT LOWER(barcode) = LOWER($2) FROM products WHERE id = $1`, id, code).Scan(&isMain); err != nil {
			return false, err
		}
		if isMain {
			if per != models.WholeQty(1) {
				return false, RecordError("this is the product's main barcode, which always counts as one unit")
			}
			return false, nil
		}
		var mainOwner bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM products WHERE account_id = $1 AND LOWER(barcode) = LOWER($2))`, c.AccountID, code).Scan(&mainOwner); err != nil {
			return false, err
		}
		if mainOwner {
			return false, recordErrorf("barcode %q is the main barcode of another product", code)
		}
		// The ERP may move a barcode between products: refresh the old one too.
		var previous int64
		err = tx.QueryRow(ctx, `DELETE FROM product_barcodes WHERE account_id = $1 AND LOWER(barcode) = LOWER($2) RETURNING product_id`, c.AccountID, code).Scan(&previous)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return false, err
		}
		if previous != 0 && previous != id {
			if err := touchProduct(ctx, tx, c.AccountID, previous); err != nil {
				return false, err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO product_barcodes (account_id, product_id, barcode, unit, qty_per) VALUES ($1, $2, $3, $4, $5)`,
			c.AccountID, id, code, unit, per); err != nil {
			return false, err
		}
		return previous == 0, touchProduct(ctx, tx, c.AccountID, id)
	})
}

func (s *Store) UpsertConnectorPrice(ctx context.Context, c models.Connector, r models.ConnectorPrice) (bool, error) {
	priceType := strings.TrimSpace(r.PriceType)
	if priceType != models.PriceTypeSales && priceType != models.PriceTypeCost {
		return false, RecordError("price_type must be 'sales' or 'cost'")
	}
	if r.Amount == nil || !(*r.Amount >= 0 && *r.Amount < 1e10) {
		return false, RecordError("amount is required and must be zero or more")
	}
	column := "cost_price"
	if priceType == models.PriceTypeSales {
		column = "sell_price"
	}
	return s.connectorTx(ctx, func(tx pgx.Tx) (bool, error) {
		id, err := requireLinked(ctx, tx, c, "product", r.ProductExternalID)
		if err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, `UPDATE products SET `+column+` = $3, updated_at = NOW() WHERE id = $1 AND account_id = $2`, id, c.AccountID, *r.Amount); err != nil {
			return false, err
		}
		_, err = tx.Exec(ctx, `INSERT INTO product_prices (account_id, product_id, price_type, amount, updated_at)
			VALUES ($1, $2, $3, $4, NOW())
			ON CONFLICT (account_id, product_id, price_type) DO UPDATE SET amount = EXCLUDED.amount, updated_at = NOW()`,
			c.AccountID, id, priceType, *r.Amount)
		return false, err
	})
}

func (s *Store) UpsertConnectorStock(ctx context.Context, c models.Connector, r models.ConnectorStock) (bool, error) {
	if r.Qty == nil {
		return false, RecordError("qty is required")
	}
	return s.connectorTx(ctx, func(tx pgx.Tx) (bool, error) {
		productID, err := requireLinked(ctx, tx, c, "product", r.ProductExternalID)
		if err != nil {
			return false, err
		}
		warehouseID, err := requireLinked(ctx, tx, c, "warehouse", r.WarehouseExternalID)
		if err != nil {
			return false, err
		}
		var created bool
		if err := tx.QueryRow(ctx, `
			INSERT INTO warehouse_stock (warehouse_id, product_id, stock_qty, updated_at) VALUES ($1, $2, $3, NOW())
			ON CONFLICT (warehouse_id, product_id) DO UPDATE SET stock_qty = EXCLUDED.stock_qty, updated_at = NOW()
			RETURNING (xmax = 0)`, warehouseID, productID, *r.Qty).Scan(&created); err != nil {
			return false, err
		}
		_, err = tx.Exec(ctx, `UPDATE products SET
			stock_qty = COALESCE((SELECT SUM(stock_qty) FROM warehouse_stock WHERE product_id = $1), 0), updated_at = NOW()
			WHERE id = $1 AND account_id = $2`, productID, c.AccountID)
		return created, err
	})
}
