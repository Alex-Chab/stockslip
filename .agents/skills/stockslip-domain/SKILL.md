---
name: stockslip-domain
description: Multi-tenant domain model, database schema, role permissions, warehouse scoping, and pricing rules for StockSlip (stockslip.app). Use when modifying backend handlers, SQL migrations, or tenant features.
---

# StockSlip Domain & Architecture Guidelines

## 1. Multi-Tenant & Multi-Warehouse Data Model
- Every tenant resource is isolated by `account_id` (URL-scoped via `/a/{slug}/...`).
- **Warehouses (`warehouses`)**: Each tenant account can own multiple warehouses (`code`, `name`, `address`, `is_default`). Every new account is automatically provisioned with a default `WH-MAIN` (`Main Warehouse`).
- **Per-Warehouse Stock (`warehouse_stock`)**:
  - Stock is tracked per `(warehouse_id, product_id)`.
  - `products.stock_qty` is kept synchronized as the aggregate total across all warehouses of the account.
  - Posting **Goods In** (`Store.PostGoodsIn`) increments `warehouse_stock` for `documents.warehouse_id` and recomputes `products.stock_qty`.
  - Applying **Inventory Count** (`Store.ApplyInventoryCount`) reconciles `warehouse_stock` for `inventory_counts.warehouse_id` and recomputes `products.stock_qty`.

## 2. Tenant Users & Access Control
Each tenant account maintains a member list in `account_members` with **2 user types**:
1. **`admin` (Admin)**:
   - Full access to Control Panel administration (Warehouses, Users, Prices, Settings, deleting products).
   - Can be linked to **all warehouses** (`all_warehouses = TRUE`) or any selected subset of **multiple warehouses** via `account_member_warehouses`.
2. **`standard` (Standard User)**:
   - Linked to a **single warehouse** via `account_members.warehouse_id` (`all_warehouses = FALSE`) and a **single User Group** via `account_members.user_group_id`.
   - All reads and mutations (Dashboard, Products stock, Documents, Inventory Counts, PWA Scanner) are automatically scoped to their single assigned warehouse.
   - Blocked from admin-only routes via `auth.RequireAdmin` and blocked from viewing documents/counts outside their warehouse via `auth.CanAccessWarehouse`.
3. **User Groups (`user_groups`)**:
   - Every new tenant account is provisioned with a default `Default Operators` group (`is_default = TRUE`) with all permissions enabled.
   - Each group defines 4 PWA module visibility flags (`can_price_check`, `can_purchase_order`, `can_goods_in`, `can_stock_take`) and 3 Scan Price field visibility flags (`show_sales_price`, `show_cost_price`, `show_warehouse_stock`).
   - `auth.RequireAccount` loads `models.ScannerPermissions` into context (`auth.CurrentScannerPermissions(ctx)`). Admins always receive `FullScannerPermissions()`; standard users receive their group's rules, enforced both in PWA templates and PWA HTTP handlers.

## 3. Prices — 2 Price Types (`sales` and `cost`)
- Prices are stored in `product_prices (account_id, product_id, price_type, amount)` with `price_type IN ('sales', 'cost')`.
- Updating a price via `Store.UpsertProductPrice` or `CreateProduct` / `UpdateProduct` keeps `product_prices` and `products.sell_price` / `products.cost_price` atomically synchronized.
- Documents (`purchase_order`, `goods_in`) carry a `price_type` (`cost` by default, or `sales`) so scanning products into a document automatically applies the corresponding price type.

