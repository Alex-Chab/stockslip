package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	"inventory-saas/internal/db"
	"inventory-saas/internal/models"
)

// mcpProtocolVersions lists the supported MCP revisions, newest first.
var mcpProtocolVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26"}

// negotiateMCPProtocolVersion echoes a supported client version, otherwise
// offers the newest one this server implements.
func negotiateMCPProtocolVersion(requested string) string {
	if slices.Contains(mcpProtocolVersions, requested) {
		return requested
	}
	return mcpProtocolVersions[0]
}

// registerMCPRoutes mounts the Streamable HTTP MCP JSON-RPC 2.0 endpoint (/mcp).
func (s *Server) registerMCPRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /mcp", s.handleMCPPost)
	mux.HandleFunc("GET /mcp", s.handleMCPGet)
	mux.HandleFunc("DELETE /mcp", s.handleMCPDelete)
	mux.HandleFunc("OPTIONS /mcp", s.handleOAuthCORS)
}

type mcpIdentity struct {
	UserID            int64
	AccountID         int64
	User              *models.User
	Account           *models.Account
	AllowedWarehouses []models.Warehouse
	Perms             models.ScannerPermissions
	Scope             string
	AuthMethod        string // "oauth" or "api_key"
}

func (id *mcpIdentity) allowedWarehouseIDs() []int64 {
	ids := make([]int64, 0, len(id.AllowedWarehouses))
	for _, w := range id.AllowedWarehouses {
		ids = append(ids, w.ID)
	}
	return ids
}

func (id *mcpIdentity) canAccessWarehouse(whID int64) bool {
	for _, w := range id.AllowedWarehouses {
		if w.ID == whID {
			return true
		}
	}
	return false
}

func (id *mcpIdentity) warehouseName(whID int64) string {
	for _, w := range id.AllowedWarehouses {
		if w.ID == whID {
			return w.Name
		}
	}
	return ""
}

func (id *mcpIdentity) resolveWarehouse(requestedID int64) (int64, string, error) {
	if requestedID > 0 {
		if !id.canAccessWarehouse(requestedID) {
			return 0, "", fmt.Errorf("warehouse %d is not accessible to your account", requestedID)
		}
		return requestedID, id.warehouseName(requestedID), nil
	}
	if len(id.AllowedWarehouses) == 0 {
		return 0, "", errors.New("no warehouses are assigned to your user")
	}
	return id.AllowedWarehouses[0].ID, id.AllowedWarehouses[0].Name, nil
}

// resolveMCPIdentity authenticates the MCP Bearer token via OAuth 2.1 access
// tokens or static StockSlip API keys (ss_live_...) and loads the user's
// tenant membership, allowed warehouses, and ScannerPermissions.
func (s *Server) resolveMCPIdentity(r *http.Request) (*mcpIdentity, error) {
	if s.Store == nil {
		return nil, errors.New("database store unavailable")
	}
	rawToken, ok := extractBearerToken(r.Header.Get("Authorization"))
	if !ok {
		return nil, errors.New("missing bearer token")
	}

	ctx := r.Context()
	var userID, accountID int64
	var scope, authMethod string

	if uid, aid, sc, _, err := s.ValidateOAuthBearer(ctx, rawToken); err == nil && uid > 0 && aid > 0 {
		userID, accountID, scope, authMethod = uid, aid, sc, "oauth"
	} else if uid, aid, sc, found, err := s.Store.LookupAPIKeyForMCP(ctx, sha256Hex(rawToken)); err == nil && found && uid > 0 && aid > 0 {
		userID, accountID, scope, authMethod = uid, aid, sc, "api_key"
	} else {
		return nil, errors.New("invalid or expired bearer token")
	}

	acc, err := s.Store.GetAccountMembershipByID(ctx, accountID, userID)
	if err != nil || acc == nil {
		return nil, errors.New("workspace membership not found")
	}
	user, err := s.Store.GetUserBasicByID(ctx, userID)
	if err != nil || user == nil {
		return nil, errors.New("user not found")
	}
	whs, err := s.Store.ListAllowedWarehouses(ctx, accountID, userID)
	if err != nil {
		return nil, err
	}
	perms := models.FullScannerPermissions()
	if !acc.IsAdmin() {
		if p, err := s.Store.GetScannerPermissionsForUser(ctx, accountID, userID); err == nil {
			perms = p
		}
	}

	return &mcpIdentity{
		UserID:            userID,
		AccountID:         accountID,
		User:              user,
		Account:           acc,
		AllowedWarehouses: whs,
		Perms:             perms,
		Scope:             scope,
		AuthMethod:        authMethod,
	}, nil
}

func extractBearerToken(authHeader string) (string, bool) {
	parts := strings.SplitN(strings.TrimSpace(authHeader), " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return "", false
	}
	tok := strings.TrimSpace(parts[1])
	if tok == "" {
		return "", false
	}
	return tok, true
}

func (s *Server) writeMCPUnauthorized(w http.ResponseWriter, r *http.Request) {
	setOAuthCORSHeaders(w)
	base := s.requestBaseURL(r)
	w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource", scope="%s"`, base, oauthDefaultScope))
	writeOAuthJSON(w, http.StatusUnauthorized, map[string]string{
		"error":             "unauthorized",
		"error_description": "Valid Bearer token required",
	})
}

func (s *Server) handleMCPGet(w http.ResponseWriter, r *http.Request) {
	setOAuthCORSHeaders(w)
	if _, err := s.resolveMCPIdentity(r); err != nil {
		s.writeMCPUnauthorized(w, r)
		return
	}
	w.Header().Set("Allow", "POST, DELETE")
	http.Error(w, "Server does not offer an unsolicited SSE stream on GET /mcp; use POST /mcp", http.StatusMethodNotAllowed)
}

func (s *Server) handleMCPDelete(w http.ResponseWriter, r *http.Request) {
	setOAuthCORSHeaders(w)
	if _, err := s.resolveMCPIdentity(r); err != nil {
		s.writeMCPUnauthorized(w, r)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- JSON-RPC 2.0 Types ---

type jsonRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type jsonRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type jsonRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *jsonRPCError   `json:"error,omitempty"`
}

type mcpToolAnnotations struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    bool   `json:"readOnlyHint"`
	DestructiveHint bool   `json:"destructiveHint"`
	IdempotentHint  bool   `json:"idempotentHint"`
	OpenWorldHint   bool   `json:"openWorldHint"`
}

type mcpToolDefinition struct {
	Name            string              `json:"name"`
	Title           string              `json:"title"`
	Description     string              `json:"description"`
	InputSchema     map[string]any      `json:"inputSchema"`
	Annotations     mcpToolAnnotations  `json:"annotations"`
	SecuritySchemes []mcpSecurityScheme `json:"securitySchemes"`
}

type mcpSecurityScheme struct {
	Type   string   `json:"type"`
	Scopes []string `json:"scopes"`
}

type mcpTextContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type mcpCallToolResult struct {
	Content []mcpTextContent `json:"content"`
	IsError bool             `json:"isError,omitempty"`
}

