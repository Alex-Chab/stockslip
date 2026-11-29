# Building a Connector

For developers integrating another system with StockSlip. The design behind this is in [CONNECTORS.md](CONNECTORS.md). The same guide is published at `/docs/connectors`.

| Approach | Status |
|---|---|
| Your own program calling the REST API | **Works today**, with the limits below |
| A connector running inside the StockSlip agent | Planned. The contract may change |

## 1. Using the REST API today

Create a key under **Control Panel > Settings > API Keys**. Keys with **read write** scope are needed for changes. Send it as `Authorization: Bearer ss_live_...`. The full schema is at `/api/v1/openapi.json`. Errors return `{"error": "..."}`.

| Task | Request | Body fields |
|---|---|---|
| List warehouses | `GET /api/v1/warehouses` | |
| Create warehouse (admin) | `POST /api/v1/warehouses` | `code`*, `name`*, `address`, `is_default` |
| List suppliers | `GET /api/v1/suppliers` | |
| Create supplier (admin) | `POST /api/v1/suppliers` | `code`*, `name`*, `email`, `phone`, `address`, `notes` |
| List products | `GET /api/v1/products?q=&warehouse_id=` | |
| Find by SKU or barcode | `GET /api/v1/products/lookup?code=` | |
| Create product | `POST /api/v1/products` | `product_id`*, `name`*, `barcode`, `category`, `size`, `color`, `unit`, `cost_price`, `sell_price`, `stock_qty`, `min_stock`, `warehouse_id` |
| Update product | `PUT /api/v1/products/{id}` | any of the above. Stock changes only when `stock_qty` is sent |
| Set a price (admin) | `PUT /api/v1/products/{id}/prices/{sales\|cost}` | `amount` |
| List documents | `GET /api/v1/batches?doc_type=&warehouse_id=` | |
| Document with lines | `GET /api/v1/batches/{id}` | |
| List counts | `GET /api/v1/counts?warehouse_id=` | |
| Count with lines | `GET /api/v1/counts/{id}` | |

\* required

### Reading finished documents

A Purchase Order is ready when its `status` is `submitted`, Goods In when `posted`, and a count when `applied`. Lists cannot be filtered by status and documents cannot be acknowledged, so your program must remember which IDs it has processed.

```bash
curl -sS "$BASE_URL/api/v1/batches?doc_type=goods_in" \
  -H "Authorization: Bearer $STOCKSLIP_TOKEN"
```

### Current limits

| Limit | What to do |
|---|---|
| No upsert or external ID | Look up by code, then create or update. Keep your own ID mapping |
| No pagination or "changed since" | Fetch the full list |
| `PUT` ignores empty text fields | A text field cannot be cleared |
| A second product with an empty `barcode` is rejected | Always send a barcode, for example the SKU |
| One barcode per product | Choose the primary barcode |
| Quantities are whole numbers | Round or reject decimals |

## 2. Agent connectors (planned)

A connector will implement `Connector` and any of `CatalogSource`, `DocumentSink` and `LiveLookup` (see [CONNECTORS.md](CONNECTORS.md#11-go-interfaces)).

Rules every connector must follow:
- **Idempotent.** The same job can be delivered twice. Name files and external references after the StockSlip document number.
- **The ERP owns stock and prices.** Never merge values; copy the ERP's.
- **Never delete** records because they are missing from a sync.
- **Report failures** with a message a shop manager can act on.
- **Keep ERP credentials on site** where possible, and never log them.
- **Declare only what works.** An unsupported capability is not implemented, not faked.

## 3. Adding a connector to the website

The pages at `/connectors` are generated from `Catalog` in `internal/connectors/catalog.go`. Add one entry with a unique `Slug`. Set `Status` to `available` only when users can use it, and add `Downloads` only for files that exist.