## 4. PWA Offline Database (IndexedDB) & Sync
- **Sync Model (Online-Live + Offline Queue):**
  - **When Online:** Each barcode scan in Purchase Orders, Goods In, or Stock Take posts immediately to PostgreSQL (`POST /a/{slug}/pwa/doc/{docType}/{id}/scan` or `/count/{id}/scan`) to update the **`draft`** / **`open`** document lines. Finalizing/posting stock remains an explicit operator action (**Submit PO**, **Post Goods In**, **Finalize & Apply Count**).
  - **When Offline (or on HTMX `htmx:sendError`):** Scans are queued locally in IndexedDB `sync_queue` with a client-generated UUID `idempotency_key`, and Price Checks resolve locally from the IndexedDB `products` cache.
  - **Automatic Sync Triggers (No Manual Action Required):** `pwa-db.js` automatically flushes `sync_queue`, refreshes the active PWA tab, and pulls catalog deltas on: `window` `online`, `document` `visibilitychange` (app foreground/reopen), and initial online load. (Note: iOS Safari does not run background sync while the PWA is closed, so auto-sync runs as soon as the operator reopens/foregrounds the app; the header **Sync** pill is an optional manual trigger.)
  - **Offline Detection (two paths):** (1) a capture-phase `submit` listener short-circuits when `navigator.onLine` is false; (2) an `htmx:sendError` fallback handles "online but dead Wi-Fi". Only scan forms are intercepted: `price_check` (answered from the IndexedDB cache, no queue), `doc_scan` (`purchase_order` / `goods_in`) and `count_scan` (queued). Creating/submitting/posting/applying documents or counts is **online-only** and is never queued.
  - **Queue Record Lifecycle:** `{idempotency_key, account_id, type, doc_type, doc_id, count_id, code, qty, status, created_at}` with `status` = `pending` → (`syncing` in UI only) → deleted on success. The offline cache stores the **barcode/SKU `code` as scanned** (resolved server-side at replay), so queued scans for products missing from the cache still sync.
  - **Reconnect Flush (`syncNow` = `flushSyncQueue` then `syncCatalog`):** guarded by a single `syncing` flag and `navigator.onLine`. Only `pending` events are POSTed. Per-event server results: `synced` or `duplicate` → deleted from the queue; any other result → marked `status: 'error'` with `error` message and **kept** (never auto-deleted). Errored items are not auto-resent; the operator reviews them in the **failed-scan panel** (`window.showSyncIssues`, opened by tapping the Sync pill or the `#pwa-sync-warn` banner) with per-scan **Retry** / **Discard** (confirm) and **Retry all**. If the POST is non-2xx or the network throws, events stay `pending` and retry on the next trigger. After ≥1 newly `synced` scan the active tab (PO / Goods In / Count) is re-fetched via `htmx.ajax` so server-rendered lines show replayed scans.
  - **Service Worker (`internal/web/static/sw.js`):** non-GET requests and any `/pwa/api/` path bypass the SW (IndexedDB owns structured data; Cache API never stores catalog/sync JSON). `/static/*` and the `/a/{slug}/pwa` shell are network-first with cache fallback so the app boots offline after one online visit. **When changing any static asset, bump its `?v=` in `STATIC_ASSETS` and `CACHE_NAME`** (currently `stockslip-pwa-v13`).
  - **Never-lose-scans rules:** queue records carry `user_id`; only the signed-in user's events are shown/flushed. On user switch `ensureSessionHygiene` wipes `products` + `sync_meta` but **preserves `sync_queue`** (`clearAllStores({includeQueue:true})` is the only full wipe); a banner tells the new user that another user's unsynced scans remain. `#pwa-sync-warn` also shows failed / offline-pending counts. While the app is open and online, `syncNow` also runs every 60 s as a safety net. Bump `pwa-db.js?v=` in both `pwa.html` and `sw.js` when editing.
- **Client Database (`stockslip_pwa_v1`)** in `internal/web/static/js/pwa-db.js`:
  - Uses native **IndexedDB** with 3 object stores: `products` (indexed by `[account_id, barcode_lc]` and `[account_id, sku_lc]`), `sync_queue` (keyed by client-generated UUID `idempotency_key`), and `sync_meta` (`session` + `catalog:{account_id}`).
  - Calls `navigator.storage.persist()` on boot and clears cached catalog/meta (not the unsynced scan queue) if `user_id` changes on the device (multi-tenant hygiene).
- **Backend Sync Endpoints** (in `internal/handlers/pwa_handlers.go`, scoped by `auth.RequireAccount`, `ScannerPermissions`, and `AllowedWarehouses`):
  - `GET /a/{slug}/pwa/api/catalog?since=<RFC3339>` — incremental delta (or full) product catalog sync. `filterPWASyncProduct` strips `cost_price`, `sell_price`, `warehouse_stocks`, and aggregate `stock_qty` whenever disallowed by the caller's `ScannerPermissions` or non-admin role.
  - `POST /a/{slug}/pwa/api/sync` — replays queued offline `doc_scan` and `count_scan` events.
- **Idempotency (`pwa_sync_events` in `004_pwa_sync_idempotency.sql`)**:
  - `Store.ClaimPWASyncEvent` enforces `UNIQUE (account_id, idempotency_key)` so retried offline scans never double-count document or inventory count quantities. If a scan fails before mutating stock, `Store.ReleasePWASyncEvent` releases the key.

## 5. Quantities, Barcodes & Connectors
- Quantities are `NUMERIC(14,3)` and `models.Qty` in Go (thousandths). Use `models.WholeQty(n)` or `models.ParseQty`; a bare constant such as `Qty(1)` means 0.001. Never `float64(qty)`; use `qty.Float()` for money only. Do not cast quantity sums to `::int`. In templates use `qadd`/`qsub`.
- Barcodes are optional. `products.barcode` is unique per account when non-empty; extra barcodes live in `product_barcodes` with `qty_per`. `Store.LookupProductByCode` resolves SKU, main barcode, then extra barcodes and sets `PackQty`; the scan functions multiply by it.
- A workspace has one connector. Connectors are separate services using `/api/v1/connector/*` with `ssc_` tokens (`internal/db/connector_store.go`, `internal/handlers/connector_api.go`). Design: `docs/CONNECTORS.md`; contract: `docs/CONNECTOR_DEVELOPMENT.md` (mirrored in `templates/docs/connectors.html`).

## 6. Migrations & Conventions
- SQL migrations live in `internal/db/migrations/` and are executed in lexicographical order by `Store.Migrate` on server startup. All migrations must be idempotent (`IF NOT EXISTS`, `ON CONFLICT DO NOTHING`).
- After modifying Go or SQL files, run `go build ./...`, `go vet ./...`, and `graphify update .` to keep the codebase graph current.