func (s *Server) handleMCPPost(w http.ResponseWriter, r *http.Request) {
	setOAuthCORSHeaders(w)
	ident, err := s.resolveMCPIdentity(r)
	if err != nil {
		s.writeMCPUnauthorized(w, r)
		return
	}

	var req jsonRPCRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSONRPC(w, jsonRPCResponse{
			JSONRPC: "2.0",
			Error:   &jsonRPCError{Code: -32700, Message: "Parse error: invalid JSON"},
		})
		return
	}
	if req.JSONRPC == "" {
		req.JSONRPC = "2.0"
	}

	// An unknown MCP-Protocol-Version must get HTTP 400. Clients that speak a
	// newer, stateless revision then fall back to initialize.
	if v := r.Header.Get("MCP-Protocol-Version"); v != "" && req.Method != "initialize" && !slices.Contains(mcpProtocolVersions, v) {
		writeOAuthJSON(w, http.StatusBadRequest, jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &jsonRPCError{Code: -32600, Message: "Unsupported MCP-Protocol-Version; supported: " + strings.Join(mcpProtocolVersions, ", ")},
		})
		return
	}

	// JSON-RPC notifications have no id (or are notifications/*).
	if len(req.ID) == 0 || string(req.ID) == "null" || strings.HasPrefix(req.Method, "notifications/") {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	resp := s.dispatchMCPMethod(r.Context(), ident, req)
	writeJSONRPC(w, resp)
}

func (s *Server) dispatchMCPMethod(ctx context.Context, ident *mcpIdentity, req jsonRPCRequest) jsonRPCResponse {
	switch req.Method {
	case "initialize":
		var initParams struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &initParams)
		return jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": negotiateMCPProtocolVersion(initParams.ProtocolVersion),
				"capabilities": map[string]any{
					"tools": map[string]any{
						"listChanged": false,
					},
				},
				"serverInfo": map[string]any{
					"name":    "stockslip-mcp",
					"version": "1.0.0",
				},
				"instructions": "StockSlip multi-tenant inventory & warehouse MCP server. Call get_store_context first if you need workspace currency, role, or warehouse IDs. Use find_product_variants or check_product_price_and_stock for sales-floor stock and size/color availability checks.",
			},
		}

	case "ping":
		return jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{},
		}

	case "tools/list":
		return jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": mcpToolDefinitions(),
			},
		}

	case "tools/call":
		var callParams struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if len(req.Params) > 0 {
			if err := json.Unmarshal(req.Params, &callParams); err != nil {
				return jsonRPCResponse{
					JSONRPC: "2.0",
					ID:      req.ID,
					Error:   &jsonRPCError{Code: -32602, Message: "Invalid params"},
				}
			}
		}
		if callParams.Arguments == nil {
			callParams.Arguments = map[string]any{}
		}
		res := s.executeMCPTool(ctx, ident, callParams.Name, callParams.Arguments)
		return jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  res,
		}

	default:
		return jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &jsonRPCError{Code: -32601, Message: fmt.Sprintf("Method not found: %s", req.Method)},
		}
	}
}

func writeJSONRPC(w http.ResponseWriter, resp jsonRPCResponse) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(resp)
}

func mcpToolOK(payload any) mcpCallToolResult {
	b, _ := json.MarshalIndent(payload, "", "  ")
	return mcpCallToolResult{
		Content: []mcpTextContent{{Type: "text", Text: string(b)}},
	}
}

func mcpToolErr(msg string) mcpCallToolResult {
	return mcpCallToolResult{
		Content: []mcpTextContent{{Type: "text", Text: msg}},
		IsError: true,
	}
}

// --- Tool Catalog (16 Sales-Floor & Warehouse Operations Tools) ---

