# StockSlip (`stockslip.app`) — Multi-Tenant Inventory SaaS & PWA Barcode Scanner

A multi-tenant SaaS application built with **Go**, **XHTML/HTML templates + HTMX**, and **PostgreSQL** (Docker-ready). Each inventory account gets its own isolated Control Panel, multiple warehouses, role-based user access, dual price lists (`sales` and `cost`), and an installable **PWA Barcode Scanner** app.

## Features

- **Multi-Tenant Inventory Accounts**:
  - Sign up and provision isolated inventory accounts (`/a/{slug}/...`) with custom currency, warehouses, and role-based user access.
  - Switch between multiple accounts from `/accounts`.
- **Multiple Warehouses** (`/a/{slug}/panel/warehouses`):
  - Create and manage multiple warehouse locations per tenant account (`code`, `name`, `address`, default warehouse).
  - Per-warehouse inventory stock tracking (`warehouse_stock`) alongside aggregated account stock.
  - Warehouse-scoped Dashboard KPIs, Products catalog, Purchase Orders, Goods In receiving, Inventory Counting, and PWA Scanner.
- **Tenant Users & User Groups** (`/a/{slug}/panel/users`, `/a/{slug}/panel/user-groups`):
  - Manage tenant users with **2 user types**:
    - **Admin (`admin`)**: Full tenant management access; can be linked to **all warehouses** or any selected subset of **multiple warehouses**.
    - **Standard User (`standard`)**: Operational access strictly scoped to a **single warehouse** and assigned to a **single User Group**.
  - **User Groups**: Every new tenant account automatically gets a **Default Operators** group with all permissions enabled. Admins can create and edit user groups to control:
    - **Scanner App Modules (Show/Hide)**: Scan Price, Purchase Order, Goods In, and Stock Take (enforced in both PWA navigation and backend routes).
    - **Scan Price Page Fields (Show/Hide)**: Sales Price, Cost Price, and Stock level on the linked warehouse.
- **Prices — 2 Price Types (`sales` and `cost`)** (`/a/{slug}/panel/prices`):
  - First-class `product_prices` table supporting **`sales`** (Sales Price) and **`cost`** (Cost Price) per product, synchronized with product catalog pricing.
  - Dedicated Prices view with filter tabs (**All**, **Sales Prices**, **Cost Prices**), live margin calculation (`sales - cost` and `%`), and inline price updates.
  - Documents (Purchase Orders & Goods In) support choosing a `price_type` (`cost` or `sales`) so scanned lines automatically pull the matching price.
- **Control Panel** (`/a/{slug}/panel`):
  - **Dashboard**: Warehouse-scoped KPIs (products, stock units, inventory value at **Cost** and **Sales**, low stock alerts, open POs, draft Goods In, open counts) and account PWA link.
  - **Products & Barcodes**: CRUD catalog with unique Product ID (SKU) & Barcode per account, live HTMX search, per-warehouse stock filtering, and Sales/Cost pricing.
  - **Purchase Orders & Goods In**: Create warehouse-scoped documents with selectable price type (`cost` / `sales`), scan/add lines, submit POs, and **Post Goods In** to atomically increment stock in the target warehouse.
  - **Inventory Counting**: Start cycle/full count sessions per warehouse and zone, inspect live variance (`counted - warehouse system stock`), and **Apply Count** to reconcile warehouse stock.
