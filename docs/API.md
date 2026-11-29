# StockSlip REST API (`/api/v1/*`)

StockSlip provides a multi-tenant JSON REST API for integrating ERPs, e-commerce storefronts, warehouse automations, and custom barcode scanners.

- **Interactive Developer Portal:** `GET /docs`
- **Live OpenAPI 3.1.0 Spec:** `GET /api/v1/openapi.json`
- **Base URL:** `https://stockslip.app/api/v1`

---

## 1. Authentication

Every `/api/v1/*` endpoint requires an `Authorization: Bearer <token>` header. Two Bearer token types are supported:

1. **Workspace API Keys (`ss_live_...`)** — Created by an Admin in **Control Panel -> Settings -> API Keys**. The raw key is displayed once upon creation and stored server-side as a SHA-256 hash.
2. **OAuth 2.1 Access Tokens** — Issued by the built-in OAuth 2.1 Authorization Server (`/oauth/authorize` + `/oauth/token`). See [MCP.md](./MCP.md) for the full OAuth 2.1 flow.

### Quickstart Verification

```bash
export STOCKSLIP_URL="https://stockslip.app"
export STOCKSLIP_TOKEN="ss_live_your_secret_key"

curl -sS "$STOCKSLIP_URL/api/v1/warehouses" \
  -H "Authorization: Bearer $STOCKSLIP_TOKEN" \
  -H "Accept: application/json"
```

---

## 2. Multi-Tenant, Warehouse & Permission Scoping

All tokens are bound to a specific `(account_id, user_id)` pair:

- **Tenant Isolation:** Requests can only read or mutate resources belonging to the token's `account_id`.
- **Roles (`admin` vs `standard`):**
  - `admin` users can manage Warehouses, Suppliers, Prices, Users, User Groups, and delete Products, and access either all warehouses (`all_warehouses = true`) or their assigned subset.
  - `standard` users are scoped to their single assigned `warehouse_id` and blocked (`403 Forbidden`) from admin-only endpoints or other warehouses.
- **User Group `ScannerPermissions`:**
  - `show_sales_price`: when `false`, `sell_price` and `sales` prices are omitted from responses.
  - `show_cost_price`: when `false`, `cost_price` and `cost` prices are omitted from responses.
  - `show_warehouse_stock`: when `false`, `stock_qty` and `warehouse_stock` are omitted from responses.
  - Module flags (`can_price_check`, `can_purchase_order`, `can_goods_in`, `can_stock_take`) gate corresponding scanner/batch workflows.

---

## 3. Error Responses

All errors return JSON with an appropriate HTTP status code (`400`, `401`, `403`, `404`, `409`, `500`):

```json
{
  "error": "forbidden",
  "message": "Admin role required for this endpoint"
}
```

---

## 4. Endpoint Reference

### 4.1 Batches (Purchase Orders & Goods In)

| Method | Path | Access | Description |
| :--- | :--- | :--- | :--- |
| `GET` | `/api/v1/batches` | Standard+ | List batches. Optional query params: `doc_type` (`purchase_order` \| `goods_in`), `warehouse_id`. |
| `POST` | `/api/v1/batches` | Standard+ | Create a new `draft` Purchase Order or Goods In batch. |
| `GET` | `/api/v1/batches/{id}` | Standard+ | Fetch batch header, totals, and scanned `lines`. |
| `POST` | `/api/v1/batches/{id}/scan` | Standard+ | Scan/add a barcode or SKU (`{"code": "...", "qty": 1}`) into a draft batch. |
| `PUT` | `/api/v1/batches/{id}/lines/{lineId}` | Standard+ | Set exact line `qty` (`0` deletes the line). |
| `POST` | `/api/v1/batches/{id}/submit` | Standard+ | Submit a draft Purchase Order (`draft` -> `submitted`). |
| `POST` | `/api/v1/batches/{id}/post` | Standard+ | Post a draft Goods In batch (`draft` -> `posted`) and atomically increment `warehouse_stock`. |