func mcpToolDefinitions() []mcpToolDefinition {
	ro := func(title string) mcpToolAnnotations {
		return mcpToolAnnotations{Title: title, ReadOnlyHint: true, DestructiveHint: false, IdempotentHint: true, OpenWorldHint: false}
	}
	wr := func(title string) mcpToolAnnotations {
		return mcpToolAnnotations{Title: title, ReadOnlyHint: false, DestructiveHint: false, IdempotentHint: false, OpenWorldHint: false}
	}
	destr := func(title string) mcpToolAnnotations {
		return mcpToolAnnotations{Title: title, ReadOnlyHint: false, DestructiveHint: true, IdempotentHint: false, OpenWorldHint: false}
	}

	tools := []mcpToolDefinition{
		{
			Name:        "get_store_context",
			Description: "Returns the authenticated StockSlip workspace account, currency, user role, allowed warehouses, and scanner/price visibility permissions.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
			Annotations: ro("Get Store Context"),
		},
		{
			Name:        "check_product_price_and_stock",
			Description: "Looks up a product by exact SKU or barcode, returning size, color, price (respecting user permissions), warehouse stock breakdown, and sibling size/color variants.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"code":         map[string]any{"type": "string", "description": "Product SKU or barcode"},
					"warehouse_id": map[string]any{"type": "integer", "description": "Optional warehouse ID to focus stock check on"},
				},
				"required": []string{"code"},
			},
			Annotations: ro("Check Product Price & Stock"),
		},
		{
			Name:        "find_product_variants",
			Description: "Finds all color and size variants of a product given a product name, SKU, or barcode, returning a Color x Size availability matrix with stock per allowed warehouse.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query":        map[string]any{"type": "string", "description": "Product name, SKU, or barcode"},
					"warehouse_id": map[string]any{"type": "integer", "description": "Optional warehouse ID to filter/highlight"},
				},
				"required": []string{"query"},
			},
			Annotations: ro("Find Product Variants"),
		},
		{
			Name:        "search_catalog",
			Description: "Searches the product catalog with optional filters for text query, category, size, color, warehouse, stock status, and price range.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query":          map[string]any{"type": "string", "description": "Search text matching SKU, barcode, name, category, size, or color"},
					"category":       map[string]any{"type": "string", "description": "Filter by category (case-insensitive)"},
					"size":           map[string]any{"type": "string", "description": "Filter by size (case-insensitive)"},
					"color":          map[string]any{"type": "string", "description": "Filter by color (case-insensitive)"},
					"warehouse_id":   map[string]any{"type": "integer", "description": "Optional warehouse ID"},
					"in_stock_only":  map[string]any{"type": "boolean", "description": "Only return products with stock > 0"},
					"low_stock_only": map[string]any{"type": "boolean", "description": "Only return products with stock <= min_stock"},
					"min_price":      map[string]any{"type": "number", "description": "Minimum sales price"},
					"max_price":      map[string]any{"type": "number", "description": "Maximum sales price"},
					"limit":          map[string]any{"type": "integer", "description": "Max items to return (default 50, max 200)"},
				},
			},
			Annotations: ro("Search Catalog"),
		},
		{
			Name:        "get_warehouse_summary",
			Description: "Returns dashboard KPIs (total products, low-stock items, stock units, inventory/sales value when permitted, open POs, draft Goods In, open counts) for a warehouse or all allowed warehouses.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"warehouse_id": map[string]any{"type": "integer", "description": "Optional warehouse ID (omit for all allowed warehouses)"},
				},
			},
			Annotations: ro("Get Warehouse Summary"),
		},
		{
			Name:        "list_batches",
			Description: "Lists Purchase Orders, Goods In receipts, or Inventory Counts scoped to allowed warehouses.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"batch_type":   map[string]any{"type": "string", "enum": []string{"purchase_order", "goods_in", "inventory_count"}, "description": "Type of operational batch"},
					"warehouse_id": map[string]any{"type": "integer", "description": "Optional warehouse ID filter"},
					"status":       map[string]any{"type": "string", "description": "Optional status filter (draft, submitted, posted, open, applied)"},
				},
				"required": []string{"batch_type"},
			},
			Annotations: ro("List Batches"),
		},
		{
			Name:        "get_batch_details",
			Description: "Returns header fields, line items, and totals for a specific Purchase Order, Goods In receipt, or Inventory Count.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"batch_type": map[string]any{"type": "string", "enum": []string{"purchase_order", "goods_in", "inventory_count"}},
					"batch_id":   map[string]any{"type": "integer", "description": "Numeric ID of the document or inventory count"},
				},
				"required": []string{"batch_type", "batch_id"},
			},
			Annotations: ro("Get Batch Details"),
		},
		{
			Name:        "create_batch",
			Description: "Creates a new draft Purchase Order, draft Goods In receipt, or open Inventory Count in an allowed warehouse.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"batch_type":   map[string]any{"type": "string", "enum": []string{"purchase_order", "goods_in", "inventory_count"}},
					"warehouse_id": map[string]any{"type": "integer", "description": "Warehouse ID (defaults to first allowed warehouse)"},
					"price_type":   map[string]any{"type": "string", "enum": []string{"cost", "sales"}, "description": "Price type for PO/Goods In (default cost)"},
					"supplier":     map[string]any{"type": "string", "description": "Supplier name (for PO / Goods In)"},
					"reference":    map[string]any{"type": "string", "description": "Reference number (for PO / Goods In)"},
					"location":     map[string]any{"type": "string", "description": "Aisle/zone location (for inventory_count)"},
					"notes":        map[string]any{"type": "string", "description": "Optional notes"},
				},
				"required": []string{"batch_type"},
			},
			Annotations: wr("Create Batch"),
		},
		{
			Name:        "scan_batch_item",
			Description: "Adds or increments a product by SKU or barcode into a draft Purchase Order, draft Goods In receipt, or open Inventory Count.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"batch_type": map[string]any{"type": "string", "enum": []string{"purchase_order", "goods_in", "inventory_count"}},
					"batch_id":   map[string]any{"type": "integer", "description": "ID of the draft document or open count"},
					"code":       map[string]any{"type": "string", "description": "Product SKU or barcode"},
					"qty":        map[string]any{"type": "number", "description": "Quantity to add (default 1)"},
				},
				"required": []string{"batch_type", "batch_id", "code"},
			},
			Annotations: wr("Scan Batch Item"),
		},
		{
			Name:        "submit_purchase_order",
			Description: "Submits a draft Purchase Order (changes status from draft to submitted).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"batch_id": map[string]any{"type": "integer", "description": "Purchase Order ID"},
				},
				"required": []string{"batch_id"},
			},
			Annotations: destr("Submit Purchase Order"),
		},
		{
			Name:        "post_goods_in",
			Description: "Posts a draft Goods In receipt, atomically incrementing warehouse stock and recalculating aggregate product stock.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"batch_id": map[string]any{"type": "integer", "description": "Goods In document ID"},
				},
				"required": []string{"batch_id"},
			},
			Annotations: destr("Post Goods In"),
		},
		{
			Name:        "apply_inventory_count",
			Description: "Finalizes and applies an open Inventory Count, overwriting warehouse stock with counted quantities and closing the count.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"count_id": map[string]any{"type": "integer", "description": "Inventory Count ID"},
				},
				"required": []string{"count_id"},
			},
			Annotations: destr("Apply Inventory Count"),
		},
		{
			Name:        "create_product",
			Description: "Creates a new product SKU (including optional size and color) in the workspace catalog and initializes warehouse stock.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"sku":          map[string]any{"type": "string", "description": "Unique product SKU (product_id)"},
					"barcode":      map[string]any{"type": "string", "description": "EAN/UPC barcode"},
					"name":         map[string]any{"type": "string", "description": "Product name"},
					"category":     map[string]any{"type": "string", "description": "Product category"},
					"size":         map[string]any{"type": "string", "description": "Product size (e.g. M, L, 40L)"},
					"color":        map[string]any{"type": "string", "description": "Product color (e.g. Black, Navy)"},
					"unit":         map[string]any{"type": "string", "description": "Unit of measure (default pcs)"},
					"cost_price":   map[string]any{"type": "number", "description": "Cost price"},
					"sell_price":   map[string]any{"type": "number", "description": "Sales price"},
					"stock_qty":    map[string]any{"type": "number", "description": "Initial stock quantity"},
					"min_stock":    map[string]any{"type": "number", "description": "Low-stock alert threshold"},
					"warehouse_id": map[string]any{"type": "integer", "description": "Warehouse ID for initial stock"},
				},
				"required": []string{"sku", "name"},
			},
			Annotations: wr("Create Product"),
		},
		{
			Name:        "update_product_price",
			Description: "Admin only. Updates the sales or cost price for a product identified by SKU/barcode or numeric product ID.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"code":       map[string]any{"type": "string", "description": "Product SKU or barcode"},
					"product_id": map[string]any{"type": "integer", "description": "Numeric product primary key (alternative to code)"},
					"price_type": map[string]any{"type": "string", "enum": []string{"sales", "cost"}, "description": "Price type to update"},
					"amount":     map[string]any{"type": "number", "description": "New price amount (>= 0)"},
				},
				"required": []string{"price_type", "amount"},
			},
			Annotations: destr("Update Product Price"),
		},
		{
			Name:        "list_suppliers",
			Description: "Lists suppliers configured in the StockSlip workspace, optionally filtered by search query.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "Optional search query matching supplier code, name, or email"},
				},
			},
			Annotations: ro("List Suppliers"),
		},
		{
			Name:        "create_supplier",
			Description: "Admin only. Creates a new supplier record in the workspace.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"code":    map[string]any{"type": "string", "description": "Unique supplier code (e.g. SUP-GLOBAL)"},
					"name":    map[string]any{"type": "string", "description": "Supplier display name"},
					"email":   map[string]any{"type": "string", "description": "Contact email"},
					"phone":   map[string]any{"type": "string", "description": "Contact phone"},
					"address": map[string]any{"type": "string", "description": "Street address"},
					"notes":   map[string]any{"type": "string", "description": "Optional notes"},
				},
				"required": []string{"code", "name"},
			},
			Annotations: wr("Create Supplier"),
		},
	}
	for i := range tools {
		tools[i].Title = tools[i].Annotations.Title
		tools[i].SecuritySchemes = []mcpSecurityScheme{{Type: "oauth2", Scopes: []string{oauthDefaultScope}}}
	}
	return tools
}

func isMCPWriteTool(name string) bool {
	for _, t := range mcpToolDefinitions() {
		if t.Name == name {
			return !t.Annotations.ReadOnlyHint
		}
	}
	return false
}

// canWrite reports whether the credential may change data. OAuth consent grants
// read and write; an API key needs the "write" scope.
func (id *mcpIdentity) canWrite() bool {
	if id.AuthMethod == "oauth" {
		return true
	}
	scopes := strings.Fields(id.Scope)
	return slices.Contains(scopes, "write") || slices.Contains(scopes, "*")
}

// --- Tool Execution ---

