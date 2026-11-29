package main

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"strings"
	"time"

	_ "github.com/microsoft/go-mssqldb"
)

// IVendReader performs strictly read-only queries against an iVend Retail 6.6 SQL Server database.
// Every query uses WITH (NOLOCK) so connector polling never blocks POS or Management Console writes.
type IVendReader struct {
	db *sql.DB
}

type IVendInfo struct {
	ProductVersion string
	DBVersion      string
	Warehouses     int
	Vendors        int
	Products       int
	Barcodes       int
	PriceLists     int
}

type IVendPriceList struct {
	Key  string
	ID   string
	Name string
}

type IVendWarehouseInfo struct {
	Key  string
	ID   string
	Name string
}

func OpenIVend(ctx context.Context, cfg Config) (*IVendReader, error) {
	u := &url.URL{
		Scheme: "sqlserver",
		User:   url.UserPassword(cfg.SQLUser, cfg.SQLPassword),
		Host:   fmt.Sprintf("%s:%d", cfg.SQLHost, cfg.SQLPort),
	}
	q := u.Query()
	q.Set("database", cfg.SQLDatabase)
	q.Set("encrypt", cfg.SQLEncrypt)
	q.Set("connection timeout", "15")
	q.Set("app name", "StockSlip-iVend66-Connector")
	u.RawQuery = q.Encode()

	db, err := sql.Open("sqlserver", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(2)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(15 * time.Minute)

	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return &IVendReader{db: db}, nil
}

func (r *IVendReader) Close() error {
	if r == nil || r.db == nil {
		return nil
	}
	return r.db.Close()
}

// Check verifies this is an iVend Retail 6.6 database and returns summary counts.
func (r *IVendReader) Check(ctx context.Context) (*IVendInfo, error) {
	var info IVendInfo
	err := r.db.QueryRowContext(ctx, `
		SELECT TOP 1 ISNULL(ProductVersion, ''), ISNULL(DBVersion, '')
		FROM dbo.CfgVersion WITH (NOLOCK)
	`).Scan(&info.ProductVersion, &info.DBVersion)
	if err != nil {
		return nil, fmt.Errorf("read CfgVersion: %w", err)
	}
	if !strings.HasPrefix(strings.TrimSpace(info.DBVersion), "6.6") {
		return &info, fmt.Errorf("unsupported iVend version %q (this connector supports iVend Retail 6.6 only)", info.DBVersion)
	}
	_ = r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dbo.InvWarehouse WITH (NOLOCK) WHERE IsDeleted = 0 AND IsActive = 1`).Scan(&info.Warehouses)
	_ = r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dbo.PurVendor WITH (NOLOCK) WHERE IsDeleted = 0 AND IsActive = 1`).Scan(&info.Vendors)
	_ = r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dbo.InvProduct WITH (NOLOCK) WHERE IsDeleted = 0`).Scan(&info.Products)
	_ = r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dbo.InvUPCTranslation WITH (NOLOCK) WHERE IsDeleted = 0`).Scan(&info.Barcodes)
	_ = r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dbo.PrcPriceList WITH (NOLOCK) WHERE IsDeleted = 0 AND IsActive = 1`).Scan(&info.PriceLists)
	return &info, nil
}

func (r *IVendReader) ListPriceLists(ctx context.Context) ([]IVendPriceList, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT PriceListKey, ISNULL(Id, ''), ISNULL(PriceListName, '')
		FROM dbo.PrcPriceList WITH (NOLOCK)
		WHERE IsDeleted = 0 AND IsActive = 1
		ORDER BY Id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []IVendPriceList
	for rows.Next() {
		var p IVendPriceList
		if err := rows.Scan(&p.Key, &p.ID, &p.Name); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (r *IVendReader) ListActiveWarehouses(ctx context.Context) ([]IVendWarehouseInfo, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT WarehouseKey, ISNULL(Id, ''), ISNULL(Description, '')
		FROM dbo.InvWarehouse WITH (NOLOCK)
		WHERE IsDeleted = 0 AND IsActive = 1
		ORDER BY Id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []IVendWarehouseInfo
	for rows.Next() {
		var w IVendWarehouseInfo
		if err := rows.Scan(&w.Key, &w.ID, &w.Name); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// --- Batch Read Methods (iVend 6.6, keyset-paginated & independent Modified watermarks) ---

type WarehouseBatch struct {
	Records   []WarehouseRecord
	LastKey   string
	MaxMod    time.Time
}

func (r *IVendReader) ReadWarehouses(ctx context.Context, limit int, afterKey string, modifiedSince *time.Time, allowedKeys []string) (WarehouseBatch, error) {
	var args []any
	where := []string{"w.IsDeleted = 0", "w.IsActive = 1"}
	if len(allowedKeys) > 0 {
		ph := make([]string, len(allowedKeys))
		for i, k := range allowedKeys {
			name := fmt.Sprintf("wk%d", i)
			ph[i] = "@" + name
			args = append(args, sql.Named(name, k))
		}
		where = append(where, "w.WarehouseKey IN ("+strings.Join(ph, ",")+")")
	}
	if modifiedSince != nil {
		where = append(where, "w.Modified >= @since")
		args = append(args, sql.Named("since", *modifiedSince))
	}
	if afterKey != "" {
		where = append(where, "w.WarehouseKey > @after")
		args = append(args, sql.Named("after", afterKey))
	}
	args = append(args, sql.Named("lim", limit))

	q := `
		SELECT TOP (@lim) w.WarehouseKey, ISNULL(w.Id, ''), ISNULL(w.Description, ''), w.Modified
		FROM dbo.InvWarehouse w WITH (NOLOCK)
		WHERE ` + strings.Join(where, " AND ") + `
		ORDER BY w.WarehouseKey ASC
	`
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return WarehouseBatch{}, err
	}
	defer rows.Close()

	var batch WarehouseBatch
	for rows.Next() {
		var key, code, name string
		var mod sql.NullTime
		if err := rows.Scan(&key, &code, &name, &mod); err != nil {
			return WarehouseBatch{}, err
		}
		if strings.TrimSpace(code) == "" {
			code = key
		}
		if strings.TrimSpace(name) == "" {
			name = code
		}
		batch.Records = append(batch.Records, WarehouseRecord{
			ExternalID: key,
			Code:       strings.TrimSpace(code),
			Name:       strings.TrimSpace(name),
		})
		batch.LastKey = key
		if mod.Valid && mod.Time.After(batch.MaxMod) {
			batch.MaxMod = mod.Time
		}
	}
	return batch, rows.Err()
}

type SupplierBatch struct {
	Records []SupplierRecord
	LastKey string
	MaxMod  time.Time
}

func (r *IVendReader) ReadSuppliers(ctx context.Context, limit int, afterKey string, modifiedSince *time.Time) (SupplierBatch, error) {
	var args []any
	where := []string{"v.IsDeleted = 0", "v.IsActive = 1"}
	if modifiedSince != nil {
		where = append(where, "v.Modified >= @since")
		args = append(args, sql.Named("since", *modifiedSince))
	}
	if afterKey != "" {
		where = append(where, "v.VendorKey > @after")
		args = append(args, sql.Named("after", afterKey))
	}
	args = append(args, sql.Named("lim", limit))

	q := `
		SELECT TOP (@lim) v.VendorKey, ISNULL(v.Id, ''), ISNULL(v.CompanyName, ''),
		       ISNULL(v.Email, ''), ISNULL(v.PhoneNumber, ''), v.Modified
		FROM dbo.PurVendor v WITH (NOLOCK)
		WHERE ` + strings.Join(where, " AND ") + `
		ORDER BY v.VendorKey ASC
	`
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return SupplierBatch{}, err
	}
	defer rows.Close()

	var batch SupplierBatch
	for rows.Next() {
		var key, code, name, email, phone string
		var mod sql.NullTime
		if err := rows.Scan(&key, &code, &name, &email, &phone, &mod); err != nil {
			return SupplierBatch{}, err
		}
		if strings.TrimSpace(code) == "" {
			code = key
		}
		if strings.TrimSpace(name) == "" {
			name = code
		}
		em := strings.TrimSpace(email)
		ph := strings.TrimSpace(phone)
		batch.Records = append(batch.Records, SupplierRecord{
			ExternalID: key,
			Code:       strings.TrimSpace(code),
			Name:       strings.TrimSpace(name),
			Email:      &em,
			Phone:      &ph,
		})
		batch.LastKey = key
		if mod.Valid && mod.Time.After(batch.MaxMod) {
			batch.MaxMod = mod.Time
		}
	}
	return batch, rows.Err()
}

type ProductBatch struct {
	Records    []ProductRecord
	BasePrices []PriceRecord // used when no SalesPriceListKey is configured
	LastKey    string
	MaxMod     time.Time
}

func (r *IVendReader) ReadProducts(ctx context.Context, limit int, afterKey string, modifiedSince *time.Time) (ProductBatch, error) {
	var args []any
	where := []string{"p.IsDeleted = 0"}
	if modifiedSince != nil {
		where = append(where, "(p.Modified >= @since OR pg.Modified >= @since)")
		args = append(args, sql.Named("since", *modifiedSince))
	}
	if afterKey != "" {
		where = append(where, "p.ProductKey > @after")
		args = append(args, sql.Named("after", afterKey))
	}
	args = append(args, sql.Named("lim", limit))

	q := `
		SELECT TOP (@lim)
			p.ProductKey,
			ISNULL(p.Id, ''),
			ISNULL(p.Description, ''),
			ISNULL(p.UPC, ''),
			ISNULL(pg.Description, 'General'),
			ISNULL(u.Id, 'pcs'),
			ISNULL(p.BasePrice, 0),
			p.Modified
		FROM dbo.InvProduct p WITH (NOLOCK)
		LEFT JOIN dbo.InvProductGroup pg WITH (NOLOCK) ON pg.ProductGroupKey = p.ProductGroupKey
		LEFT JOIN dbo.InvUOM u WITH (NOLOCK) ON u.UOMKey = p.InventoryUOMKey
		WHERE ` + strings.Join(where, " AND ") + `
		ORDER BY p.ProductKey ASC
	`
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return ProductBatch{}, err
	}
	defer rows.Close()

	var batch ProductBatch
	for rows.Next() {
		var key, sku, name, upc, cat, unit string
		var basePrice float64
		var mod sql.NullTime
		if err := rows.Scan(&key, &sku, &name, &upc, &cat, &unit, &basePrice, &mod); err != nil {
			return ProductBatch{}, err
		}
		sku = strings.TrimSpace(sku)
		if sku == "" {
			sku = key
		}
		name = strings.TrimSpace(name)
		if name == "" {
			name = sku
		}
		upc = strings.TrimSpace(upc)
		cat = strings.TrimSpace(cat)
		if cat == "" {
			cat = "General"
		}
		unit = strings.TrimSpace(unit)
		if unit == "" {
			unit = "pcs"
		}
		batch.Records = append(batch.Records, ProductRecord{
			ExternalID: key,
			SKU:        sku,
			Name:       name,
			Barcode:    &upc,
			Category:   &cat,
			Unit:       &unit,
		})
		bp := basePrice
		batch.BasePrices = append(batch.BasePrices, PriceRecord{
			ProductExternalID: key,
			PriceType:         "sales",
			Amount:            &bp,
		})
		batch.LastKey = key
		if mod.Valid && mod.Time.After(batch.MaxMod) {
			batch.MaxMod = mod.Time
		}
	}
	return batch, rows.Err()
}

type BarcodeBatch struct {
	Records []BarcodeRecord
	LastKey string
	MaxMod  time.Time
}

func (r *IVendReader) ReadBarcodes(ctx context.Context, limit int, afterKey string, modifiedSince *time.Time) (BarcodeBatch, error) {
	var args []any
	where := []string{"t.IsDeleted = 0", "ISNULL(t.UPC, '') <> ''"}
	if modifiedSince != nil {
		where = append(where, "t.Modified >= @since")
		args = append(args, sql.Named("since", *modifiedSince))
	}
	if afterKey != "" {
		where = append(where, "t.UPCTranslationKey > @after")
		args = append(args, sql.Named("after", afterKey))
	}
	args = append(args, sql.Named("lim", limit))

	q := `
		SELECT TOP (@lim)
			t.UPCTranslationKey,
			t.ProductKey,
			LTRIM(RTRIM(t.UPC)),
			ISNULL(u.Id, ''),
			ISNULL(t.UPCTranslationQuantity, 1),
			t.Modified
		FROM dbo.InvUPCTranslation t WITH (NOLOCK)
		JOIN dbo.InvProduct p WITH (NOLOCK) ON p.ProductKey = t.ProductKey AND p.IsDeleted = 0
		LEFT JOIN dbo.InvUOM u WITH (NOLOCK) ON u.UOMKey = t.UOMKey
		WHERE ` + strings.Join(where, " AND ") + `
		ORDER BY t.UPCTranslationKey ASC
	`
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return BarcodeBatch{}, err
	}
	defer rows.Close()

	var batch BarcodeBatch
	for rows.Next() {
		var key, prodKey, upc, unit string
		var qtyPer float64
		var mod sql.NullTime
		if err := rows.Scan(&key, &prodKey, &upc, &unit, &qtyPer, &mod); err != nil {
			return BarcodeBatch{}, err
		}
		if qtyPer <= 0 {
			qtyPer = 1
		}
		qp := qtyPer
		batch.Records = append(batch.Records, BarcodeRecord{
			ProductExternalID: prodKey,
			Barcode:           upc,
			Unit:              strings.TrimSpace(unit),
			QtyPer:            &qp,
		})
		batch.LastKey = key
		if mod.Valid && mod.Time.After(batch.MaxMod) {
			batch.MaxMod = mod.Time
		}
	}
	return batch, rows.Err()
}

type PriceBatch struct {
	Records []PriceRecord
	LastKey string
	MaxMod  time.Time
}

// ReadPriceListMatrix reads prices from PrcPriceMatrix filtered by PriceListKey (uses IX_PrcPriceMatrix).
func (r *IVendReader) ReadPriceListMatrix(ctx context.Context, priceListKey, priceType string, limit int, afterKey string, modifiedSince *time.Time) (PriceBatch, error) {
	var args []any
	args = append(args, sql.Named("plk", priceListKey))
	where := []string{
		"m.PriceListKey = @plk",
		"m.IsDeleted = 0",
		"(m.FromDate IS NULL OR m.FromDate <= GETDATE())",
		"(m.ToDate IS NULL OR m.ToDate >= GETDATE())",
	}
	if modifiedSince != nil {
		where = append(where, "m.Modified >= @since")
		args = append(args, sql.Named("since", *modifiedSince))
	}
	if afterKey != "" {
		where = append(where, "m.ProductKey > @after")
		args = append(args, sql.Named("after", afterKey))
	}
	args = append(args, sql.Named("lim", limit))

	// Deduplicate if multiple active date ranges exist for the same (PriceListKey, ProductKey): pick latest Modified
	q := `
		WITH ranked AS (
			SELECT m.ProductKey, m.Price, m.Modified,
			       ROW_NUMBER() OVER (PARTITION BY m.ProductKey ORDER BY m.Modified DESC, m.PriceMatrixKey DESC) AS rn
			FROM dbo.PrcPriceMatrix m WITH (NOLOCK)
			JOIN dbo.InvProduct p WITH (NOLOCK) ON p.ProductKey = m.ProductKey AND p.IsDeleted = 0
			WHERE ` + strings.Join(where, " AND ") + `
		)
		SELECT TOP (@lim) ProductKey, Price, Modified
		FROM ranked
		WHERE rn = 1
		ORDER BY ProductKey ASC
	`
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return PriceBatch{}, err
	}
	defer rows.Close()

	var batch PriceBatch
	for rows.Next() {
		var prodKey string
		var price float64
		var mod sql.NullTime
		if err := rows.Scan(&prodKey, &price, &mod); err != nil {
			return PriceBatch{}, err
		}
		amt := price
		batch.Records = append(batch.Records, PriceRecord{
			ProductExternalID: prodKey,
			PriceType:         priceType,
			Amount:            &amt,
		})
		batch.LastKey = prodKey
		if mod.Valid && mod.Time.After(batch.MaxMod) {
			batch.MaxMod = mod.Time
		}
	}
	return batch, rows.Err()
}

// ReadLatestProductCosts reads the latest effective cost per product from InvProductCost.
func (r *IVendReader) ReadLatestProductCosts(ctx context.Context, limit int, afterKey string, modifiedSince *time.Time) (PriceBatch, error) {
	var args []any
	where := []string{"c.IsDeleted = 0"}
	if modifiedSince != nil {
		where = append(where, "c.Modified >= @since")
		args = append(args, sql.Named("since", *modifiedSince))
	}
	if afterKey != "" {
		where = append(where, "c.ProductKey > @after")
		args = append(args, sql.Named("after", afterKey))
	}
	args = append(args, sql.Named("lim", limit))

	q := `
		WITH ranked AS (
			SELECT c.ProductKey, c.Cost, c.Modified,
			       ROW_NUMBER() OVER (PARTITION BY c.ProductKey ORDER BY c.EffectiveDate DESC, c.ProductCostKey DESC) AS rn
			FROM dbo.InvProductCost c WITH (NOLOCK)
			JOIN dbo.InvProduct p WITH (NOLOCK) ON p.ProductKey = c.ProductKey AND p.IsDeleted = 0
			WHERE ` + strings.Join(where, " AND ") + `
		)
		SELECT TOP (@lim) ProductKey, Cost, Modified
		FROM ranked
		WHERE rn = 1
		ORDER BY ProductKey ASC
	`
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return PriceBatch{}, err
	}
	defer rows.Close()

	var batch PriceBatch
	for rows.Next() {
		var prodKey string
		var cost float64
		var mod sql.NullTime
		if err := rows.Scan(&prodKey, &cost, &mod); err != nil {
			return PriceBatch{}, err
		}
		amt := cost
		batch.Records = append(batch.Records, PriceRecord{
			ProductExternalID: prodKey,
			PriceType:         "cost",
			Amount:            &amt,
		})
		batch.LastKey = prodKey
		if mod.Valid && mod.Time.After(batch.MaxMod) {
			batch.MaxMod = mod.Time
		}
	}
	return batch, rows.Err()
}

type StockBatch struct {
	Records []StockRecord
	LastKey string
	MaxMod  time.Time
}

// ReadStock reads per-warehouse stock from InvInventoryItem (uses IX_InvInventoryItem_1 when warehouseKeys provided).
// On initial backfill (skipZero=true), skips zero-stock rows since StockSlip defaults missing stock to 0.
// On incremental sync (modifiedSince != nil, skipZero=false), sends all changed rows including transitions to 0.
func (r *IVendReader) ReadStock(ctx context.Context, limit int, afterKey string, modifiedSince *time.Time, warehouseKeys []string, useAvailable, skipZero bool) (StockBatch, error) {
	qtyCol := "i.InStockQuantity"
	if useAvailable {
		qtyCol = "i.AvailableQuantity"
	}
	var args []any
	where := []string{"1=1"}
	if len(warehouseKeys) > 0 {
		ph := make([]string, len(warehouseKeys))
		for i, k := range warehouseKeys {
			name := fmt.Sprintf("wk%d", i)
			ph[i] = "@" + name
			args = append(args, sql.Named(name, k))
		}
		where = append(where, "i.WarehouseKey IN ("+strings.Join(ph, ",")+")")
	}
	if skipZero {
		where = append(where, qtyCol+" <> 0")
	}
	if modifiedSince != nil {
		where = append(where, "i.Modified >= @since")
		args = append(args, sql.Named("since", *modifiedSince))
	}
	if afterKey != "" {
		where = append(where, "i.InventoryItemKey > @after")
		args = append(args, sql.Named("after", afterKey))
	}
	args = append(args, sql.Named("lim", limit))

	q := `
		SELECT TOP (@lim)
			i.InventoryItemKey,
			i.ProductKey,
			i.WarehouseKey,
			ISNULL(` + qtyCol + `, 0),
			i.Modified
		FROM dbo.InvInventoryItem i WITH (NOLOCK)
		JOIN dbo.InvProduct p WITH (NOLOCK) ON p.ProductKey = i.ProductKey AND p.IsDeleted = 0
		WHERE ` + strings.Join(where, " AND ") + `
		ORDER BY i.InventoryItemKey ASC
	`
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return StockBatch{}, err
	}
	defer rows.Close()

	var batch StockBatch
	for rows.Next() {
		var key, prodKey, whKey string
		var qty float64
		var mod sql.NullTime
		if err := rows.Scan(&key, &prodKey, &whKey, &qty, &mod); err != nil {
			return StockBatch{}, err
		}
		qv := qty
		batch.Records = append(batch.Records, StockRecord{
			ProductExternalID:   prodKey,
			WarehouseExternalID: whKey,
			Qty:                 &qv,
		})
		batch.LastKey = key
		if mod.Valid && mod.Time.After(batch.MaxMod) {
			batch.MaxMod = mod.Time
		}
	}
	return batch, rows.Err()
}