#### Example: Create Goods In, Scan Barcode, and Post Stock

```bash
# 1. Create a draft Goods In batch
BATCH_ID=$(curl -sS -X POST "$STOCKSLIP_URL/api/v1/batches" \
  -H "Authorization: Bearer $STOCKSLIP_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "doc_type": "goods_in",
    "warehouse_id": 1,
    "price_type": "cost",
    "supplier": "Acme Apparel Supply",
    "reference": "ASN-4021",
    "notes": "Spring delivery pallet #1"
  }' | jq -r '.id')

# 2. Scan product barcode into the batch
curl -sS -X POST "$STOCKSLIP_URL/api/v1/batches/${BATCH_ID}/scan" \
  -H "Authorization: Bearer $STOCKSLIP_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"code": "4006381440042", "qty": 12}'

# 3. Post the Goods In batch to update warehouse stock
curl -sS -X POST "$STOCKSLIP_URL/api/v1/batches/${BATCH_ID}/post" \
  -H "Authorization: Bearer $STOCKSLIP_TOKEN"
```

---

### 4.2 Inventory Counts (Stock Take)

| Method | Path | Access | Description |
| :--- | :--- | :--- | :--- |
| `GET` | `/api/v1/counts` | Standard+ | List inventory count sessions. Optional query: `warehouse_id`. |
| `POST` | `/api/v1/counts` | Standard+ | Create an `open` inventory count (`warehouse_id`, `location`, `notes`). |
| `GET` | `/api/v1/counts/{id}` | Standard+ | Fetch count details, `system_qty`, `counted_qty`, and `variance` per line. |
| `POST` | `/api/v1/counts/{id}/scan` | Standard+ | Scan barcode/SKU (`{"code": "...", "qty": 1}`) into an open count. |
| `PUT` | `/api/v1/counts/{id}/lines/{lineId}` | Standard+ | Set exact `counted_qty` on a count line. |
| `POST` | `/api/v1/counts/{id}/apply` | Standard+ | Apply count (`open` -> `applied`) and reconcile `warehouse_stock` to counted quantities. |

---

### 4.3 Products, Size/Color Variants & Prices

Products support optional `size` and `color` attributes so apparel and multi-variant catalogs can be queried together.

| Method | Path | Access | Description |
| :--- | :--- | :--- | :--- |
| `GET` | `/api/v1/products` | Standard+ | List or search products (`?q=...&warehouse_id=...`). |
| `POST` | `/api/v1/products` | Standard+ | Create a product (including `size` & `color`). |
| `GET` | `/api/v1/products/lookup` | Standard+ | Exact lookup by `?code=<barcode-or-sku>&warehouse_id=<id>`; returns `product` + sibling `variants`. |
| `PUT` | `/api/v1/products/{id}` | Standard+ | Update product fields (including `size` & `color`). |
| `DELETE` | `/api/v1/products/{id}` | **Admin** | Delete a product. |
| `GET` | `/api/v1/products/{id}/prices` | Standard+ | Get `sales` and `cost` prices permitted by caller's `ScannerPermissions`. |
| `PUT` | `/api/v1/products/{id}/prices/{priceType}` | **Admin** | Upsert `sales` or `cost` price (`{"amount": 19.99}`), keeping `product_prices` and `products` synchronized. |

#### Example: Look Up a Product and Its Size/Color Variants

```bash
curl -sS "$STOCKSLIP_URL/api/v1/products/lookup?code=4006381440042&warehouse_id=1" \
  -H "Authorization: Bearer $STOCKSLIP_TOKEN"
```

#### Example: Create a Product Variant & Update Sales Price