func (s *Server) executeMCPTool(ctx context.Context, id *mcpIdentity, name string, args map[string]any) mcpCallToolResult {
	if isMCPWriteTool(name) && !id.canWrite() {
		return mcpToolErr("forbidden: this API key is read-only")
	}
	// Store queries treat an empty warehouse list as "all warehouses".
	if len(id.AllowedWarehouses) == 0 && name != "get_store_context" {
		return mcpToolErr("forbidden: no warehouses are assigned to your user")
	}
	switch name {
	case "get_store_context":
		return s.mcpGetStoreContext(id)
	case "check_product_price_and_stock":
		return s.mcpCheckProductPriceAndStock(ctx, id, args)
	case "find_product_variants":
		return s.mcpFindProductVariants(ctx, id, args)
	case "search_catalog":
		return s.mcpSearchCatalog(ctx, id, args)
	case "get_warehouse_summary":
		return s.mcpGetWarehouseSummary(ctx, id, args)
	case "list_batches":
		return s.mcpListBatches(ctx, id, args)
	case "get_batch_details":
		return s.mcpGetBatchDetails(ctx, id, args)
	case "create_batch":
		return s.mcpCreateBatch(ctx, id, args)
	case "scan_batch_item":
		return s.mcpScanBatchItem(ctx, id, args)
	case "submit_purchase_order":
		return s.mcpSubmitPurchaseOrder(ctx, id, args)
	case "post_goods_in":
		return s.mcpPostGoodsIn(ctx, id, args)
	case "apply_inventory_count":
		return s.mcpApplyInventoryCount(ctx, id, args)
	case "create_product":
		return s.mcpCreateProduct(ctx, id, args)
	case "update_product_price":
		return s.mcpUpdateProductPrice(ctx, id, args)
	case "list_suppliers":
		return s.mcpListSuppliers(ctx, id, args)
	case "create_supplier":
		return s.mcpCreateSupplier(ctx, id, args)
	default:
		return mcpToolErr(fmt.Sprintf("unknown tool: %s", name))
	}
}

func (s *Server) mcpGetStoreContext(id *mcpIdentity) mcpCallToolResult {
	whs := make([]map[string]any, 0, len(id.AllowedWarehouses))
	for _, w := range id.AllowedWarehouses {
		whs = append(whs, map[string]any{
			"id":         w.ID,
			"code":       w.Code,
			"name":       w.Name,
			"address":    w.Address,
			"is_default": w.IsDefault,
		})
	}
	return mcpToolOK(map[string]any{
		"account": map[string]any{
			"id":       id.Account.ID,
			"slug":     id.Account.Slug,
			"name":     id.Account.Name,
			"currency": id.Account.Currency,
			"plan":     id.Account.Plan,
		},
		"user": map[string]any{
			"id":        id.User.ID,
			"email":     id.User.Email,
			"full_name": id.User.FullName,
			"role":      id.Account.Role,
			"is_admin":  id.Account.IsAdmin(),
		},
		"allowed_warehouses": whs,
		"scanner_permissions": map[string]any{
			"group_name":           id.Perms.GroupName,
			"can_price_check":      id.Perms.CanPriceCheck,
			"can_purchase_order":   id.Perms.CanPurchaseOrder,
			"can_goods_in":         id.Perms.CanGoodsIn,
			"can_stock_take":       id.Perms.CanStockTake,
			"show_sales_price":     id.Perms.ShowSalesPrice,
			"show_cost_price":      id.Perms.ShowCostPrice,
			"show_warehouse_stock": id.Perms.ShowWarehouseStock,
		},
	})
}

func (s *Server) mcpCheckProductPriceAndStock(ctx context.Context, id *mcpIdentity, args map[string]any) mcpCallToolResult {
	if !id.Account.IsAdmin() && !id.Perms.CanPriceCheck {
		return mcpToolErr("forbidden: your user group does not have price check permission")
	}
	code := argString(args, "code")
	if code == "" {
		return mcpToolErr("code (SKU or barcode) is required")
	}
	whID, whName, err := id.resolveWarehouse(argInt64(args, "warehouse_id"))
	if err != nil {
		return mcpToolErr(err.Error())
	}

	prod, err := s.Store.LookupProductByCode(ctx, id.AccountID, code, whID)
	if err != nil {
		return mcpToolErr("database error: " + err.Error())
	}
	if prod == nil {
		return mcpToolErr(fmt.Sprintf("product not found for code %q", code))
	}

	variants, _ := s.Store.ListProductVariants(ctx, id.AccountID, prod.Name, whID)
	prodIDs := []int64{prod.ID}
	for _, v := range variants {
		if v.ID != prod.ID {
			prodIDs = append(prodIDs, v.ID)
		}
	}
	whStocks, _ := s.Store.GetProductWarehouseStocks(ctx, prodIDs, id.allowedWarehouseIDs())

	out := formatProductForMCP(*prod, id, whID, whStocks[prod.ID])
	out["selected_warehouse"] = map[string]any{"id": whID, "name": whName}

	siblingList := make([]map[string]any, 0, len(variants))
	for _, v := range variants {
		siblingList = append(siblingList, formatProductForMCP(v, id, whID, whStocks[v.ID]))
	}
	out["variants"] = siblingList
	out["currency"] = id.Account.Currency
	return mcpToolOK(out)
}

func (s *Server) mcpFindProductVariants(ctx context.Context, id *mcpIdentity, args map[string]any) mcpCallToolResult {
	if !id.Account.IsAdmin() && !id.Perms.CanPriceCheck {
		return mcpToolErr("forbidden: your user group does not have price check permission")
	}
	query := argString(args, "query")
	if query == "" {
		return mcpToolErr("query (product name, SKU, or barcode) is required")
	}
	whID, whName, err := id.resolveWarehouse(argInt64(args, "warehouse_id"))
	if err != nil {
		return mcpToolErr(err.Error())
	}

	// First try exact SKU/barcode lookup, then fall back to catalog search.
	var productNames []string
	seenName := map[string]bool{}
	if exact, err := s.Store.LookupProductByCode(ctx, id.AccountID, query, whID); err == nil && exact != nil {
		productNames = append(productNames, exact.Name)
		seenName[strings.ToLower(strings.TrimSpace(exact.Name))] = true
	} else {
		matches, err := s.Store.ListProducts(ctx, id.AccountID, query, id.allowedWarehouseIDs())
		if err != nil {
			return mcpToolErr("database error: " + err.Error())
		}
		for _, m := range matches {
			key := strings.ToLower(strings.TrimSpace(m.Name))
			if !seenName[key] {
				seenName[key] = true
				productNames = append(productNames, m.Name)
				if len(productNames) >= 5 {
					break
				}
			}
		}
	}

	if len(productNames) == 0 {
		return mcpToolOK(map[string]any{
			"query":              query,
			"selected_warehouse": map[string]any{"id": whID, "name": whName},
			"products":           []any{},
			"message":            fmt.Sprintf("No products matched %q", query),
		})
	}

	allAllowed := id.allowedWarehouseIDs()
	groups := make([]map[string]any, 0, len(productNames))
	for _, pname := range productNames {
		variants, err := s.Store.ListProductVariants(ctx, id.AccountID, pname, whID)
		if err != nil || len(variants) == 0 {
			continue
		}
		pids := make([]int64, 0, len(variants))
		for _, v := range variants {
			pids = append(pids, v.ID)
		}
		stockMap, _ := s.Store.GetProductWarehouseStocks(ctx, pids, allAllowed)

		// Build Color x Size matrix
		colorSet := map[string]bool{}
		sizeSet := map[string]bool{}
		matrix := map[string]map[string]any{}
		variantRows := make([]map[string]any, 0, len(variants))

		for _, v := range variants {
			colorKey := v.Color
			if colorKey == "" {
				colorKey = "Default"
			}
			sizeKey := v.Size
			if sizeKey == "" {
				sizeKey = "One Size"
			}
			colorSet[colorKey] = true
			sizeSet[sizeKey] = true
			if matrix[colorKey] == nil {
				matrix[colorKey] = map[string]any{}
			}
			cell := formatProductForMCP(v, id, whID, stockMap[v.ID])
			matrix[colorKey][sizeKey] = cell
			variantRows = append(variantRows, cell)
		}

		colors := sortedKeys(colorSet)
		sizes := sortedKeys(sizeSet)
		groups = append(groups, map[string]any{
			"product_name": pname,
			"category":     variants[0].Category,
			"colors":       colors,
			"sizes":        sizes,
			"matrix":       matrix,
			"variants":     variantRows,
		})
	}

	return mcpToolOK(map[string]any{
		"query":              query,
		"currency":           id.Account.Currency,
		"selected_warehouse": map[string]any{"id": whID, "name": whName},
		"products":           groups,
	})
}

