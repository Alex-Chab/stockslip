---
name: ivend-database
description: Verified iVend Retail 6.6 (and 6.2 compatibility) SQL Server database schema, table relationships, independent change-tracking rules (products vs prices vs costs vs stock vs barcodes), indexes, and read-only sync patterns for the StockSlip iVend connector. Use when building, modifying, or debugging connectors/ivend/ or querying iVend SQL Server databases.
---

# iVend Retail 6.6 Database Structure & Sync Reference

Verified directly against live iVend Retail 6.6 (`CfgVersion.DBVersion = 6.6.0.0`, e.g. `CXSRetail_SNN1`, `CXSRetail_NB_66`) and iVend 6.2 (`CXSRetail_Enterp_SAA`) SQL Server databases.

---

## 1. Version & Key Type Compatibility (6.6 vs 6.2)

- **Version check:** `SELECT TOP 1 ProductVersion, MCVersion, POSVersion, DBVersion FROM CfgVersion`
- **Primary / Foreign Key data types differ by version:**
  - **iVend 6.6:** All `*Key` columns (`ProductKey`, `WarehouseKey`, `VendorKey`, `PriceListKey`, `InventoryItemKey`, `UPCTranslationKey`, `ProductCostKey`, `PriceMatrixKey`) are **`nvarchar`** (UUID strings or numeric-string keys).
  - **iVend 6.2:** The same `*Key` columns are **`bigint`**.
- **Rule:** Always normalize keys in SQL with `CAST(col AS NVARCHAR(64))` so every query works identically on both iVend 6.6 and 6.2.
- **Minor column differences (6.6 vs 6.2):**
  - `InvWarehouse.IsActive` exists in **6.6**, not 6.2 (`IsDeleted` exists in both).
  - `InvUPCTranslation.IsDeleted` exists in **6.6**, not 6.2.
  - Detect once at startup via `INFORMATION_SCHEMA.COLUMNS` (or `COL_LENGTH('dbo.InvUPCTranslation', 'IsDeleted') IS NOT NULL`) when supporting 6.2 test databases.

---

## 2. Core Tables & Mapping to StockSlip Connector API

Always read in this dependency order: **Warehouses → Vendors → Products → Barcodes → Prices (Sales & Cost) → Stock**.

### 2.1 Warehouses — `InvWarehouse`
- **Key:** `WarehouseKey` (`PK_InvWarehouse`)
- **Columns:** `Id` (code), `Description` (name), `PriceListKey`, `WarehouseType`, `IsDeleted`, `Modified` (`datetime`), *(6.6: `IsActive`)*
- **StockSlip mapping:** `external_id = CAST(WarehouseKey AS NVARCHAR(64))`, `code = Id`, `name = Description`.

### 2.2 Suppliers / Vendors — `PurVendor`
- **Key:** `VendorKey` (`PK_PurVendor`)
- **Columns:** `Id` (code), `CompanyName` (name), `Email`, `PhoneNumber`, `IsActive`, `IsDeleted`, `PriceListKey`, `Modified` (`datetime`)
- **StockSlip mapping:** `external_id = CAST(VendorKey AS NVARCHAR(64))`, `code = Id`, `name = CompanyName`, `email = Email`, `phone = PhoneNumber`.

### 2.3 Products — `InvProduct` (+ `InvProductGroup`, `InvUOM`)
- **Key:** `ProductKey` (`PK_InvProduct`), indexed on `(Id, IsDeleted)` and `(IsDeleted, UPC)`
- **Columns:**
  - `Id` (SKU), `Description` (name), `Description2`, `Description3`
  - `UPC` (main barcode — may be empty/NULL)
  - `BasePrice` (fallback sales price when no price list entry exists)
  - `ProductGroupKey` → `InvProductGroup.Description` (category)
  - `InventoryUOMKey` / `SaleUOMKey` → `InvUOM.Id` / `InvUOM.Description` (unit)
  - `AllowFractionalQuantity` (`bit`), `IsNonStock` (`bit`), `IsSaleable` (`bit`), `IsDeleted` (`bit`)
  - Matrix/variants: `IsMatrixItem`, `IsMatrixChildItem`, `ParentMartixProductKey` *(note iVend spelling `Martix`)*, `VariantCode`
  - Timestamps: `Created`, `Modified` (`datetime`)
- **StockSlip mapping:** `external_id = CAST(ProductKey AS NVARCHAR(64))`, `sku = Id`, `name = Description`, `barcode = ISNULL(UPC, '')`, `category = InvProductGroup.Description`, `unit = InvUOM.Id`.

### 2.4 Alternate & Pack Barcodes — `InvUPCTranslation`
- **Key:** `UPCTranslationKey` (`PK_InvUPCTranslation`), indexed on `ProductKey` and `UPC`
- **Columns:** `ProductKey`, `UPC` (barcode), `UPCTranslationQuantity` (`numeric` → StockSlip `qty_per`, e.g. `12` for a 12-pack), `UOMKey` (→ `InvUOM.Id`), `IsDefault` (`bit`), `Created`, `Modified` (`datetime`), *(6.6: `IsDeleted`)*
- **Rule:** Changing or adding an alternate barcode updates `InvUPCTranslation.Modified` — **it does NOT update `InvProduct.Modified`**.

