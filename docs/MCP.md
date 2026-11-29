# StockSlip MCP Server & OAuth 2.1 Integration Guide

StockSlip includes a built-in **Streamable HTTP Model Context Protocol (MCP)** server (`POST /mcp`, `GET /mcp`, `DELETE /mcp`) and a spec-compliant **OAuth 2.1 Authorization Server** so sales-floor associates, warehouse managers, and engineers can query live stock, check size/color variants, and draft Purchase Orders directly inside **ChatGPT** and **Claude Code**.

- **MCP Endpoint:** `https://stockslip.app/mcp`
- **Protocol Version:** `2025-03-26` (JSON-RPC 2.0 over Streamable HTTP)
- **Interactive Web Guide:** `https://stockslip.app/docs#mcp`

---

## 1. OAuth 2.1 Discovery & Security Model

When an unauthenticated MCP client calls `/mcp`, StockSlip responds with `401 Unauthorized` and a `WWW-Authenticate` header pointing to the Protected Resource Metadata:

```http
WWW-Authenticate: Bearer resource_metadata="https://stockslip.app/.well-known/oauth-protected-resource", scope="mcp:tools"
```

### Built-in OAuth 2.1 Endpoints

| Endpoint | Standard | Purpose |
| :--- | :--- | :--- |
| `GET /.well-known/oauth-protected-resource` | RFC 9728 | Declares `/mcp` as a protected resource and links to the authorization server. |
| `GET /.well-known/oauth-authorization-server` | RFC 8414 | Publishes `issuer`, `authorization_endpoint`, `token_endpoint`, `registration_endpoint`, `S256` PKCE support, and CIMD support. |
| `POST /oauth/register` | RFC 7591 | Dynamic Client Registration (DCR) for ChatGPT, Claude Code, and MCP clients. |
| `GET` / `POST /oauth/authorize` | OAuth 2.1 + RFC 9207 | Authenticates the StockSlip user, renders the **Workspace Account picker** consent screen, and returns `code`, `state`, and `iss`. |
| `POST /oauth/token` | OAuth 2.1 | Verifies PKCE `S256` `code_verifier` (or rotates `refresh_token`) and issues opaque Bearer access tokens (1h) + refresh tokens (30d). |

### Supported Redirect URIs
- **ChatGPT:** `https://chatgpt.com/connector_platform_oauth_redirect`
- **Claude.ai:** `https://claude.ai/api/mcp/auth_callback`
- **Claude Code / Local CLI:** Port-agnostic loopback redirects (`http://127.0.0.1:<port>/...` and `http://localhost:<port>/...`)
- **DCR & CIMD:** Dynamically registered redirect URIs and HTTPS Client ID Metadata Documents.

### Automatic Workspace, Warehouse & Price Scoping
Every MCP tool call executes as the authenticated `(account_id, user_id)` chosen on the consent screen (or bound to a static `ss_live_...` API Key):
- Tenant isolation is strictly enforced on every query and mutation.
- `standard` users can only inspect or mutate their single assigned warehouse.
- `ScannerPermissions` from the user's User Group are enforced on every tool response (e.g., `cost_price` is never leaked when `show_cost_price` is `false`; `sell_price` is omitted when `show_sales_price` is `false`).
- Admin-only tools (`update_product_price`, `create_supplier`) require the `admin` role.

---

## 2. Connecting ChatGPT (Custom MCP Connector)

> **Public HTTPS required:** ChatGPT connects from OpenAI's cloud, so `http://localhost:8080/mcp` cannot be reached directly. Deploy StockSlip behind HTTPS or expose it via an HTTPS tunnel (e.g. `ngrok` or Cloudflare Tunnel).

1. **Enable Developer Mode** (Plus, Pro, Business, Enterprise, or Edu):
   - Open ChatGPT web → click your profile → **Settings → Apps / Connectors** (or **Security and login**) → **Advanced settings** → toggle **Developer mode** ON.
2. **Add Custom MCP Server:**
   - Open **Apps / Plugins**, click **`+`** (or **Add custom MCP server** / **Create an MCP app**), and enter:
     - **Name:** `StockSlip`
     - **MCP Server URL:** `https://stockslip.app/mcp`
     - **Authentication:** `OAuth` (leave client ID/secret blank — ChatGPT uses automatic RFC 9728/8414 discovery + RFC 7591 Dynamic Client Registration).
   - Confirm **"I understand and want to continue"** and click **Create**.
3. **Install & Authenticate:**
   - Install the app, sign in to StockSlip, select the **Workspace Account** you want ChatGPT to access, and click **Approve**.
4. **Use in Chat:**
   - Enable **StockSlip** from the chat composer's tools menu. If you update StockSlip tools later, open the app settings in ChatGPT and click **Refresh**.

### Example Sales-Floor & Operations Prompts

- *"Do we have Cotton Crew T-Shirt in Navy L? If it's out of stock at Main Warehouse, where else do we have it?"*
- *"Show me a size and color availability table for Cotton Crew T-Shirt."*
- *"Check the price and warehouse stock for barcode `4006381440042`."*
- *"Which Apparel items are currently low on stock in Main Warehouse?"*
- *"Create a draft Purchase Order for Main Warehouse with supplier Acme Apparel Supply and scan 25 units of `SKU-2001-NVY-L`."*

---

## 3. Connecting Claude.ai & Claude Desktop (Custom Connector)