func (s *Server) mcpSearchCatalog(ctx context.Context, id *mcpIdentity, args map[string]any) mcpCallToolResult {
	query := argString(args, "query")
	category := strings.ToLower(argString(args, "category"))
	size := strings.ToLower(argString(args, "size"))
	color := strings.ToLower(argString(args, "color"))
	inStockOnly := argBool(args, "in_stock_only")
	lowStockOnly := argBool(args, "low_stock_only")
	minPrice, hasMinPrice := argFloatOptional(args, "min_price")
	maxPrice, hasMaxPrice := argFloatOptional(args, "max_price")
	limit := argInt(args, "limit", 50)
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}

	reqWH := argInt64(args, "warehouse_id")
	var scopedWHs []int64
	if reqWH > 0 {
		if !id.canAccessWarehouse(reqWH) {
			return mcpToolErr(fmt.Sprintf("warehouse %d is not accessible to your account", reqWH))
		}
		scopedWHs = []int64{reqWH}
	} else {
		scopedWHs = id.allowedWarehouseIDs()
	}

	products, err := s.Store.ListProducts(ctx, id.AccountID, query, scopedWHs)
	if err != nil {
		return mcpToolErr("database error: " + err.Error())
	}

	filtered := make([]models.Product, 0, len(products))
	for _, p := range products {
		if category != "" && !strings.Contains(strings.ToLower(p.Category), category) {
			continue
		}
		if size != "" && !strings.EqualFold(strings.TrimSpace(p.Size), size) {
			continue
		}
		if color != "" && !strings.Contains(strings.ToLower(p.Color), color) {
			continue
		}
		if inStockOnly && p.StockQty <= 0 {
			continue
		}
		if lowStockOnly && p.StockQty > p.MinStock {
			continue
		}
		if id.Perms.ShowSalesPrice {
			if hasMinPrice && p.SellPrice < minPrice {
				continue
			}
			if hasMaxPrice && p.SellPrice > maxPrice {
				continue
			}
		}
		filtered = append(filtered, p)
		if len(filtered) >= limit {
			break
		}
	}

	pids := make([]int64, 0, len(filtered))
	for _, p := range filtered {
		pids = append(pids, p.ID)
	}
	stockMap, _ := s.Store.GetProductWarehouseStocks(ctx, pids, scopedWHs)

	items := make([]map[string]any, 0, len(filtered))
	for _, p := range filtered {
		items = append(items, formatProductForMCP(p, id, reqWH, stockMap[p.ID]))
	}

	return mcpToolOK(map[string]any{
		"currency": id.Account.Currency,
		"count":    len(items),
		"items":    items,
	})
}

func (s *Server) mcpGetWarehouseSummary(ctx context.Context, id *mcpIdentity, args map[string]any) mcpCallToolResult {
	reqWH := argInt64(args, "warehouse_id")
	var scopedWHs []int64
	if reqWH > 0 {
		if !id.canAccessWarehouse(reqWH) {
			return mcpToolErr(fmt.Sprintf("warehouse %d is not accessible to your account", reqWH))
		}
		scopedWHs = []int64{reqWH}
	} else {
		scopedWHs = id.allowedWarehouseIDs()
	}

	stats, err := s.Store.GetDashboardStats(ctx, id.AccountID, scopedWHs)
	if err != nil {
		return mcpToolErr("database error: " + err.Error())
	}

	res := map[string]any{
		"currency":             id.Account.Currency,
		"warehouse_count":      stats.WarehouseCount,
		"total_products":       stats.TotalProducts,
		"open_purchase_orders": stats.OpenPurchaseOrders,
		"draft_goods_in":       stats.DraftGoodsIn,
		"open_counts":          stats.OpenCounts,
	}
	if id.Perms.ShowWarehouseStock {
		res["total_stock_units"] = stats.TotalStockUnits
		res["low_stock_products"] = stats.LowStockProducts
	}
	if id.Perms.ShowCostPrice {
		res["inventory_value_cost"] = stats.InventoryValue
	}
	if id.Perms.ShowSalesPrice {
		res["inventory_value_sales"] = stats.SalesValue
	}
	return mcpToolOK(res)
}

func (s *Server) mcpListBatches(ctx context.Context, id *mcpIdentity, args map[string]any) mcpCallToolResult {
	batchType := argString(args, "batch_type")
	statusFilter := strings.ToLower(argString(args, "status"))
	reqWH := argInt64(args, "warehouse_id")

	var scopedWHs []int64
	if reqWH > 0 {
		if !id.canAccessWarehouse(reqWH) {
			return mcpToolErr(fmt.Sprintf("warehouse %d is not accessible to your account", reqWH))
		}
		scopedWHs = []int64{reqWH}
	} else {
		scopedWHs = id.allowedWarehouseIDs()
	}

	switch batchType {
	case "purchase_order", "goods_in":
		if err := requireBatchPermission(id, batchType); err != nil {
			return mcpToolErr(err.Error())
		}
		docs, err := s.Store.ListDocuments(ctx, id.AccountID, batchType, scopedWHs)
		if err != nil {
			return mcpToolErr("database error: " + err.Error())
		}
		items := make([]map[string]any, 0, len(docs))
		for _, d := range docs {
			if statusFilter != "" && strings.ToLower(d.Status) != statusFilter {
				continue
			}
			row := map[string]any{
				"id":             d.ID,
				"doc_number":     d.DocNumber,
				"doc_type":       d.DocType,
				"status":         d.Status,
				"warehouse_id":   d.WarehouseID,
				"warehouse_name": d.WarehouseName,
				"price_type":     d.PriceType,
				"supplier":       d.Supplier,
				"reference":      d.Reference,
				"notes":          d.Notes,
				"line_count":     d.LineCount,
				"total_qty":      d.TotalQty,
				"created_at":     d.CreatedAt,
				"updated_at":     d.UpdatedAt,
			}
			if canViewDocPrice(id, d.PriceType) {
				row["total_amt"] = d.TotalAmt
			}
			items = append(items, row)
		}
		return mcpToolOK(map[string]any{"batch_type": batchType, "count": len(items), "batches": items})

	case "inventory_count":
		if err := requireBatchPermission(id, batchType); err != nil {
			return mcpToolErr(err.Error())
		}
		counts, err := s.Store.ListInventoryCounts(ctx, id.AccountID, scopedWHs)
		if err != nil {
			return mcpToolErr("database error: " + err.Error())
		}
		items := make([]map[string]any, 0, len(counts))
		for _, c := range counts {
			if statusFilter != "" && strings.ToLower(c.Status) != statusFilter {
				continue
			}
			items = append(items, map[string]any{
				"id":             c.ID,
				"count_number":   c.CountNumber,
				"status":         c.Status,
				"warehouse_id":   c.WarehouseID,
				"warehouse_name": c.WarehouseName,
				"location":       c.Location,
				"notes":          c.Notes,
				"line_count":     c.LineCount,
				"total_counted":  c.TotalCounted,
				"total_variance": c.TotalVariance,
				"created_at":     c.CreatedAt,
				"updated_at":     c.UpdatedAt,
			})
		}
		return mcpToolOK(map[string]any{"batch_type": batchType, "count": len(items), "batches": items})

	default:
		return mcpToolErr("batch_type must be one of: purchase_order, goods_in, inventory_count")
	}
}

