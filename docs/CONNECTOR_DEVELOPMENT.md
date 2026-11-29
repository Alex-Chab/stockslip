# Building a Connector

For developers integrating another system with StockSlip. The design behind this is in [CONNECTORS.md](CONNECTORS.md). The same guide is published at `/docs/connectors`.

| Need | Use | Status |
|---|---|---|
| Send warehouses, suppliers, products, barcodes, prices and stock | Connector API | **Works today** |
| Read finished documents | REST API | **Works today**, with the limits below |
| Receive documents as jobs, live stock lookup | Connector API | Planned |

Each connector is its own module, service or web app, in any language.

## 1. Connector API

An admin connects it in the Control Panel under **Connector** and copies the token, which is shown once. A workspace has one connector. Send it as `Authorization: Bearer ssc_...`. A connector token works only on these endpoints.

| Request | Purpose |
|---|---|
| `POST /api/v1/connector/heartbeat` | Check the token and report `version`. Returns the workspace and its currency |
| `POST /api/v1/connector/warehouses` | Create or update warehouses |
| `POST /api/v1/connector/suppliers` | Create or update suppliers |
| `POST /api/v1/connector/products` | Create or update products |
| `POST /api/v1/connector/barcodes` | Set additional barcodes |
| `POST /api/v1/connector/prices` | Set sales and cost prices |
| `POST /api/v1/connector/stock` | Set stock per warehouse |

Send in the order above, because barcodes, prices and stock refer to records sent earlier.

### Record fields

| Entity | Required | Optional |
|---|---|---|
| warehouses | `external_id`; `code` and `name` when new | `address` |
| suppliers | `external_id`; `code` and `name` when new | `email`, `phone`, `address` |
| products | `external_id`; `name` when new | `sku` (default: `external_id`), `barcode`, `category`, `size`, `color`, `unit`, `min_stock` |
| barcodes | `product_external_id`, `barcode` | `unit`, `qty_per` (default 1) |
| prices | `product_external_id`, `price_type` (`sales` or `cost`), `amount` | |
| stock | `product_external_id`, `warehouse_external_id`, `qty` | |

### Request and response

Up to 500 records and 4 MB per request.

```bash
curl -sS -X POST "$BASE_URL/api/v1/connector/products" \
  -H "Authorization: Bearer $CONNECTOR_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"records":[{"external_id":"I-1001","sku":"COLA","name":"Cola Can","barcode":"5000000000001"}]}'
```

```json
{"received": 1, "created": 1, "updated": 0, "rejected": []}
```

### Behaviour

- **Create or update** by `external_id`. On the first send, an existing warehouse or supplier with the same code, or a product with the same SKU, is linked instead of duplicated.
- **An omitted optional field keeps its value.** An empty string clears `barcode`, `address`, `email`, `phone`, `size` or `color`.
- **Bad records do not stop a batch.** Each appears in `rejected` with its `index`, `external_id` and `error`. Unknown fields are rejected, so spelling mistakes show up.
- **Resending is safe.** After a 5xx response or a lost connection, send the batch again.
- **Quantities** have at most 3 decimals. Stock may be negative.
- **Barcodes** are unique in a workspace. A pack barcode with `qty_per` 12 adds 12 units for each scan.
- **Nothing is deleted** by leaving it out.

## 2. Reading finished documents

Create an API key under **Control Panel > Settings > API Keys** and send it as `Authorization: Bearer ss_live_...`. The full schema is at `/api/v1/openapi.json`.

| Task | Request |
|---|---|
| List documents | `GET /api/v1/batches?doc_type=&warehouse_id=` |
| Document with lines | `GET /api/v1/batches/{id}` |
| List counts | `GET /api/v1/counts?warehouse_id=` |
| Count with lines | `GET /api/v1/counts/{id}` |
| List products | `GET /api/v1/products?q=&warehouse_id=` |
| Find by SKU or barcode | `GET /api/v1/products/lookup?code=` |

A Purchase Order is ready when its `status` is `submitted`, Goods In when `posted`, and a count when `applied`.

```bash
curl -sS "$BASE_URL/api/v1/batches?doc_type=goods_in" \
  -H "Authorization: Bearer $STOCKSLIP_TOKEN"
```

### Current limits

| Limit | What to do |
|---|---|
| Document lists cannot be filtered by status, and documents cannot be acknowledged | Remember which IDs you have processed |
| Documents give StockSlip IDs, not your `external_id` | Match lines on SKU (`product_id`) |
| Posting Goods In or applying a count still changes StockSlip stock | Your next stock send overwrites it |

## 3. Rules for every connector

- **The ERP owns stock and prices.** Never merge values; send the ERP's.
- **Idempotent.** Name files and external references after the StockSlip document number.
- **Report failures** with a message a shop manager can act on.
- **Keep ERP credentials in the connector**, and never send or log them.
- **Only read the ERP database.** Use a login that cannot write.

## 4. Adding a connector to the website

The pages at `/connectors` are generated from `Catalog` in `internal/connectors/catalog.go`. Add one entry with a unique `Slug`. Set `Status` to `available` only when users can use it, and add `Downloads` only for files that exist.