### 2.5 Sales & Cost Prices — `PrcPriceList`, `PrcPriceMatrix`, `InvProductCost`
- **`PrcPriceList`:** `PriceListKey`, `Id`, `PriceListName`, `IsActive`, `IsDeleted`, `ValidFrom`, `ValidTo`, `Modified`
- **`PrcPriceMatrix`:** `PriceMatrixKey`, `PriceListKey`, `ProductKey`, `Price` (`numeric`), `FromDate`, `ToDate`, `IsDeleted`, `Created`, `Modified` (`datetime`)
  - Indexed on `(PriceListKey, ProductKey)` (`IX_PrcPriceMatrix`) and `(ProductKey, IsDeleted)`.
  - Filter active prices with: `IsDeleted = 0 AND (FromDate IS NULL OR FromDate <= GETDATE()) AND (ToDate IS NULL OR ToDate >= GETDATE())`.
  - Customers often keep **both** a Sales Price List (e.g. `RRP`) and a Cost Price List (e.g. `Landing Cost`) in `PrcPriceList`.
- **`InvProductCost`** *(fallback / moving-average or standard cost when no Cost Price List is used)*:
  - Columns: `ProductCostKey`, `InventoryItemKey`, `ProductKey`, `WarehouseKey`, `EffectiveDate` (`datetime`), `Cost` (`numeric`), `IsDeleted`, `Created`, `Modified` (`datetime`).
  - Contains full cost history (can have 600k+ rows). Always select only the **latest effective non-deleted cost per product**:
    ```sql
    ROW_NUMBER() OVER (PARTITION BY ProductKey ORDER BY EffectiveDate DESC, ProductCostKey DESC) = 1
    ```
- **Rule:** Changing a price or cost updates `PrcPriceMatrix.Modified` or inserts/updates `InvProductCost` — **it does NOT update `InvProduct.Modified`**.

### 2.6 Per-Warehouse Stock — `InvInventoryItem` (+ `InvInventoryItemLog`)
- **`InvInventoryItem`** *(current stock per product & warehouse)*:
  - Key: `InventoryItemKey` (`PK_InvInventoryItem`), indexed on `(ProductKey, WarehouseKey)` and `(WarehouseKey, IsLocked, ProductKey, InventoryItemKey)` (`IX_InvInventoryItem_1`).
  - Columns: `ProductKey`, `WarehouseKey`, `InStockQuantity` (`decimal`), `AvailableQuantity` (`decimal`), `OnOrderQuantity`, `InTransitQuantity`, `MinimumStockLevel`, `Price` (warehouse-level override if used), `IsLocked`, `Created`, `Modified` (`datetime`).
  - Use `InStockQuantity` (physical on-hand) for StockSlip `warehouse_stock.stock_qty` (confirm with customer if they prefer `AvailableQuantity`).
- **`InvInventoryItemLog`** *(append-only stock movement ledger)*:
  - Indexed on `(IsProcessed, Created)` (`IX_InvInventoryItemLog_1`).
  - Columns: `InventoryItemLogKey`, `WarehouseKey`, `ProductKey`, `InQty`, `OutQty`, `SourceType`, `SourceKey`, `ItemCost`, `UpdatedAverageCost`, `Created` (`datetime`).
- **Rule:** Stock movements update `InvInventoryItem.InStockQuantity` and `InvInventoryItem.Modified` (and append to `InvInventoryItemLog`) — **they do NOT update `InvProduct.Modified`**.

---

## 3. Critical Sync Rules (Independent Watermarks & Non-Blocking Reads)

Because changes to **prices**, **costs**, **stock**, and **barcodes** happen in separate tables without touching `InvProduct.Modified`:

1. **Track a separate `(last_modified, last_key)` watermark per entity**, never a single product watermark:
   - `warehouses` → `InvWarehouse.Modified`
   - `suppliers` → `PurVendor.Modified`
   - `products` → `InvProduct.Modified` (and `InvProductGroup.Modified` if category renamed)
   - `barcodes` → `InvUPCTranslation.Modified`
   - `sales_prices` → `PrcPriceMatrix.Modified` (filtered by configured `SalesPriceListKey`)
   - `cost_prices` → `PrcPriceMatrix.Modified` (configured `CostPriceListKey`) **or** `InvProductCost.Modified`
   - `stock` → `InvInventoryItem.Modified` (filtered by configured `WarehouseKey`s; optionally cross-checked with `InvInventoryItemLog.Created`)
2. **Never block POS or Management Console:**
   - Use `SET TRANSACTION ISOLATION LEVEL READ UNCOMMITTED` (or `WITH (NOLOCK)`) on all read-only connector queries.
   - Use a dedicated read-only SQL login (`db_datareader` only).
3. **Exploit existing iVend indexes** (`Modified` is **not** indexed on these tables):
   - Always filter `PrcPriceMatrix` by `PriceListKey = @priceListKey` (uses `IX_PrcPriceMatrix`).
   - Always filter `InvInventoryItem` by `WarehouseKey IN (...)` (uses `IX_InvInventoryItem_1`).
4. **Resumable 500-row batching for large catalogs (30k–100k+ items):**
   - On initial backfill, keyset-paginate in chunks of 500 (`ORDER BY key`), checkpointing after each `200 OK` from `/api/v1/connector/*`.
   - On initial stock backfill, skip `InStockQuantity = 0` (StockSlip defaults missing stock rows to `0`); on incremental `Modified >= @watermark` syncs, send **all** modified rows including zeroed-out stock.
   - Advance a watermark only after StockSlip acknowledges the batch; overlap by a small safety window (e.g. `-2 seconds`) to avoid missing concurrent SQL Server commits at the same timestamp.

---

## 4. Document Export to iVend (CSV)

- **Goods Receipt / Goods Receipt PO:** iVend Management Console accepts a 2-column comma-delimited CSV (`Barcode or Item Code, Quantity`, no header) — already built in StockSlip's Goods In CSV export.
- **Management Console Import Templates:** Default path on iVend server is `iVend Retail Installation folder\Management Console\Import Templates`.