func (s *Server) mcpGetBatchDetails(ctx context.Context, id *mcpIdentity, args map[string]any) mcpCallToolResult {
	batchType := argString(args, "batch_type")
	batchID := argInt64(args, "batch_id")
	if batchID <= 0 {
		return mcpToolErr("batch_id is required")
	}
	if err := requireBatchPermission(id, batchType); err != nil {
		return mcpToolErr(err.Error())
	}

	switch batchType {
	case "purchase_order", "goods_in":
		doc, err := s.Store.GetDocumentWithLines(ctx, id.AccountID, batchID)
		if err != nil {
			return mcpToolErr("database error: " + err.Error())
		}
		if doc == nil || doc.DocType != batchType {
			return mcpToolErr("batch not found")
		}
		if !id.canAccessWarehouse(doc.WarehouseID) {
			return mcpToolErr("forbidden: batch belongs to a warehouse outside your access scope")
		}
		showPrice := canViewDocPrice(id, doc.PriceType)
		lines := make([]map[string]any, 0, len(doc.Lines))
		for _, l := range doc.Lines {
			row := map[string]any{
				"id":         l.ID,
				"product_pk": l.ProductPK,
				"sku":        l.ProductID,
				"barcode":    l.Barcode,
				"name":       l.Name,
				"unit":       l.Unit,
				"qty":        l.Qty,
			}
			if showPrice {
				row["unit_price"] = l.UnitPrice
				row["line_total"] = l.LineTotal
			}
			lines = append(lines, row)
		}
		res := map[string]any{
			"id":             doc.ID,
			"doc_number":     doc.DocNumber,
			"doc_type":       doc.DocType,
			"status":         doc.Status,
			"warehouse_id":   doc.WarehouseID,
			"warehouse_name": doc.WarehouseName,
			"price_type":     doc.PriceType,
			"supplier":       doc.Supplier,
			"reference":      doc.Reference,
			"notes":          doc.Notes,
			"line_count":     doc.LineCount,
			"total_qty":      doc.TotalQty,
			"lines":          lines,
			"currency":       id.Account.Currency,
		}
		if showPrice {
			res["total_amt"] = doc.TotalAmt
		}
		return mcpToolOK(res)

	case "inventory_count":
		cnt, err := s.Store.GetInventoryCountWithLines(ctx, id.AccountID, batchID)
		if err != nil {
			return mcpToolErr("database error: " + err.Error())
		}
		if cnt == nil {
			return mcpToolErr("inventory count not found")
		}
		if !id.canAccessWarehouse(cnt.WarehouseID) {
			return mcpToolErr("forbidden: inventory count belongs to a warehouse outside your access scope")
		}
		lines := make([]map[string]any, 0, len(cnt.Lines))
		for _, l := range cnt.Lines {
			lines = append(lines, map[string]any{
				"id":          l.ID,
				"product_pk":  l.ProductPK,
				"sku":         l.ProductID,
				"barcode":     l.Barcode,
				"name":        l.Name,
				"unit":        l.Unit,
				"system_qty":  l.SystemQty,
				"counted_qty": l.CountedQty,
				"variance":    l.Variance,
			})
		}
		return mcpToolOK(map[string]any{
			"id":             cnt.ID,
			"count_number":   cnt.CountNumber,
			"status":         cnt.Status,
			"warehouse_id":   cnt.WarehouseID,
			"warehouse_name": cnt.WarehouseName,
			"location":       cnt.Location,
			"notes":          cnt.Notes,
			"line_count":     cnt.LineCount,
			"total_counted":  cnt.TotalCounted,
			"total_variance": cnt.TotalVariance,
			"lines":          lines,
		})

	default:
		return mcpToolErr("batch_type must be one of: purchase_order, goods_in, inventory_count")
	}
}

func (s *Server) mcpCreateBatch(ctx context.Context, id *mcpIdentity, args map[string]any) mcpCallToolResult {
	batchType := argString(args, "batch_type")
	if err := requireBatchPermission(id, batchType); err != nil {
		return mcpToolErr(err.Error())
	}
	whID, whName, err := id.resolveWarehouse(argInt64(args, "warehouse_id"))
	if err != nil {
		return mcpToolErr(err.Error())
	}

	switch batchType {
	case "purchase_order", "goods_in":
		priceType := argString(args, "price_type")
		if priceType != models.PriceTypeSales && priceType != models.PriceTypeCost {
			priceType = models.PriceTypeCost
		}
		doc, err := s.Store.CreateDocument(ctx, id.AccountID, id.UserID, whID, batchType, priceType, argString(args, "supplier"), argString(args, "reference"), argString(args, "notes"))
		if err != nil {
			return mcpToolErr("failed to create batch: " + err.Error())
		}
		return mcpToolOK(map[string]any{
			"id":             doc.ID,
			"doc_number":     doc.DocNumber,
			"doc_type":       doc.DocType,
			"status":         doc.Status,
			"warehouse_id":   doc.WarehouseID,
			"warehouse_name": whName,
			"price_type":     doc.PriceType,
			"supplier":       doc.Supplier,
			"reference":      doc.Reference,
			"notes":          doc.Notes,
		})

	case "inventory_count":
		cnt, err := s.Store.CreateInventoryCount(ctx, id.AccountID, id.UserID, whID, argString(args, "location"), argString(args, "notes"))
		if err != nil {
			return mcpToolErr("failed to create inventory count: " + err.Error())
		}
		return mcpToolOK(map[string]any{
			"id":             cnt.ID,
			"count_number":   cnt.CountNumber,
			"status":         cnt.Status,
			"warehouse_id":   cnt.WarehouseID,
			"warehouse_name": whName,
			"location":       cnt.Location,
			"notes":          cnt.Notes,
		})

	default:
		return mcpToolErr("batch_type must be one of: purchase_order, goods_in, inventory_count")
	}
}