- **Installable PWA Scanner App** (`/a/{slug}/pwa`):
  - Dynamic account-scoped `manifest.webmanifest` + Service Worker (`/sw.js`) for mobile home-screen install and offline shell boot.
  - **Offline-First IndexedDB Storage & Auto-Sync (`stockslip_pwa_v1`)**:
    - **Online-Live + Offline Queue**: When online, scans post immediately to draft documents/counts in PostgreSQL (and finalize only when the operator taps Submit / Post / Apply). When offline or on dead Wi-Fi, scans queue automatically in IndexedDB with UUID idempotency keys (`POST /a/{slug}/pwa/api/sync` backed by `pwa_sync_events`) and auto-sync as soon as connectivity returns or the PWA is reopened/foregrounded — no manual action required.
    - **Offline scope & failures**: Only scans are queued offline (Price Check resolves locally; PO / Goods In / Count scans queue). Creating, submitting, posting, or applying documents/counts requires a connection. On reconnect, queued events replay via `POST /a/{slug}/pwa/api/sync`: `synced`/`duplicate` results are removed, failures are kept with an `error` status and listed in a review panel (tap the Sync pill) with Retry / Discard / Retry all — nothing is auto-deleted, and network/HTTP failures leave events `pending` for the next trigger. The active tab refreshes after a successful replay.
    - **Local Catalog Cache**: Syncs a permission-filtered product catalog (`GET /a/{slug}/pwa/api/catalog?since=...`) into IndexedDB for instant offline barcode/SKU Price Checks.
    - **Security & Persistence**: Enforces multi-tenant/user-switch hygiene (wipes the cached catalog if a different user signs in, but keeps unsynced scans, which only their owner can replay; the app also re-syncs every 60 s while open) and requests persistent storage (`navigator.storage.persist()`).
  - Supports **device camera barcode scanning** (native `BarcodeDetector` + `html5-qrcode` fallback), **USB/Bluetooth handheld scanners**, and manual Product ID / Barcode entry with beep & haptic feedback.
  - **4 Warehouse-Aware Scanner Modes**:
    1. **Price Check** — scan by Product ID or barcode to view **Sales Price (`sales`)**, **Cost Price (`cost`)**, and active warehouse stock (plus total stock for admins).
    2. **Purchase Order** — create/select a draft PO for an allowed warehouse and price type, and scan products to populate lines.
    3. **Goods In** — create/select a draft Goods In document for an allowed warehouse, scan received items, and post directly to warehouse stock.
    4. **Inventory Counting** — create/select a warehouse count session, scan items with live variance against warehouse stock, and apply to reconcile.

## Quick Start (PostgreSQL in Docker + Local Go)

1. Start PostgreSQL in Docker:
   ```bash
   docker run -d --name inventory_saas_postgres \
     -e POSTGRES_USER=inventory \
     -e POSTGRES_PASSWORD=inventory_secret \
     -e POSTGRES_DB=inventory_saas \
     -p 5432:5432 postgres:16-alpine
   ```
   *(Or with Docker Compose: `docker compose up -d postgres`)*

2. Run the Go server (auto-migrates `internal/db/migrations/`). `SEED_DEMO=true` also creates the demo data below:
   ```bash
   SEED_DEMO=true go run ./cmd/server
   ```

3. Open `http://localhost:8080` (the demo logins and URLs exist only when `SEED_DEMO=true`)
   - **Pre-seeded Demo Admin Login**: `admin@demo.local` / `demo1234` *(Admin — linked to all warehouses: `Main Warehouse` & `East Distribution Center`)*
   - **Pre-seeded Demo Standard User Login**: `user@demo.local` / `demo1234` *(Standard User — linked to `Main Warehouse` only)*
   - **Demo Control Panel**: `http://localhost:8080/a/demo-store/panel`
   - **Demo PWA Scanner**: `http://localhost:8080/a/demo-store/pwa`

## Run Everything in Docker

```bash
SEED_DEMO=true docker compose up --build
```

## Connectors

Public pages are at `/connectors`. See [docs/CONNECTORS.md](docs/CONNECTORS.md) for the design and [docs/CONNECTOR_DEVELOPMENT.md](docs/CONNECTOR_DEVELOPMENT.md) for integrating another system.

## Production

`deploy/docker-compose.prod.yml` runs the app and its own PostgreSQL behind a host-level Caddy. The app listens on `127.0.0.1:8102` and the database port is not published. Never set `SEED_DEMO` here: the demo password is public.

On the server, with the source in `/opt/stockslip`:

1. Create `/opt/stockslip/.env` (mode `600`) with `POSTGRES_PASSWORD` and `AUTH_ENCRYPTION_KEY` (each from `openssl rand -hex 32`). Keep `AUTH_ENCRYPTION_KEY` safe: changing it breaks enrolled TOTP secrets. `GOOGLE_CLIENT_ID` and `GOOGLE_CLIENT_SECRET` are optional.
2. Build and start:
   ```bash
   cd /opt/stockslip
   sudo docker compose -f deploy/docker-compose.prod.yml --env-file .env up -d --build
   ```
3. Copy `deploy/stockslip.caddy` to `/etc/caddy/sites/`, then validate and reload Caddy.
4. Install `deploy/stockslip-backup.cron` as `/etc/cron.d/stockslip-backup` for nightly dumps into `/opt/stockslip/backups` (kept 14 days, on the same server).
