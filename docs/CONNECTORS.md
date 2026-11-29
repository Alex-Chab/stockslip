# Connectors: Design

**Status:** partly built. Implemented: the public connector pages, CSV download for posted Goods In (not yet tested with iVend), connector registration, the master data and stock endpoints of the connector API, additional and optional barcodes, and decimal quantities. Not built: document jobs, live lookup, the stock ownership rules and the iVend connector. Last updated 2026-11-29.

A connector links a StockSlip workspace to a retail or ERP system. The first is **iVend Retail 6.6**.

## 1. Decisions

| Topic | Decision |
|---|---|
| Connector form | **Each connector is a separate module, service or web app.** It uses only the StockSlip connector API |
| Connectors per workspace | **One.** The connected system owns stock and prices, so there is one owner |
| Stock and price ownership | The ERP owns stock and prices when a connector is active |
| First connector | iVend Retail, **version 6.6 only**, on-site |
| iVend data source | **Direct read-only queries on the iVend SQL Server database** |
| CSV files | A StockSlip feature that **works without any connector** |
| Documents to iVend | CSV files, imported by a person in the iVend Management Console |

Workspaces without a connector behave as they do today.

## 2. Architecture

```
StockSlip (this app)
   Connector API  <--HTTPS--  iVend 6.6 connector   (Windows service on the customer's network)
                  <--HTTPS--  next connector        (service or web app, hosted anywhere)
                  <--HTTPS--  a partner's program
   CSV download   -->  any user, no connector
```

Rules:
- A connector never touches the StockSlip database and shares no code that the main app needs to run.
- The connector API is the whole contract. A connector can be written in any language.
- Each connector is built, released and versioned on its own. In this repository each one lives in `connectors/<name>/` as its own Go module.
- Connectors call StockSlip. StockSlip does not call into a customer's network.

## 3. CSV (no connector needed)

| Item | Status |
|---|---|
| Download a posted Goods In: item code or barcode, quantity; no header | **Built** |
| Download Purchase Orders and Inventory Counts | Not built |
| Import products, warehouses, suppliers and stock from CSV | Not built, to be confirmed |

If a connector owns stock and prices in a workspace, a CSV import must not change them.

## 4. iVend 6.6 connector

```
  Customer network                                   Internet
  +----------------------------------------+
  |  iVend SQL Server --read only--> |     |
  |  Import folder    <----CSV-----  | iVend connector |  --HTTPS, outbound only-->  StockSlip
  |  Setup page on this PC only      |     |
  +----------------------------------------+
```

A Go program run as a Windows service, with a local setup web page. It is not installed inside iVend. It uses a SQL login that can **only read** the tables it needs.

### Workflow

**Setup**
1. An admin adds the connector in the panel and receives a one-time pairing token.
2. The service is installed on a Windows PC that can reach the iVend database.
3. On its setup page: the token, the SQL connection, the CSV import folder, and the price lists for *sales* and *cost*.
4. `Check` tests every connection and reports the result in the panel.

**Master data, iVend to StockSlip**
1. Read in this order: warehouses, vendors, products, barcodes, prices, stock.
2. Compare each record with what was last acknowledged and keep only changes.
3. Send batches of up to 500 records.
4. StockSlip upserts by external ID and returns rejected rows with reasons.
5. Suggested schedule: stock every 5 minutes, everything else hourly, full resync nightly.

**Documents, StockSlip to iVend**
1. A user posts a document. StockSlip queues an export job.
2. The connector collects the job and writes the CSV to the import folder.
3. It reports `exported`.
4. A user imports the file in the Management Console and confirms it in StockSlip.
5. The next stock sync brings in iVend's new quantities.

**Live lookup (later):** see section 9.

**Failures:** if StockSlip is unreachable the connector retries and loses nothing, because it records what was sent only after acknowledgement. The panel shows the connector as offline when heartbeats stop.

### Releases

| Release | Content |
|---|---|
| R1 | Connector API in StockSlip: master data and stock (built) |
| R2 | Connector reads master data and stock from SQL |
| R3 | CSV files for documents into the import folder |
| R4 | Live stock and price on scan |

## 5. What is known about iVend

The guide cited below describes **version 6.1 (2013)**, and the receiving article states no version. Everything must be checked on a 6.6 installation.

