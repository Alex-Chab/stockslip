# StockSlip MCP Server & OAuth 2.1 Integration Guide

StockSlip includes a built-in **Streamable HTTP Model Context Protocol (MCP)** server (`POST /mcp`, `GET /mcp`, `DELETE /mcp`) and a spec-compliant **OAuth 2.1 Authorization Server** so sales-floor associates, warehouse managers, and engineers can query live stock, check size/color variants, and draft Purchase Orders directly inside **ChatGPT**, **Claude**, **Claude Code**, and **Codex**.

- **MCP Endpoint:** `https://stockslip.app/mcp`
- **Protocol Versions:** `2025-11-25`, `2025-06-18`, `2025-03-26` (JSON-RPC 2.0 over Streamable HTTP, no JSON-RPC batching). The `2026-07-28` revision is not implemented; such requests get HTTP 400 so that clients supporting both can fall back to `initialize`.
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
- **ChatGPT:** `https://chatgpt.com/connector_platform_oauth_redirect`, or a per-connection `https://chatgpt.com/connector/oauth/{callback_id}` registered through DCR or CIMD
- **Claude.ai / Claude Desktop:** `https://claude.ai/api/mcp/auth_callback`
- **Claude Code / local CLI:** port-agnostic loopback redirects (`http://127.0.0.1:<port>/...` and `http://localhost:<port>/...`)
- **Other clients:** redirect URIs from Dynamic Client Registration or an HTTPS Client ID Metadata Document

The server issues tokens to public clients only (`token_endpoint_auth_method: none`), advertises `offline_access`, and rejects a `resource` parameter that does not name this server. Workspace sign-in policies (admin MFA, Google Sign-In restrictions) also apply to the consent screen.

### Automatic Workspace, Warehouse & Price Scoping
Every MCP tool call executes as the authenticated `(account_id, user_id)` chosen on the consent screen (or bound to a static `ss_live_...` API Key):
- Tenant isolation is strictly enforced on every query and mutation.
- `standard` users can only inspect or mutate their single assigned warehouse.
- `ScannerPermissions` from the user's User Group are enforced on every tool response (e.g., `cost_price` is never leaked when `show_cost_price` is `false`; `sell_price` is omitted when `show_sales_price` is `false`).
- Admin-only tools (`update_product_price`, `create_supplier`) require the `admin` role.
- A **Read Only** API key can call read tools only.
- Users with no assigned warehouse can call only `get_store_context`.

---

## 2. Connecting ChatGPT (Custom MCP Server)

> **Public HTTPS required:** ChatGPT connects from OpenAI's cloud, so `http://localhost:8080/mcp` cannot be reached directly.

