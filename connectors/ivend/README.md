# StockSlip iVend Retail 6.6 Connector

Standalone read-only Go service that syncs **iVend Retail 6.6** SQL Server master data, barcodes, prices, costs, and per-warehouse stock into a StockSlip workspace via `/api/v1/connector/*`.

## Features
- **iVend Retail 6.6 only** (verified via `CfgVersion.DBVersion`).
- **Strictly read-only SQL** (`WITH (NOLOCK)` on every query so POS and Management Console writes are never blocked).
- **Independent watermarks per entity** (`state.json`): tracks `Modified` separately for `InvWarehouse`, `PurVendor`, `InvProduct`, `InvUPCTranslation`, `PrcPriceMatrix` (Sales & Cost), `InvProductCost`, and `InvInventoryItem` so price or stock edits sync even when `InvProduct` did not change.
- **Resumable 500-record batching** with automatic retry on 5xx / transient network errors.
- **Local loopback setup UI** (`http://127.0.0.1:8787`) to configure StockSlip token, SQL Server credentials, Sales/Cost price lists, warehouses, and trigger manual syncs.

## Quick Start

```bash
cd connectors/ivend
go build -o stockslip-ivend .

# Run with local setup UI + scheduled background syncs:
./stockslip-ivend --listen 127.0.0.1:8787

# Or run a one-shot check / sync via environment variables:
STOCKSLIP_URL=http://localhost:8080 \
STOCKSLIP_CONNECTOR_TOKEN=ssc_... \
IVEND_SQL_HOST=devserver \
IVEND_SQL_DB=CXSRetail_SNN1 \
IVEND_SQL_USER=stockslip_ro \
IVEND_SQL_PASS=... \
./stockslip-ivend --check

./stockslip-ivend --once
```