| Finding | Source |
|---|---|
| The Management Console connects to a **SQL Server** database | [MC User Manual 6.1](https://cdn2.hubspot.net/hubfs/38093/Content_Library/Add-Ons/SAP%20Business%20One%20Add-ons/MC%20User%20Manual.pdf), p. 6 |
| Goods Receipt and Goods Receipt PO accept a **comma-delimited file** with two fields: *Barcode or Item Code*, *Quantity* | [Receiving stock](https://help.ivend.com/portal/en/kb/articles/ivend-pos-multiple-ways-of-receiving-stock-at-the-store) |
| Inventory Counting has `Import File` for a scanned barcode file. The format is not described | MC User Manual 6.1, p. 164 |
| **No file import for Purchase Orders was found** in the pages checked | MC User Manual 6.1 |
| A 6.6 .NET Web API exists, including `SavePurchaseOrder` | [6.6 Web API help](https://ivend.com/wp-content/uploads/2013/01/iVend-API-Documentation/cxs_retail_api~cxs_retail_api_integrationservice_methods.html) |
| iVend Extensibility is a .NET add-on framework with custom menus from 6.5 | [Extensibility](https://ivend.com/ivend-extensibility/), [Custom menus](https://help.ivend.com/portal/en/kb/articles/custom-menu-on-management-console-and-pos) |

Not yet known: the database tables, vendor support terms for direct reads, and the exact import file rules in 6.6.

## 6. Stock ownership rules

With an active connector:

| Action | Behaviour |
|---|---|
| Post Goods In | Document is closed and queued for export. **StockSlip stock does not change** |
| Apply Inventory Count | Count is closed and queued for export. StockSlip stock does not change |
| Next master data sync | Overwrites stock and prices with ERP values |
| Edit price or stock in StockSlip (panel, API, MCP, CSV import) | Rejected, with a message naming the ERP |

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
| Purchase Order | Purchase Order | **Not found.** Options: enter by hand, or use `SavePurchaseOrder` in the Web API |

StockSlip cannot see whether a file was imported. State moves from `exported` to `imported` when a person confirms it in the panel.

## 8. Master data from iVend

| Order | iVend object | StockSlip | Fields | Gap today |
|---|---|---|---|---|
| 1 | Warehouse | `warehouses` | code, name, address | |
| 2 | Vendor | `suppliers` | code, name, email, phone, address | |
| 3 | Product, Product Group | `products` | item code, name, category, size, color, unit | |
| 4 | Alternate UPC Code | `product_barcodes` | barcode, unit, quantity per unit | |
| 5 | Price List | `product_prices` | the lists chosen as *sales* and *cost* | Only two price types |
| 6 | Inventory Item | `warehouse_stock` | quantity per warehouse, minimum | Minimum is per product, not per warehouse |

Table and column names in iVend are fixed only after its 6.6 schema is seen. Import is an upsert by `external_links`, falling back to item code on first sync. It reports created, updated and rejected rows and never deletes.

## 9. Live lookup (later)

1. Scanner shows stored data at once, labelled with its time.
2. It requests fresh data; StockSlip creates a `lookup` job.
3. The connector, waiting on a long poll, queries the iVend database and posts the result.
4. After 3 seconds without a result, the stored data stays, marked as not refreshed.

Offline scanning is unchanged. Panel, scanner, REST and MCP lookups should go through one resolver instead of calling `Store.LookupProductByCode` directly.

## 10. Connector API

Authenticated with a token that belongs to one connector.

| Method and path | Purpose |
|---|---|
| `POST /api/v1/connector/heartbeat` | Check the token and report the version (built) |
| `POST /api/v1/connector/{entity}` | Bulk upsert: `warehouses`, `suppliers`, `products`, `barcodes`, `prices`, `stock`. Up to 500 records (built, see the developer guide) |
| `GET /api/v1/connector/jobs?wait=25` | Long poll and claim jobs (not built) |
| `POST /api/v1/connector/jobs/{id}/result` | `exported` or `failed`, or lookup data (not built) |

Jobs claimed but not reported within 5 minutes return to `pending`. Repeating a request is harmless.

## 11. Data model

Built in `internal/db/migrations/009_connectors.sql` and `010_one_connector.sql`:
- `connectors` (one per workspace), `external_links` and `product_barcodes`.
- Quantities are `NUMERIC(14,3)`, handled in Go by `models.Qty`.
- Barcodes are optional; non-empty ones are unique per workspace.

ERP credentials stay in the connector and are not stored in StockSlip.

Still needed:
- `sync_jobs`, a queue for document export and live lookup.
- `documents.source_document_id`, to link Goods In to its Purchase Order.
- A schema version table. Today every migration file runs at each start.

## 12. Needed from an iVend 6.6 installation

1. The database schema for warehouses, vendors, products, product groups, barcodes, price lists and stock (for example a *Generate Scripts* file from SQL Server Management Studio), with a few sample rows. Remove customer and staff data.
2. The SQL Server version.
3. Confirmation that a downloaded Goods In CSV imports, and a count import file if one exists.