> **Public HTTPS required:** Remote connectors in Claude.ai and Claude Desktop connect from Anthropic's cloud and require a publicly accessible HTTPS URL.

1. Open **Claude.ai** (web/mobile) or **Claude Desktop** → **Settings → Customize → Connectors** (or **Connectors**).
2. Click **`+` / Add custom connector**.
3. Enter:
   - **Name:** `StockSlip`
   - **Server URL:** `https://stockslip.app/mcp`
4. Click **Add / Save**, complete the OAuth 2.1 browser sign-in, choose your StockSlip **Workspace**, and click **Approve**.
5. Enable **StockSlip** from the **`+` (tools)** menu inside any Claude chat.

---

## 4. Connecting Claude Code (CLI)

### Option A: OAuth 2.1 Browser Sign-In (Recommended)

Claude Code runs locally, so it works with both production HTTPS URLs and `http://localhost:8080/mcp`.

1. Register the StockSlip remote HTTP MCP server (use `--scope user` for all projects, or `--scope project` to share `.mcp.json` with your team):

```bash
claude mcp add --transport http --scope user stockslip https://stockslip.app/mcp
```

2. Start `claude` and run:

```text
/mcp
```

3. Select **stockslip** to open your default browser, sign in to StockSlip, pick a workspace, and approve access.
4. Check status anytime with `claude mcp list` (`✓ Connected`). On headless/SSH servers without a local browser, run:

```bash
claude mcp login stockslip --no-browser
```

### Option B: Static Workspace API Key (`ss_live_...`)

For CI pipelines or headless automation where browser OAuth is not available, create an API Key in **Control Panel → Settings → API Keys** and register the MCP server with a static Bearer header:

```bash
claude mcp add --transport http stockslip https://stockslip.app/mcp \
  --header "Authorization: Bearer ss_live_your_secret_key"
```

---

## 5. MCP Tools Reference (16 Tools)

All tools declare JSON Schema `inputSchema` and MCP annotations (`readOnlyHint`, `destructiveHint`).

| # | Tool Name | Mode | Key Parameters | Description |
| :- | :--- | :--- | :--- | :--- |
| 1 | `get_store_context` | Read-Only | *(none)* | Returns active workspace, currency, caller role, allowed warehouses, and `ScannerPermissions`. |
| 2 | `check_product_price_and_stock` | Read-Only | `code`, `warehouse_id?` | Exact SKU/barcode lookup returning `size`, `color`, permitted prices, warehouse stock, and sibling variants. |
| 3 | `find_product_variants` | Read-Only | `query`, `warehouse_id?` | Given a product name, SKU, or barcode, returns a Color x Size availability matrix across allowed warehouses. |
| 4 | `search_catalog` | Read-Only | `query?`, `category?`, `size?`, `color?`, `warehouse_id?`, `in_stock_only?`, `low_stock_only?`, `min_price?`, `max_price?` | Filtered catalog search for customer recommendations and low-stock triage. |
| 5 | `get_warehouse_summary` | Read-Only | `warehouse_id?` | Dashboard KPIs (total products, low-stock count, stock units, open POs, draft Goods In, open Counts). |
| 6 | `list_batches` | Read-Only | `doc_type?`, `warehouse_id?` | Lists Purchase Orders, Goods In batches, or Inventory Counts within allowed warehouses. |
| 7 | `get_batch_details` | Read-Only | `batch_type`, `id` | Returns line items, quantities, and totals for a PO, Goods In batch, or Inventory Count. |
| 8 | `create_batch` | Write | `batch_type`, `warehouse_id?`, `supplier?`, `reference?`, `notes?` | Creates a new draft Purchase Order, Goods In batch, or open Inventory Count. |
| 9 | `scan_batch_item` | Write | `batch_type`, `id`, `code`, `qty?` | Scans/adds a SKU or barcode into a draft PO, Goods In batch, or open Inventory Count. |
| 10 | `submit_purchase_order` | Write | `id` | Marks a draft Purchase Order as `submitted`. |
| 11 | `post_goods_in` | Destructive | `id` | Posts a draft Goods In batch and increments live `warehouse_stock`. |
| 12 | `apply_inventory_count` | Destructive | `id` | Finalizes an open Inventory Count and reconciles live `warehouse_stock` to counted quantities. |
| 13 | `create_product` | Write | `product_id`, `name`, `barcode?`, `category?`, `size?`, `color?`, `unit?`, `cost_price?`, `sell_price?`, `min_stock?` | Creates a new product in the workspace catalog (including `size` and `color`). |
| 14 | `update_product_price` | Write (Admin) | `product_id`, `price_type`, `amount` | Upserts `sales` or `cost` price for a product. Admin only. |
| 15 | `list_suppliers` | Read-Only | *(none)* | Lists suppliers configured in the workspace. |
| 16 | `create_supplier` | Write (Admin) | `code`, `name`, `email?`, `phone?`, `address?`, `notes?` | Creates a new supplier record. Admin only. |

---

## 6. Testing `/mcp` Directly with `curl`

You can verify JSON-RPC 2.0 `initialize` and `tools/list` using a workspace API key:

```bash
curl -sS -X POST "https://stockslip.app/mcp" \
  -H "Authorization: Bearer ss_live_your_secret_key" \
  -H "Content-Type: application/json" \
  -H "Accept: application/json, text/event-stream" \
  -d '{
    "jsonrpc": "2.0",
    "id": 1,
    "method": "tools/list",
    "params": {}
  }'
```