func (s *Server) mcpScanBatchItem(ctx context.Context, id *mcpIdentity, args map[string]any) mcpCallToolResult {
	batchType := argString(args, "batch_type")
	batchID := argInt64(args, "batch_id")
	code := argString(args, "code")
	qty, qtyErr := argQty(args, "qty", models.WholeQty(1))
	if qtyErr != nil {
		return mcpToolErr(qtyErr.Error())
	}
	if batchID <= 0 || code == "" {
		return mcpToolErr("batch_id and code are required")
	}
	if err := requireBatchPermission(id, batchType); err != nil {
		return mcpToolErr(err.Error())
	}

	switch batchType {
	case "purchase_order", "goods_in":
		doc, err := s.Store.GetDocumentWithLines(ctx, id.AccountID, batchID)
		if err != nil || doc == nil || doc.DocType != batchType {
			return mcpToolErr("batch not found")
		}
		if !id.canAccessWarehouse(doc.WarehouseID) {
			return mcpToolErr("forbidden: batch belongs to a warehouse outside your access scope")
		}
		prod, err := s.Store.ScanProductIntoDocument(ctx, id.AccountID, batchID, code, qty)
		if err != nil {
			return mcpToolErr(err.Error())
		}
		if prod == nil {
			return mcpToolErr(fmt.Sprintf("product not found for code %q", code))
		}
		return mcpToolOK(map[string]any{
			"status":     "scanned",
			"batch_type": batchType,
			"batch_id":   batchID,
			"sku":        prod.ProductID,
			"barcode":    prod.Barcode,
			"name":       prod.Name,
			"added_qty":  qty,
		})

	case "inventory_count":
		cnt, err := s.Store.GetInventoryCountWithLines(ctx, id.AccountID, batchID)
		if err != nil || cnt == nil {
			return mcpToolErr("inventory count not found")
		}
		if !id.canAccessWarehouse(cnt.WarehouseID) {
			return mcpToolErr("forbidden: inventory count belongs to a warehouse outside your access scope")
		}
		prod, err := s.Store.ScanProductIntoCount(ctx, id.AccountID, batchID, code, qty)
		if err != nil {
			return mcpToolErr(err.Error())
		}
		if prod == nil {
			return mcpToolErr(fmt.Sprintf("product not found for code %q", code))
		}
		return mcpToolOK(map[string]any{
			"status":     "scanned",
			"batch_type": batchType,
			"batch_id":   batchID,
			"sku":        prod.ProductID,
			"barcode":    prod.Barcode,
			"name":       prod.Name,
			"added_qty":  qty,
		})

	default:
		return mcpToolErr("batch_type must be one of: purchase_order, goods_in, inventory_count")
	}
}

func (s *Server) mcpSubmitPurchaseOrder(ctx context.Context, id *mcpIdentity, args map[string]any) mcpCallToolResult {
	if err := requireBatchPermission(id, "purchase_order"); err != nil {
		return mcpToolErr(err.Error())
	}
	batchID := argInt64(args, "batch_id")
	if batchID <= 0 {
		return mcpToolErr("batch_id is required")
	}
	doc, err := s.Store.GetDocumentWithLines(ctx, id.AccountID, batchID)
	if err != nil || doc == nil || doc.DocType != "purchase_order" {
		return mcpToolErr("purchase order not found")
	}
	if !id.canAccessWarehouse(doc.WarehouseID) {
		return mcpToolErr("forbidden: purchase order belongs to a warehouse outside your access scope")
	}
	if doc.Status != "draft" {
		return mcpToolErr(fmt.Sprintf("purchase order is already %s", doc.Status))
	}
	if err := s.Store.SubmitPurchaseOrder(ctx, id.AccountID, batchID); err != nil {
		return mcpToolErr("failed to submit purchase order: " + err.Error())
	}
	return mcpToolOK(map[string]any{
		"status":     "submitted",
		"batch_id":   doc.ID,
		"doc_number": doc.DocNumber,
	})
}

func (s *Server) mcpPostGoodsIn(ctx context.Context, id *mcpIdentity, args map[string]any) mcpCallToolResult {
	if err := requireBatchPermission(id, "goods_in"); err != nil {
		return mcpToolErr(err.Error())
	}
	batchID := argInt64(args, "batch_id")
	if batchID <= 0 {
		return mcpToolErr("batch_id is required")
	}
	doc, err := s.Store.GetDocumentWithLines(ctx, id.AccountID, batchID)
	if err != nil || doc == nil || doc.DocType != "goods_in" {
		return mcpToolErr("goods in document not found")
	}
	if !id.canAccessWarehouse(doc.WarehouseID) {
		return mcpToolErr("forbidden: goods in belongs to a warehouse outside your access scope")
	}
	if err := s.Store.PostGoodsIn(ctx, id.AccountID, batchID); err != nil {
		return mcpToolErr("failed to post goods in: " + err.Error())
	}
	return mcpToolOK(map[string]any{
		"status":       "posted",
		"batch_id":     doc.ID,
		"doc_number":   doc.DocNumber,
		"warehouse_id": doc.WarehouseID,
		"total_qty":    doc.TotalQty,
	})
}

func (s *Server) mcpApplyInventoryCount(ctx context.Context, id *mcpIdentity, args map[string]any) mcpCallToolResult {
	if err := requireBatchPermission(id, "inventory_count"); err != nil {
		return mcpToolErr(err.Error())
	}
	countID := argInt64(args, "count_id")
	if countID <= 0 {
		countID = argInt64(args, "batch_id")
	}
	if countID <= 0 {
		return mcpToolErr("count_id is required")
	}
	cnt, err := s.Store.GetInventoryCountWithLines(ctx, id.AccountID, countID)
	if err != nil || cnt == nil {
		return mcpToolErr("inventory count not found")
	}
	if !id.canAccessWarehouse(cnt.WarehouseID) {
		return mcpToolErr("forbidden: inventory count belongs to a warehouse outside your access scope")
	}
	if err := s.Store.ApplyInventoryCount(ctx, id.AccountID, countID); err != nil {
		return mcpToolErr("failed to apply inventory count: " + err.Error())
	}
	return mcpToolOK(map[string]any{
		"status":         "applied",
		"count_id":       cnt.ID,
		"count_number":   cnt.CountNumber,
		"warehouse_id":   cnt.WarehouseID,
		"total_counted":  cnt.TotalCounted,
		"total_variance": cnt.TotalVariance,
	})
}

func (s *Server) mcpCreateProduct(ctx context.Context, id *mcpIdentity, args map[string]any) mcpCallToolResult {
	sku := argString(args, "sku")
	if sku == "" {
		sku = argString(args, "product_id")
	}
	name := argString(args, "name")
	if sku == "" || name == "" {
		return mcpToolErr("sku and name are required")
	}
	whID, whName, err := id.resolveWarehouse(argInt64(args, "warehouse_id"))
	if err != nil {
		return mcpToolErr(err.Error())
	}

	unit := argString(args, "unit")
	if unit == "" {
		unit = "pcs"
	}
	costPrice := argFloat(args, "cost_price")
	sellPrice := argFloat(args, "sell_price")
	if !id.Account.IsAdmin() && !id.Perms.ShowCostPrice {
		costPrice = 0
	}

	stockQty, stockErr := argQty(args, "stock_qty", 0)
	minStock, minErr := argQty(args, "min_stock", 0)
	if err := errors.Join(stockErr, minErr); err != nil {
		return mcpToolErr(err.Error())
	}
	p := models.Product{
		AccountID: id.AccountID,
		ProductID: sku,
		Barcode:   argString(args, "barcode"),
		Name:      name,
		Category:  argString(args, "category"),
		Size:      argString(args, "size"),
		Color:     argString(args, "color"),
		Unit:      unit,
		CostPrice: costPrice,
		SellPrice: sellPrice,
		StockQty:  stockQty,
		MinStock:  minStock,
	}
	if err := s.Store.CreateProduct(ctx, p, whID); err != nil {
		return mcpToolErr("failed to create product: " + err.Error())
	}

	out := map[string]any{
		"status":         "created",
		"sku":            p.ProductID,
		"barcode":        p.Barcode,
		"name":           p.Name,
		"category":       p.Category,
		"size":           p.Size,
		"color":          p.Color,
		"unit":           p.Unit,
		"warehouse_id":   whID,
		"warehouse_name": whName,
	}
	if id.Perms.ShowSalesPrice {
		out["sell_price"] = p.SellPrice
	}
	if id.Perms.ShowCostPrice {
		out["cost_price"] = p.CostPrice
	}
	if id.Perms.ShowWarehouseStock {
		out["stock_qty"] = p.StockQty
	}
	return mcpToolOK(out)
}