**Availability** (per [OpenAI's help article](https://help.openai.com/en/articles/12584461), checked 2026-11-29): web only; Pro accounts get read/fetch tools only; write tools need Business or Enterprise/Edu. In Business workspaces only admins and owners can add custom MCP servers; Enterprise/Edu admins can grant the **Create plugins with MCPs** permission. Developer mode does not need to be turned on first.

1. Open <https://chatgpt.com/plugins>, select **+**, then **Add custom MCP server**.
2. Enter the name `StockSlip` and a short description.
3. Under **Connection**, enter `https://stockslip.app/mcp`.
4. Choose **OAuth** authentication. No client ID or secret is needed. ChatGPT does not accept static API keys.
5. Select **I understand and want to continue**, then **Create as a plugin**, and review the discovered tools.
6. Install the plugin, sign in to StockSlip, pick the workspace, and click **Approve & Connect**.
7. Start a new chat, type **@**, and select **StockSlip**.

After tool changes are deployed, open the plugin, select **Refresh**, and start a new chat.

### Testing from the OpenAI API

In the [API Playground](https://platform.openai.com/playground), choose **Tools → Add → MCP Server**. With the Responses API:

```bash
export OPENAI_MODEL="<a model that supports the MCP tool>"
curl -sS https://api.openai.com/v1/responses \
  -H "Authorization: Bearer $OPENAI_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "'"$OPENAI_MODEL"'",
    "input": "Which products are low on stock?",
    "tools": [{
      "type": "mcp",
      "server_label": "stockslip",
      "server_url": "https://stockslip.app/mcp",
      "authorization": "'"$STOCKSLIP_TOKEN"'",
      "allowed_tools": ["get_store_context", "search_catalog"],
      "require_approval": "never"
    }]
  }'
```

`authorization` is sent to StockSlip as the Bearer token and must be included in every request. Use a **Read Only** API key. With `require_approval` omitted, each call returns an `mcp_approval_request` to approve.

### Codex CLI

```bash
codex mcp add stockslip --url https://stockslip.app/mcp
codex mcp login stockslip
```

### Example Sales-Floor & Operations Prompts

- *"Do we have Cotton Crew T-Shirt in Navy L? If it's out of stock at Main Warehouse, where else do we have it?"*
- *"Show me a size and color availability table for Cotton Crew T-Shirt."*
- *"Check the price and warehouse stock for barcode `4006381440042`."*
- *"Which Apparel items are currently low on stock in Main Warehouse?"*
- *"Create a draft Purchase Order for Main Warehouse with supplier Acme Apparel Supply and scan 25 units of `SKU-2001-NVY-L`."*

---

## 3. Connecting Claude.ai & Claude Desktop (Custom Connector)

> **Public HTTPS on port 443 required:** remote connectors connect from Anthropic's cloud.

1. Open **Customize → Connectors**, click **+ Add**, then **Add custom connector**. On Team and Enterprise plans an owner first adds it under **Organization settings → Connectors** (**Add → Custom → Web**).
2. Enter the name `StockSlip` and the URL `https://stockslip.app/mcp`, then click **Continue**.
3. Review the detected sign-in settings, finish adding the connector, and click **Connect** if shown.
4. Sign in to StockSlip, choose your workspace, and click **Approve & Connect**.
5. In a chat, enable **StockSlip** from **+ → Connectors**. Free plans are limited to one custom connector.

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
| 1 | `get_store_context` | Read-Only | *(none)* | Returns the active workspace, currency, caller role, allowed warehouses, and scanner permissions. |
| 2 | `check_product_price_and_stock` | Read-Only | `code`, `warehouse_id?` | Exact SKU/barcode lookup returning size, color, permitted prices, warehouse stock, and sibling variants. |
| 3 | `find_product_variants` | Read-Only | `query`, `warehouse_id?` | Color x Size availability matrix across allowed warehouses for a product name, SKU, or barcode. |
| 4 | `search_catalog` | Read-Only | `query?`, `category?`, `size?`, `color?`, `warehouse_id?`, `in_stock_only?`, `low_stock_only?`, `min_price?`, `max_price?`, `limit?` | Filtered product search for sales-floor recommendations and restock triage. |
| 5 | `get_warehouse_summary` | Read-Only | `warehouse_id?` | Dashboard KPIs: product count, low stock, open POs, draft Goods In, open counts. |
| 6 | `list_batches` | Read-Only | `batch_type`, `warehouse_id?`, `status?` | Lists Purchase Orders, Goods In batches, or Inventory Counts within allowed warehouses. |
| 7 | `get_batch_details` | Read-Only | `batch_type`, `batch_id` | Line items, quantities, and totals for a PO, Goods In batch, or Inventory Count. |
| 8 | `create_batch` | Write | `batch_type`, `warehouse_id?`, `price_type?`, `supplier?`, `reference?`, `location?`, `notes?` | Creates a draft Purchase Order, draft Goods In batch, or open Inventory Count. |
| 9 | `scan_batch_item` | Write | `batch_type`, `batch_id`, `code`, `qty?` | Adds a SKU or barcode to a draft PO, draft Goods In batch, or open Inventory Count. |
| 10 | `submit_purchase_order` | Destructive | `batch_id` | Moves a draft Purchase Order to submitted. |
| 11 | `post_goods_in` | Destructive | `batch_id` | Posts a draft Goods In batch and increments live warehouse stock. |
| 12 | `apply_inventory_count` | Destructive | `count_id` | Applies an open Inventory Count, overwriting warehouse stock with counted quantities. |
| 13 | `create_product` | Write | `sku`, `name`, `barcode?`, `category?`, `size?`, `color?`, `unit?`, `cost_price?`, `sell_price?`, `stock_qty?`, `min_stock?`, `warehouse_id?` | Creates a new SKU, including optional size, color, and initial stock. |
| 14 | `update_product_price` | Destructive (Admin) | `price_type`, `amount`, `code or product_id` | Overwrites a sales or cost price (admin only). |
| 15 | `list_suppliers` | Read-Only | `query?` | Lists workspace suppliers. |
| 16 | `create_supplier` | Write (Admin) | `code`, `name`, `email?`, `phone?`, `address?`, `notes?` | Creates a supplier record (admin only). |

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

---

## 7. Testing with MCP Inspector

```bash
npx @modelcontextprotocol/inspector@latest
```

Choose **Streamable HTTP**, enter `https://stockslip.app/mcp`, and sign in with OAuth or add an `Authorization: Bearer ss_live_...` header.