```bash
curl -sS -X POST "$STOCKSLIP_URL/api/v1/products" \
  -H "Authorization: Bearer $STOCKSLIP_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "product_id": "SKU-2001-NVY-L",
    "barcode": "4006381440042",
    "name": "Cotton Crew T-Shirt",
    "category": "Apparel",
    "size": "L",
    "color": "Navy",
    "unit": "pcs",
    "cost_price": 8.50,
    "sell_price": 19.99,
    "min_stock": 5
  }'

curl -sS -X PUT "$STOCKSLIP_URL/api/v1/products/1/prices/sales" \
  -H "Authorization: Bearer $STOCKSLIP_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"amount": 21.99}'
```

---

### 4.4 Warehouses

| Method | Path | Access | Description |
| :--- | :--- | :--- | :--- |
| `GET` | `/api/v1/warehouses` | Standard+ | List warehouses accessible to the authenticated user. |
| `POST` | `/api/v1/warehouses` | **Admin** | Create a warehouse (`code`, `name`, `address`). |
| `PUT` | `/api/v1/warehouses/{id}` | **Admin** | Update warehouse metadata. |
| `DELETE` | `/api/v1/warehouses/{id}` | **Admin** | Delete a non-default warehouse. |

```bash
curl -sS -X POST "$STOCKSLIP_URL/api/v1/warehouses" \
  -H "Authorization: Bearer $STOCKSLIP_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"code": "WH-EAST", "name": "East Distribution", "address": "42 Harbor Rd"}'
```

---

### 4.5 Suppliers

| Method | Path | Access | Description |
| :--- | :--- | :--- | :--- |
| `GET` | `/api/v1/suppliers` | Standard+ | List tenant suppliers. |
| `POST` | `/api/v1/suppliers` | **Admin** | Create a supplier (`code`, `name`, `email`, `phone`, `address`, `notes`). |
| `PUT` | `/api/v1/suppliers/{id}` | **Admin** | Update a supplier. |
| `DELETE` | `/api/v1/suppliers/{id}` | **Admin** | Delete a supplier. |

```bash
curl -sS -X POST "$STOCKSLIP_URL/api/v1/suppliers" \
  -H "Authorization: Bearer $STOCKSLIP_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"code": "SUP-ACME", "name": "Acme Apparel Supply", "email": "orders@acme.example"}'
```

---

### 4.6 Users & User Groups (Admin Only)

| Method | Path | Access | Description |
| :--- | :--- | :--- | :--- |
| `GET` | `/api/v1/users` | **Admin** | List workspace members with roles, warehouses, and user groups. |
| `POST` | `/api/v1/users` | **Admin** | Add or create a workspace user (`admin` or `standard`). |
| `PUT` | `/api/v1/users/{id}` | **Admin** | Update a member's role, warehouse access, or user group. |
| `DELETE` | `/api/v1/users/{id}` | **Admin** | Remove a user from the workspace. |
| `GET` | `/api/v1/user-groups` | **Admin** | List scanner permission groups. |
| `POST` | `/api/v1/user-groups` | **Admin** | Create a user group with module & price visibility flags. |
| `PUT` | `/api/v1/user-groups/{id}` | **Admin** | Update a user group's permissions. |
| `DELETE` | `/api/v1/user-groups/{id}` | **Admin** | Delete a non-default user group. |

```bash
curl -sS -X POST "$STOCKSLIP_URL/api/v1/users" \
  -H "Authorization: Bearer $STOCKSLIP_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "email": "associate@store.example",
    "full_name": "Jordan Lee",
    "password": "ChangeMe123!",
    "role": "standard",
    "warehouse_id": 1,
    "user_group_id": 1
  }'
```

---

## 5. OpenAPI 3.1 Specification

Fetch the live OpenAPI 3.1.0 document directly from any running StockSlip instance:

```bash
curl -sS "$STOCKSLIP_URL/api/v1/openapi.json" -o stockslip-openapi.json
```

You can import `stockslip-openapi.json` into Postman, Insomnia, Bruno, or code generators (`openapi-typescript`, `oapi-codegen`).