func (s *Server) mcpUpdateProductPrice(ctx context.Context, id *mcpIdentity, args map[string]any) mcpCallToolResult {
	if !id.Account.IsAdmin() {
		return mcpToolErr("forbidden: admin role is required to update product prices")
	}
	priceType := strings.ToLower(argString(args, "price_type"))
	if priceType != models.PriceTypeSales && priceType != models.PriceTypeCost {
		return mcpToolErr("price_type must be 'sales' or 'cost'")
	}
	amount, ok := argFloatOptional(args, "amount")
	if !ok || amount < 0 {
		return mcpToolErr("amount must be a non-negative number")
	}

	productPK := argInt64(args, "product_id")
	code := argString(args, "code")
	if productPK <= 0 && code != "" {
		prod, err := s.Store.LookupProductByCode(ctx, id.AccountID, code, 0)
		if err != nil {
			return mcpToolErr("database error: " + err.Error())
		}
		if prod == nil {
			return mcpToolErr(fmt.Sprintf("product not found for code %q", code))
		}
		productPK = prod.ID
	}
	if productPK <= 0 {
		return mcpToolErr("either code (SKU/barcode) or product_id is required")
	}

	if err := s.Store.UpsertProductPrice(ctx, id.AccountID, productPK, priceType, amount); err != nil {
		return mcpToolErr("failed to update price: " + err.Error())
	}
	return mcpToolOK(map[string]any{
		"status":     "updated",
		"product_id": productPK,
		"price_type": priceType,
		"amount":     amount,
		"currency":   id.Account.Currency,
	})
}

func (s *Server) mcpListSuppliers(ctx context.Context, id *mcpIdentity, args map[string]any) mcpCallToolResult {
	list, err := s.Store.ListSuppliersForMCP(ctx, id.AccountID, argString(args, "query"))
	if err != nil {
		return mcpToolErr("failed to list suppliers: " + err.Error())
	}
	if list == nil {
		list = []db.MCPSupplierRow{}
	}
	return mcpToolOK(map[string]any{
		"count":     len(list),
		"suppliers": list,
	})
}

func (s *Server) mcpCreateSupplier(ctx context.Context, id *mcpIdentity, args map[string]any) mcpCallToolResult {
	if !id.Account.IsAdmin() {
		return mcpToolErr("forbidden: admin role is required to create suppliers")
	}
	sup, err := s.Store.CreateSupplierForMCP(
		ctx,
		id.AccountID,
		argString(args, "code"),
		argString(args, "name"),
		argString(args, "email"),
		argString(args, "phone"),
		argString(args, "address"),
		argString(args, "notes"),
	)
	if err != nil {
		return mcpToolErr("failed to create supplier: " + err.Error())
	}
	return mcpToolOK(map[string]any{
		"status":   "created",
		"supplier": sup,
	})
}

// --- Permission-Safe Formatting & Argument Helpers ---

func formatProductForMCP(p models.Product, id *mcpIdentity, selectedWHID int64, whStocks map[int64]models.Qty) map[string]any {
	out := map[string]any{
		"id":        p.ID,
		"sku":       p.ProductID,
		"barcode":   p.Barcode,
		"name":      p.Name,
		"category":  p.Category,
		"size":      p.Size,
		"color":     p.Color,
		"unit":      p.Unit,
		"min_stock": p.MinStock,
	}
	if id.Perms.ShowSalesPrice {
		out["sell_price"] = p.SellPrice
	}
	if id.Perms.ShowCostPrice {
		out["cost_price"] = p.CostPrice
	}
	if id.Perms.ShowWarehouseStock {
		byWH := make([]map[string]any, 0, len(id.AllowedWarehouses))
		var scopedTotal models.Qty
		for _, w := range id.AllowedWarehouses {
			qty := whStocks[w.ID]
			scopedTotal += qty
			byWH = append(byWH, map[string]any{
				"warehouse_id":   w.ID,
				"warehouse_code": w.Code,
				"warehouse_name": w.Name,
				"stock_qty":      qty,
			})
		}
		out["warehouse_stocks"] = byWH
		if selectedWHID > 0 {
			out["selected_warehouse_stock"] = whStocks[selectedWHID]
		}
		if id.Account.IsAdmin() && id.Account.AllWarehouses {
			out["total_stock_qty"] = p.StockQty
		} else {
			out["scoped_stock_qty"] = scopedTotal
		}
	}
	return out
}

func requireBatchPermission(id *mcpIdentity, batchType string) error {
	if id.Account.IsAdmin() {
		return nil
	}
	switch batchType {
	case "purchase_order":
		if !id.Perms.CanPurchaseOrder {
			return errors.New("forbidden: your user group does not have Purchase Order permission")
		}
	case "goods_in":
		if !id.Perms.CanGoodsIn {
			return errors.New("forbidden: your user group does not have Goods In permission")
		}
	case "inventory_count":
		if !id.Perms.CanStockTake {
			return errors.New("forbidden: your user group does not have Inventory Count permission")
		}
	}
	return nil
}

func canViewDocPrice(id *mcpIdentity, priceType string) bool {
	if priceType == models.PriceTypeSales {
		return id.Perms.ShowSalesPrice
	}
	return id.Perms.ShowCostPrice
}

func sortedKeys(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func argString(args map[string]any, key string) string {
	v, ok := args[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func argInt(args map[string]any, key string, def int) int {
	v, ok := args[key]
	if !ok || v == nil {
		return def
	}
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	case string:
		return parseInt(n, def)
	default:
		return def
	}
}

func argInt64(args map[string]any, key string) int64 {
	v, ok := args[key]
	if !ok || v == nil {
		return 0
	}
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int:
		return int64(n)
	case int64:
		return n
	case string:
		return parseInt64(n)
	default:
		return 0
	}
}

// argQty reads an optional quantity argument; def is used when it is absent.
func argQty(args map[string]any, key string, def models.Qty) (models.Qty, error) {
	switch n := args[key].(type) {
	case nil:
		return def, nil
	case float64:
		return models.ParseQty(strconv.FormatFloat(n, 'f', -1, 64))
	case int:
		return models.WholeQty(n), nil
	case string:
		return parseQty(n, def)
	default:
		return 0, fmt.Errorf("%s must be a number", key)
	}
}

func argFloat(args map[string]any, key string) float64 {
	f, _ := argFloatOptional(args, key)
	return f
}

func argFloatOptional(args map[string]any, key string) (float64, bool) {
	v, ok := args[key]
	if !ok || v == nil {
		return 0, false
	}
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case string:
		if strings.TrimSpace(n) == "" {
			return 0, false
		}
		return parseFloat(n), true
	default:
		return 0, false
	}
}

func argBool(args map[string]any, key string) bool {
	v, ok := args[key]
	if !ok || v == nil {
		return false
	}
	switch b := v.(type) {
	case bool:
		return b
	case string:
		return strings.EqualFold(strings.TrimSpace(b), "true") || strings.TrimSpace(b) == "1"
	default:
		return false
	}
}
