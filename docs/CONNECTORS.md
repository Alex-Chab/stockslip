# Connectors: Design

**Status:** design. Implemented so far: the public connector pages, and CSV download for posted Goods In (not yet tested with iVend). Last updated 2026-11-29.

A connector links a StockSlip workspace to a retail or ERP system. The first is **iVend Retail 6.6**.

## 1. Decisions

| Topic | Decision |
|---|---|
| Stock and price ownership | The ERP owns stock and prices when a connector is active |
| First connector | iVend Retail, **version 6.6 only** |
| Customer systems | On-site |
| Documents to iVend | CSV files, imported by a person in the iVend Management Console |

Workspaces without a connector behave as they do today.

## 2. What is known about iVend

The guide cited below describes **version 6.1 (2013)**, and the receiving article states no version. Everything must be checked on a 6.6 installation.

| Finding | Source |
|---|---|
| `Administration > Export Data` writes master data to **Excel**, including Product, Price List, Inventory Item, Warehouse and Vendor | [MC User Manual 6.1](https://cdn2.hubspot.net/hubfs/38093/Content_Library/Add-Ons/SAP%20Business%20One%20Add-ons/MC%20User%20Manual.pdf), p. 24-25 |
| `Administration > Import Data` reads Excel, master data only. No stock documents are listed | same, p. 26-27 |
| Goods Receipt and Goods Receipt PO accept a **comma-delimited file** with two fields: *Barcode or Item Code*, *Quantity* | [Receiving stock](https://help.ivend.com/portal/en/kb/articles/ivend-pos-multiple-ways-of-receiving-stock-at-the-store) |
| Inventory Counting has `Import File` for a scanned barcode file. The format is not described | MC User Manual 6.1, p. 164 |
| **No file import for Purchase Orders was found** in the pages checked | MC User Manual 6.1 |
| The Management Console connects to a **SQL Server** database | MC User Manual 6.1, p. 6 |
| iVend Extensibility is a .NET add-on framework. Custom menus in the Console and POS are described for 6.5 and later | [Extensibility](https://ivend.com/ivend-extensibility/), [Custom menus](https://help.ivend.com/portal/en/kb/articles/custom-menu-on-management-console-and-pos) |
| A 6.6 .NET Web API exists, with `Authenticate(deviceId, apiToken)`, `GetInventoryOfProduct`, `GetDeltaInventoryUpdates`, `SavePurchaseOrder` and queue methods | [6.6 Web API help](https://ivend.com/wp-content/uploads/2013/01/iVend-API-Documentation/cxs_retail_api~cxs_retail_api_integrationservice_methods.html) |

Not yet known: the Web API endpoint and WSDL, DTO fields, price method signatures, licensing, header rows, column order and file extensions.

## 3. Releases

| Release | Content | Needs an agent |
|---|---|---|
| **R1: manual files** | Download Goods In as CSV in the panel (built). Upload iVend's Excel exports to update products, prices and stock (needs samples) | No |
| **R2: on-site agent** | Agent drops CSV files into a folder and uploads export files automatically | Yes |
| **R3: live lookup** | Agent asks the iVend Web API for current stock and price when an item is scanned | Yes |

R1 gives a usable integration without installing anything and tests the file formats early.

## 4. Architecture (R2 onwards)

```
  Customer network                                    Internet
  +-----------------------------------------+
  |  iVend 6.6                              |
  |   SQL Server --(read only)--+           |
  |   Export folder ------------+--> Agent  |  --HTTPS, outbound only-->  StockSlip  <->  Scanner, Panel, MCP
  |   Import folder <-----------+           |
  |   Web API <-----------------+           |
  +-----------------------------------------+
```

The agent is a **separate program** (one Go binary, run as a Windows service), not code inside iVend. It needs no inbound ports and is unaffected by the iVend add-on framework or its upgrades. A small .NET add-on using iVend Extensibility could later add a "Send to StockSlip" menu in the Console; it is not required.

| Source for master data | Automatic | Notes |
|---|---|---|
| Excel files from `Export Data` | Only the upload | A person must export. No scheduled export was found |
| Read-only SQL Server queries | Yes | Preferred if allowed. Table layout and vendor support terms are unknown |
| Web API | Yes | Needs token and licence. Method signatures unconfirmed |

### Workflow

**Setup**
1. An admin adds the connector in the panel and receives a one-time pairing token.
2. The agent is installed on a PC that can reach iVend, and paired with the token.
3. The source, folders, and the price lists for *sales* and *cost* are chosen.
4. `Check` tests every connection and reports the result in the panel.

**Master data, iVend to StockSlip**
1. The agent reads in this order: warehouses, vendors, products, barcodes, prices, stock.
2. It compares each record with what it last sent and keeps only changes.
3. It sends batches of up to 500 records.
4. StockSlip upserts by external ID and returns rejected rows with reasons.
5. Suggested schedule: stock every 5 minutes, everything else hourly, full resync nightly.

**Documents, StockSlip to iVend**
1. A user posts a document. StockSlip queues an export job.
2. The agent collects the job and writes the CSV to the import folder.
3. It reports `exported`.
4. A user imports the file in the Management Console and confirms it in StockSlip.
5. The next stock sync brings in iVend's new quantities.

**Failures:** if StockSlip is unreachable the agent retries and loses nothing, because it records what was sent only after acknowledgement. The panel shows the agent as offline when heartbeats stop.

## 5. Data model changes

```sql
CREATE TABLE IF NOT EXISTS connectors (
    id           BIGSERIAL PRIMARY KEY,
    account_id   BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    type         TEXT NOT NULL,                  -- 'ivend66'
    name         TEXT NOT NULL,
    enabled      BOOLEAN NOT NULL DEFAULT TRUE,
    config       JSONB NOT NULL DEFAULT '{}',    -- no secrets
    secrets_enc  BYTEA,                          -- encrypted with AUTH_ENCRYPTION_KEY
    token_hash   TEXT UNIQUE,                    -- agent credential
    last_seen_at TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS external_links (
    connector_id BIGINT NOT NULL REFERENCES connectors(id) ON DELETE CASCADE,
    entity_type  TEXT NOT NULL,                  -- product, warehouse, supplier, document, count
    local_id     BIGINT NOT NULL,
    external_id  TEXT NOT NULL,
    synced_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (connector_id, entity_type, external_id),
    UNIQUE (connector_id, entity_type, local_id)
);

CREATE TABLE IF NOT EXISTS product_barcodes (
    account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    product_id BIGINT NOT NULL REFERENCES products(id) ON DELETE CASCADE,
    barcode    TEXT NOT NULL,
    unit       TEXT NOT NULL DEFAULT 'pcs',
    qty_per    NUMERIC(12,3) NOT NULL DEFAULT 1,
    PRIMARY KEY (account_id, barcode)
);

CREATE TABLE IF NOT EXISTS sync_jobs (
    id           BIGSERIAL PRIMARY KEY,
    connector_id BIGINT NOT NULL REFERENCES connectors(id) ON DELETE CASCADE,
    kind         TEXT NOT NULL,                  -- export_document, export_count, lookup
    entity_id    BIGINT,
    state        TEXT NOT NULL DEFAULT 'pending',-- pending, claimed, exported, imported, failed
    payload      JSONB NOT NULL DEFAULT '{}',
    attempts     INTEGER NOT NULL DEFAULT 0,
    error        TEXT NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (connector_id, kind, entity_id)
);
```

Also needed:
- Quantities as `NUMERIC(12,3)` instead of `INTEGER` (stock, document lines, counts).
- `documents.source_document_id`, to link Goods In to its Purchase Order.
- A schema version table. Today every migration file runs at each start, which is risky for type changes.

## 6. Stock ownership rules

With an active connector:

| Action | Behaviour |
|---|---|
| Post Goods In | Document is closed and queued for export. **StockSlip stock does not change** |
| Apply Inventory Count | Count is closed and queued for export. StockSlip stock does not change |
| Next master data sync | Overwrites stock and prices with ERP values |
| Edit price or stock in StockSlip (panel, API, MCP) | Rejected, with a message naming the ERP |

The screen shows "waiting for iVend" until the stock figures are refreshed.

The queue entry is written inside the same database transaction as the status change, in `Store.SubmitPurchaseOrder`, `Store.PostGoodsIn` and `Store.ApplyInventoryCount`. The panel, scanner, REST API and MCP all use these functions.

## 7. Document files for iVend (provisional)

| Rule | Value |
|---|---|
| Files | One per document |
| Name | `<type>_<warehouse code>_<document number>.csv` |
| Columns | Item code (or barcode), quantity |
| Delimiter | Comma |
| Header row | None, **to be confirmed** |
| Writing | Write `.tmp`, then rename, so partial files are never imported |

| StockSlip | iVend screen | File import |
|---|---|---|
| Goods In (with PO) | Goods Receipt PO | Documented |
| Goods In (no PO) | Goods Receipt | Documented |
| Inventory Count | Inventory Counting | Exists, format unknown. May need one barcode per counted unit |
| Purchase Order | Purchase Order | **Not found.** Options: enter by hand, or use `SavePurchaseOrder` in R3 |

StockSlip cannot see whether a file was imported. State moves from `exported` to `imported` when a person confirms it in the panel.

## 8. Master data from iVend

R1 reads the Excel files from `Export Data`. The agent reads the same objects from its chosen source.

| Order | iVend object | StockSlip | Fields | Gap today |
|---|---|---|---|---|
| 1 | Warehouse | `warehouses` | code, name, address | No upsert |
| 2 | Vendor | `suppliers` | code, name, email, phone, address | No upsert |
| 3 | Product, Product Group | `products` | item code, name, category, size, color, unit | Barcode required and unique |
| 4 | Alternate UPC Code | `product_barcodes` | barcode, unit, quantity per unit | Table missing |
| 5 | Price List | `product_prices` | the lists chosen as *sales* and *cost* | Only two price types |
| 6 | Inventory Item | `warehouse_stock` | quantity per warehouse, minimum | Whole numbers only |

The column mapping is fixed only after samples from a 6.6 installation are seen.

Import is an upsert by `external_links`, falling back to item code on first sync. It reports created, updated and rejected rows and never deletes. Sample export files from a 6.6 installation are required to fix the column mapping.

## 9. Live lookup (R3)

1. Scanner shows stored data at once, labelled with its time.
2. It requests fresh data; StockSlip creates a `lookup` job.
3. The agent, waiting on a long poll, calls the iVend Web API and posts the result.
4. After 3 seconds without a result, the stored data stays, marked as not refreshed.

Offline scanning is unchanged. Panel, scanner, REST and MCP lookups should go through one resolver instead of calling `Store.LookupProductByCode` directly.

## 10. Agent protocol (proposed)

Authenticated with a token that belongs to one connector.

| Method and path | Purpose |
|---|---|
| `POST /api/v1/connector/heartbeat` | Report version and health |
| `GET /api/v1/connector/jobs?wait=25` | Long poll and claim jobs |
| `POST /api/v1/connector/jobs/{id}/result` | `exported` or `failed`, or lookup data |
| `POST /api/v1/connector/catalog` | Bulk upsert, up to 500 records per call |
| `POST /api/v1/connector/stock` | Bulk stock and price update |

Jobs claimed but not reported within 5 minutes return to `pending`. Repeating a result is harmless.

## 11. Go interfaces

```go
type Connector interface {
	Type() string
	Check(ctx context.Context) error
}

// Optional capabilities. A connector implements only what its system supports.
type CatalogSource interface {
	PullCatalog(ctx context.Context, cursor string) (CatalogBatch, error)
}
type DocumentSink interface {
	Export(ctx context.Context, doc Document) (ExportResult, error)
}
type LiveLookup interface {
	Lookup(ctx context.Context, code, warehouse string) (ProductSnapshot, error)
}
```

## 12. Needed from an iVend 6.6 installation

1. A working Goods Receipt import file, and a count import file.
2. Whether Purchase Orders can be imported.
3. Sample `Export Data` files for Product, Price List, Inventory Item, Warehouse and Vendor.
4. For R3: the Web API address or WSDL, a device ID and API token, and the licence terms.
