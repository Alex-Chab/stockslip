package handlers

import (
	"encoding/json"
	"net/http"
	"strings"

	"inventory-saas/internal/auth"
)

func (s *Server) registerDocsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /docs", s.handleDocsPortal)
	mux.HandleFunc("GET /api/v1/openapi.json", s.handleOpenAPISpec)
}

// docsBaseURL derives the public scheme + host for the current request,
// honoring reverse-proxy headers when present.
func docsBaseURL(r *http.Request) (baseURL, host string) {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if xfProto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); xfProto != "" {
		if idx := strings.IndexByte(xfProto, ','); idx >= 0 {
			xfProto = strings.TrimSpace(xfProto[:idx])
		}
		if xfProto == "https" || xfProto == "http" {
			scheme = xfProto
		}
	}

	host = strings.TrimSpace(r.Header.Get("X-Forwarded-Host"))
	if idx := strings.IndexByte(host, ','); idx >= 0 {
		host = strings.TrimSpace(host[:idx])
	}
	if host == "" {
		host = strings.TrimSpace(r.Host)
	}
	if host == "" {
		host = "localhost:8080"
	}

	return scheme + "://" + strings.TrimRight(host, "/"), host
}

func (s *Server) handleDocsPortal(w http.ResponseWriter, r *http.Request) {
	baseURL, host := docsBaseURL(r)
	s.renderPage(w, "base.html", "docs/portal.html", PageData{
		Title: "Developer Docs — REST API & MCP · StockSlip",
		User:  auth.CurrentUser(r.Context()),
		Data: map[string]any{
			"BaseURL": baseURL,
			"Host":    host,
		},
	})
}

func (s *Server) handleOpenAPISpec(w http.ResponseWriter, r *http.Request) {
	baseURL, _ := docsBaseURL(r)
	spec := buildOpenAPISpec(baseURL)

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Header().Set("Access-Control-Allow-Origin", "*")

	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(spec)
}

func buildOpenAPISpec(baseURL string) map[string]any {
	errRef := func(name string) map[string]any {
		return map[string]any{"$ref": "#/components/responses/" + name}
	}
	jsonContent := func(schema map[string]any) map[string]any {
		return map[string]any{
			"application/json": map[string]any{
				"schema": schema,
			},
		}
	}
	schemaRef := func(name string) map[string]any {
		return map[string]any{"$ref": "#/components/schemas/" + name}
	}
	arrayOf := func(name string) map[string]any {
		return map[string]any{
			"type":  "array",
			"items": schemaRef(name),
		}
	}
	pathIntParam := func(name, desc string) map[string]any {
		return map[string]any{
			"name":        name,
			"in":          "path",
			"required":    true,
			"description": desc,
			"schema":      map[string]any{"type": "integer", "format": "int64"},
		}
	}
	queryParam := func(name, typ, desc string, required bool) map[string]any {
		return map[string]any{
			"name":        name,
			"in":          "query",
			"required":    required,
			"description": desc,
			"schema":      map[string]any{"type": typ},
		}
	}
	stdErrors := map[string]any{
		"400": errRef("BadRequest"),
		"401": errRef("Unauthorized"),
		"403": errRef("Forbidden"),
		"404": errRef("NotFound"),
		"500": errRef("InternalError"),
	}
	mergeResponses := func(ok map[string]any) map[string]any {
		out := make(map[string]any, len(stdErrors)+len(ok))
		for k, v := range stdErrors {
			out[k] = v
		}
		for k, v := range ok {
			out[k] = v
		}
		return out
	}

	return map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":   "StockSlip Inventory SaaS API",
			"version": "1.0.0",
			"description": "Multi-tenant REST API for StockSlip inventory management, barcode scanning batches (Purchase Orders & Goods In), Inventory Counts, Products & Size/Color Variants, Prices, Warehouses, Suppliers, Users, and User Groups. " +
				"Authenticate with a workspace API Key (`ss_live_...`) or an OAuth 2.1 access token via `Authorization: Bearer <token>`. " +
				"All endpoints enforce tenant isolation, role permissions (`admin` vs `standard`), warehouse scoping, and user-group price visibility.",
			"contact": map[string]any{
				"name": "StockSlip Developer Portal",
				"url":  baseURL + "/docs",
			},
		},
		"servers": []map[string]any{
			{
				"url":         baseURL,
				"description": "Current StockSlip instance",
			},
		},
		"security": []map[string]any{
			{"bearerAuth": []string{}},
			{"oauth2": []string{"read", "write"}},
		},
		"tags": []map[string]any{
			{"name": "Batches", "description": "Purchase Orders (`purchase_order`) and Goods In (`goods_in`) scanned document batches."},
			{"name": "Counts", "description": "Stock-take inventory count sessions, scanning, and stock reconciliation."},
			{"name": "Products", "description": "Product catalog CRUD, barcode/SKU lookup with size & color variants, and pricing."},
			{"name": "Warehouses", "description": "Multi-warehouse locations and stock scopes."},
			{"name": "Suppliers", "description": "Supplier directory for Purchase Orders and Goods In."},
			{"name": "Users & Groups", "description": "Admin-only tenant member management and scanner permission groups."},
		},
		"paths": map[string]any{
			"/api/v1/batches": map[string]any{
				"get": map[string]any{
					"tags":        []string{"Batches"},
					"summary":     "List scanned document batches (Purchase Orders & Goods In)",
					"operationId": "listBatches",
					"parameters": []map[string]any{
						queryParam("doc_type", "string", "Filter by document type: `purchase_order` or `goods_in`.", false),
						queryParam("warehouse_id", "integer", "Filter by warehouse ID (must be within caller's allowed warehouses).", false),
					},
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "List of batches scoped to the caller's tenant and allowed warehouses.",
							"content": jsonContent(map[string]any{
								"type": "object",
								"properties": map[string]any{
									"batches": arrayOf("Batch"),
								},
							}),
						},
					}),
				},
				"post": map[string]any{
					"tags":        []string{"Batches"},
					"summary":     "Create a draft Purchase Order or Goods In batch",
					"operationId": "createBatch",
					"requestBody": map[string]any{
						"required": true,
						"content": jsonContent(map[string]any{
							"type":     "object",
							"required": []string{"doc_type"},
							"properties": map[string]any{
								"doc_type":     map[string]any{"type": "string", "enum": []string{"purchase_order", "goods_in"}},
								"warehouse_id": map[string]any{"type": "integer", "format": "int64"},
								"price_type":   map[string]any{"type": "string", "enum": []string{"cost", "sales"}, "default": "cost"},
								"supplier_id":  map[string]any{"type": "integer", "format": "int64"},
								"supplier":     map[string]any{"type": "string", "description": "Supplier name (optional if supplier_id is supplied)."},
								"reference":    map[string]any{"type": "string"},
								"notes":        map[string]any{"type": "string"},
							},
						}),
					},
					"responses": mergeResponses(map[string]any{
						"201": map[string]any{
							"description": "Draft batch created.",
							"content":     jsonContent(schemaRef("Batch")),
						},
					}),
				},
			},
			"/api/v1/batches/{id}": map[string]any{
				"get": map[string]any{
					"tags":        []string{"Batches"},
					"summary":     "Get batch details including scanned lines",
					"operationId": "getBatch",
					"parameters":  []map[string]any{pathIntParam("id", "Batch document ID.")},
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "Batch with line items.",
							"content":     jsonContent(schemaRef("Batch")),
						},
					}),
				},
			},
			"/api/v1/batches/{id}/scan": map[string]any{
				"post": map[string]any{
					"tags":        []string{"Batches"},
					"summary":     "Scan or add a product barcode/SKU into a draft batch",
					"operationId": "scanBatchItem",
					"parameters":  []map[string]any{pathIntParam("id", "Batch document ID.")},
					"requestBody": map[string]any{
						"required": true,
						"content": jsonContent(map[string]any{
							"type":     "object",
							"required": []string{"code"},
							"properties": map[string]any{
								"code": map[string]any{"type": "string", "description": "Product barcode or SKU (`product_id`)."},
								"qty":  map[string]any{"type": "integer", "default": 1, "minimum": 1},
							},
						}),
					},
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "Updated batch after scan.",
							"content":     jsonContent(schemaRef("Batch")),
						},
					}),
				},
			},
			"/api/v1/batches/{id}/lines/{lineId}": map[string]any{
				"put": map[string]any{
					"tags":        []string{"Batches"},
					"summary":     "Update quantity for a batch line (0 removes the line)",
					"operationId": "updateBatchLine",
					"parameters": []map[string]any{
						pathIntParam("id", "Batch document ID."),
						pathIntParam("lineId", "Batch line ID."),
					},
					"requestBody": map[string]any{
						"required": true,
						"content": jsonContent(map[string]any{
							"type":     "object",
							"required": []string{"qty"},
							"properties": map[string]any{
								"qty": map[string]any{"type": "integer", "minimum": 0},
							},
						}),
					},
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "Updated batch.",
							"content":     jsonContent(schemaRef("Batch")),
						},
					}),
				},
			},
			"/api/v1/batches/{id}/submit": map[string]any{
				"post": map[string]any{
					"tags":        []string{"Batches"},
					"summary":     "Submit a draft Purchase Order",
					"operationId": "submitPurchaseOrder",
					"parameters":  []map[string]any{pathIntParam("id", "Purchase Order batch ID.")},
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "Purchase Order marked as `submitted`.",
							"content":     jsonContent(schemaRef("Batch")),
						},
					}),
				},
			},
			"/api/v1/batches/{id}/post": map[string]any{
				"post": map[string]any{
					"tags":        []string{"Batches"},
					"summary":     "Post a Goods In batch and increment warehouse stock",
					"operationId": "postGoodsIn",
					"parameters":  []map[string]any{pathIntParam("id", "Goods In batch ID.")},
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "Goods In batch marked as `posted` and warehouse stock incremented.",
							"content":     jsonContent(schemaRef("Batch")),
						},
					}),
				},
			},

			"/api/v1/counts": map[string]any{
				"get": map[string]any{
					"tags":        []string{"Counts"},
					"summary":     "List inventory count sessions",
					"operationId": "listCounts",
					"parameters": []map[string]any{
						queryParam("warehouse_id", "integer", "Filter by warehouse ID.", false),
					},
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "List of inventory counts.",
							"content": jsonContent(map[string]any{
								"type": "object",
								"properties": map[string]any{
									"counts": arrayOf("InventoryCount"),
								},
							}),
						},
					}),
				},
				"post": map[string]any{
					"tags":        []string{"Counts"},
					"summary":     "Create an open inventory count session",
					"operationId": "createCount",
					"requestBody": map[string]any{
						"required": false,
						"content": jsonContent(map[string]any{
							"type": "object",
							"properties": map[string]any{
								"warehouse_id": map[string]any{"type": "integer", "format": "int64"},
								"location":     map[string]any{"type": "string", "description": "Aisle, zone, or bin label."},
								"notes":        map[string]any{"type": "string"},
							},
						}),
					},
					"responses": mergeResponses(map[string]any{
						"201": map[string]any{
							"description": "Open inventory count created.",
							"content":     jsonContent(schemaRef("InventoryCount")),
						},
					}),
				},
			},
			"/api/v1/counts/{id}": map[string]any{
				"get": map[string]any{
					"tags":        []string{"Counts"},
					"summary":     "Get inventory count details including counted lines and variance",
					"operationId": "getCount",
					"parameters":  []map[string]any{pathIntParam("id", "Inventory count ID.")},
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "Inventory count with lines.",
							"content":     jsonContent(schemaRef("InventoryCount")),
						},
					}),
				},
			},
			"/api/v1/counts/{id}/scan": map[string]any{
				"post": map[string]any{
					"tags":        []string{"Counts"},
					"summary":     "Scan a barcode/SKU into an open inventory count",
					"operationId": "scanCountItem",
					"parameters":  []map[string]any{pathIntParam("id", "Inventory count ID.")},
					"requestBody": map[string]any{
						"required": true,
						"content": jsonContent(map[string]any{
							"type":     "object",
							"required": []string{"code"},
							"properties": map[string]any{
								"code": map[string]any{"type": "string", "description": "Product barcode or SKU."},
								"qty":  map[string]any{"type": "integer", "default": 1, "minimum": 1},
							},
						}),
					},
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "Updated inventory count.",
							"content":     jsonContent(schemaRef("InventoryCount")),
						},
					}),
				},
			},
			"/api/v1/counts/{id}/lines/{lineId}": map[string]any{
				"put": map[string]any{
					"tags":        []string{"Counts"},
					"summary":     "Set counted quantity on an inventory count line",
					"operationId": "updateCountLine",
					"parameters": []map[string]any{
						pathIntParam("id", "Inventory count ID."),
						pathIntParam("lineId", "Inventory count line ID."),
					},
					"requestBody": map[string]any{
						"required": true,
						"content": jsonContent(map[string]any{
							"type":     "object",
							"required": []string{"counted_qty"},
							"properties": map[string]any{
								"counted_qty": map[string]any{"type": "integer", "minimum": 0},
							},
						}),
					},
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "Updated inventory count.",
							"content":     jsonContent(schemaRef("InventoryCount")),
						},
					}),
				},
			},
			"/api/v1/counts/{id}/apply": map[string]any{
				"post": map[string]any{
					"tags":        []string{"Counts"},
					"summary":     "Finalize and apply an inventory count to warehouse stock",
					"operationId": "applyCount",
					"parameters":  []map[string]any{pathIntParam("id", "Inventory count ID.")},
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "Inventory count applied and warehouse stock reconciled.",
							"content":     jsonContent(schemaRef("InventoryCount")),
						},
					}),
				},
			},

			"/api/v1/products": map[string]any{
				"get": map[string]any{
					"tags":        []string{"Products"},
					"summary":     "List or search products in the tenant catalog",
					"operationId": "listProducts",
					"parameters": []map[string]any{
						queryParam("q", "string", "Search query matching product name, SKU, barcode, size, or color.", false),
						queryParam("warehouse_id", "integer", "Warehouse ID for per-warehouse stock figures.", false),
					},
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "List of products (price/stock fields filtered by ScannerPermissions).",
							"content": jsonContent(map[string]any{
								"type": "object",
								"properties": map[string]any{
									"products": arrayOf("Product"),
								},
							}),
						},
					}),
				},
				"post": map[string]any{
					"tags":        []string{"Products"},
					"summary":     "Create a product (including optional size & color variant attributes)",
					"operationId": "createProduct",
					"requestBody": map[string]any{
						"required": true,
						"content":  jsonContent(schemaRef("ProductInput")),
					},
					"responses": mergeResponses(map[string]any{
						"201": map[string]any{
							"description": "Product created.",
							"content":     jsonContent(schemaRef("Product")),
						},
					}),
				},
			},
			"/api/v1/products/lookup": map[string]any{
				"get": map[string]any{
					"tags":        []string{"Products"},
					"summary":     "Look up a product by barcode or SKU, including sibling size & color variants",
					"operationId": "lookupProduct",
					"parameters": []map[string]any{
						queryParam("code", "string", "Exact barcode or SKU (`product_id`).", true),
						queryParam("warehouse_id", "integer", "Warehouse ID to scope stock quantities.", false),
					},
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "Matched product and sibling size/color variants.",
							"content":     jsonContent(schemaRef("ProductLookupResponse")),
						},
					}),
				},
			},
			"/api/v1/products/{id}": map[string]any{
				"put": map[string]any{
					"tags":        []string{"Products"},
					"summary":     "Update an existing product",
					"operationId": "updateProduct",
					"parameters":  []map[string]any{pathIntParam("id", "Product primary key ID.")},
					"requestBody": map[string]any{
						"required": true,
						"content":  jsonContent(schemaRef("ProductInput")),
					},
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "Updated product.",
							"content":     jsonContent(schemaRef("Product")),
						},
					}),
				},
				"delete": map[string]any{
					"tags":        []string{"Products"},
					"summary":     "Delete a product (Admin only)",
					"operationId": "deleteProduct",
					"parameters":  []map[string]any{pathIntParam("id", "Product primary key ID.")},
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "Product deleted.",
							"content": jsonContent(map[string]any{
								"type": "object",
								"properties": map[string]any{
									"deleted": map[string]any{"type": "boolean"},
								},
							}),
						},
					}),
				},
			},
			"/api/v1/products/{id}/prices": map[string]any{
				"get": map[string]any{
					"tags":        []string{"Products"},
					"summary":     "Get sales and cost prices for a product",
					"operationId": "getProductPrices",
					"parameters":  []map[string]any{pathIntParam("id", "Product primary key ID.")},
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "Product prices filtered by caller's ScannerPermissions.",
							"content": jsonContent(map[string]any{
								"type": "object",
								"properties": map[string]any{
									"prices": arrayOf("ProductPrice"),
								},
							}),
						},
					}),
				},
			},
			"/api/v1/products/{id}/prices/{priceType}": map[string]any{
				"put": map[string]any{
					"tags":        []string{"Products"},
					"summary":     "Upsert sales or cost price for a product (Admin only)",
					"operationId": "upsertProductPrice",
					"parameters": []map[string]any{
						pathIntParam("id", "Product primary key ID."),
						{
							"name":        "priceType",
							"in":          "path",
							"required":    true,
							"description": "Price type: `sales` or `cost`.",
							"schema":      map[string]any{"type": "string", "enum": []string{"sales", "cost"}},
						},
					},
					"requestBody": map[string]any{
						"required": true,
						"content": jsonContent(map[string]any{
							"type":     "object",
							"required": []string{"amount"},
							"properties": map[string]any{
								"amount": map[string]any{"type": "number", "format": "double", "minimum": 0},
							},
						}),
					},
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "Updated product price.",
							"content":     jsonContent(schemaRef("ProductPrice")),
						},
					}),
				},
			},

			"/api/v1/warehouses": map[string]any{
				"get": map[string]any{
					"tags":        []string{"Warehouses"},
					"summary":     "List warehouses accessible to the authenticated identity",
					"operationId": "listWarehouses",
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "Accessible warehouses.",
							"content": jsonContent(map[string]any{
								"type": "object",
								"properties": map[string]any{
									"warehouses": arrayOf("Warehouse"),
								},
							}),
						},
					}),
				},
				"post": map[string]any{
					"tags":        []string{"Warehouses"},
					"summary":     "Create a warehouse (Admin only)",
					"operationId": "createWarehouse",
					"requestBody": map[string]any{
						"required": true,
						"content": jsonContent(map[string]any{
							"type":     "object",
							"required": []string{"code", "name"},
							"properties": map[string]any{
								"code":    map[string]any{"type": "string", "example": "WH-EAST"},
								"name":    map[string]any{"type": "string", "example": "East Distribution"},
								"address": map[string]any{"type": "string"},
							},
						}),
					},
					"responses": mergeResponses(map[string]any{
						"201": map[string]any{
							"description": "Warehouse created.",
							"content":     jsonContent(schemaRef("Warehouse")),
						},
					}),
				},
			},
			"/api/v1/warehouses/{id}": map[string]any{
				"put": map[string]any{
					"tags":        []string{"Warehouses"},
					"summary":     "Update a warehouse (Admin only)",
					"operationId": "updateWarehouse",
					"parameters":  []map[string]any{pathIntParam("id", "Warehouse ID.")},
					"requestBody": map[string]any{
						"required": true,
						"content": jsonContent(map[string]any{
							"type": "object",
							"properties": map[string]any{
								"code":    map[string]any{"type": "string"},
								"name":    map[string]any{"type": "string"},
								"address": map[string]any{"type": "string"},
							},
						}),
					},
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "Updated warehouse.",
							"content":     jsonContent(schemaRef("Warehouse")),
						},
					}),
				},
				"delete": map[string]any{
					"tags":        []string{"Warehouses"},
					"summary":     "Delete a non-default warehouse (Admin only)",
					"operationId": "deleteWarehouse",
					"parameters":  []map[string]any{pathIntParam("id", "Warehouse ID.")},
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "Warehouse deleted.",
							"content": jsonContent(map[string]any{
								"type":       "object",
								"properties": map[string]any{"deleted": map[string]any{"type": "boolean"}},
							}),
						},
					}),
				},
			},

			"/api/v1/suppliers": map[string]any{
				"get": map[string]any{
					"tags":        []string{"Suppliers"},
					"summary":     "List suppliers in the tenant workspace",
					"operationId": "listSuppliers",
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "List of suppliers.",
							"content": jsonContent(map[string]any{
								"type": "object",
								"properties": map[string]any{
									"suppliers": arrayOf("Supplier"),
								},
							}),
						},
					}),
				},
				"post": map[string]any{
					"tags":        []string{"Suppliers"},
					"summary":     "Create a supplier (Admin only)",
					"operationId": "createSupplier",
					"requestBody": map[string]any{
						"required": true,
						"content":  jsonContent(schemaRef("SupplierInput")),
					},
					"responses": mergeResponses(map[string]any{
						"201": map[string]any{
							"description": "Supplier created.",
							"content":     jsonContent(schemaRef("Supplier")),
						},
					}),
				},
			},
			"/api/v1/suppliers/{id}": map[string]any{
				"put": map[string]any{
					"tags":        []string{"Suppliers"},
					"summary":     "Update a supplier (Admin only)",
					"operationId": "updateSupplier",
					"parameters":  []map[string]any{pathIntParam("id", "Supplier ID.")},
					"requestBody": map[string]any{
						"required": true,
						"content":  jsonContent(schemaRef("SupplierInput")),
					},
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "Updated supplier.",
							"content":     jsonContent(schemaRef("Supplier")),
						},
					}),
				},
				"delete": map[string]any{
					"tags":        []string{"Suppliers"},
					"summary":     "Delete a supplier (Admin only)",
					"operationId": "deleteSupplier",
					"parameters":  []map[string]any{pathIntParam("id", "Supplier ID.")},
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "Supplier deleted.",
							"content": jsonContent(map[string]any{
								"type":       "object",
								"properties": map[string]any{"deleted": map[string]any{"type": "boolean"}},
							}),
						},
					}),
				},
			},

			"/api/v1/users": map[string]any{
				"get": map[string]any{
					"tags":        []string{"Users & Groups"},
					"summary":     "List tenant workspace users (Admin only)",
					"operationId": "listUsers",
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "Tenant members with role, warehouse scope, and user group.",
							"content": jsonContent(map[string]any{
								"type": "object",
								"properties": map[string]any{
									"users": arrayOf("AccountMember"),
								},
							}),
						},
					}),
				},
				"post": map[string]any{
					"tags":        []string{"Users & Groups"},
					"summary":     "Create or add a user to the tenant workspace (Admin only)",
					"operationId": "createUser",
					"requestBody": map[string]any{
						"required": true,
						"content": jsonContent(map[string]any{
							"type":     "object",
							"required": []string{"email", "full_name", "role"},
							"properties": map[string]any{
								"email":          map[string]any{"type": "string", "format": "email"},
								"full_name":      map[string]any{"type": "string"},
								"password":       map[string]any{"type": "string", "minLength": 8},
								"role":           map[string]any{"type": "string", "enum": []string{"admin", "standard"}},
								"all_warehouses": map[string]any{"type": "boolean"},
								"warehouse_id":   map[string]any{"type": "integer", "format": "int64"},
								"warehouse_ids":  map[string]any{"type": "array", "items": map[string]any{"type": "integer", "format": "int64"}},
								"user_group_id":  map[string]any{"type": "integer", "format": "int64"},
							},
						}),
					},
					"responses": mergeResponses(map[string]any{
						"201": map[string]any{
							"description": "User added to workspace.",
							"content":     jsonContent(schemaRef("AccountMember")),
						},
					}),
				},
			},
			"/api/v1/users/{id}": map[string]any{
				"put": map[string]any{
					"tags":        []string{"Users & Groups"},
					"summary":     "Update a tenant member's role, warehouses, or user group (Admin only)",
					"operationId": "updateUser",
					"parameters":  []map[string]any{pathIntParam("id", "User ID.")},
					"requestBody": map[string]any{
						"required": true,
						"content": jsonContent(map[string]any{
							"type": "object",
							"properties": map[string]any{
								"role":           map[string]any{"type": "string", "enum": []string{"admin", "standard"}},
								"all_warehouses": map[string]any{"type": "boolean"},
								"warehouse_id":   map[string]any{"type": "integer", "format": "int64"},
								"warehouse_ids":  map[string]any{"type": "array", "items": map[string]any{"type": "integer", "format": "int64"}},
								"user_group_id":  map[string]any{"type": "integer", "format": "int64"},
							},
						}),
					},
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "Updated tenant member.",
							"content":     jsonContent(schemaRef("AccountMember")),
						},
					}),
				},
				"delete": map[string]any{
					"tags":        []string{"Users & Groups"},
					"summary":     "Remove a user from the tenant workspace (Admin only)",
					"operationId": "deleteUser",
					"parameters":  []map[string]any{pathIntParam("id", "User ID.")},
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "User removed from workspace.",
							"content": jsonContent(map[string]any{
								"type":       "object",
								"properties": map[string]any{"deleted": map[string]any{"type": "boolean"}},
							}),
						},
					}),
				},
			},

			"/api/v1/user-groups": map[string]any{
				"get": map[string]any{
					"tags":        []string{"Users & Groups"},
					"summary":     "List user groups and scanner permissions (Admin only)",
					"operationId": "listUserGroups",
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "List of user groups.",
							"content": jsonContent(map[string]any{
								"type": "object",
								"properties": map[string]any{
									"user_groups": arrayOf("UserGroup"),
								},
							}),
						},
					}),
				},
				"post": map[string]any{
					"tags":        []string{"Users & Groups"},
					"summary":     "Create a user group (Admin only)",
					"operationId": "createUserGroup",
					"requestBody": map[string]any{
						"required": true,
						"content":  jsonContent(schemaRef("UserGroupInput")),
					},
					"responses": mergeResponses(map[string]any{
						"201": map[string]any{
							"description": "User group created.",
							"content":     jsonContent(schemaRef("UserGroup")),
						},
					}),
				},
			},
			"/api/v1/user-groups/{id}": map[string]any{
				"put": map[string]any{
					"tags":        []string{"Users & Groups"},
					"summary":     "Update a user group's permissions (Admin only)",
					"operationId": "updateUserGroup",
					"parameters":  []map[string]any{pathIntParam("id", "User Group ID.")},
					"requestBody": map[string]any{
						"required": true,
						"content":  jsonContent(schemaRef("UserGroupInput")),
					},
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "Updated user group.",
							"content":     jsonContent(schemaRef("UserGroup")),
						},
					}),
				},
				"delete": map[string]any{
					"tags":        []string{"Users & Groups"},
					"summary":     "Delete a non-default user group (Admin only)",
					"operationId": "deleteUserGroup",
					"parameters":  []map[string]any{pathIntParam("id", "User Group ID.")},
					"responses": mergeResponses(map[string]any{
						"200": map[string]any{
							"description": "User group deleted.",
							"content": jsonContent(map[string]any{
								"type":       "object",
								"properties": map[string]any{"deleted": map[string]any{"type": "boolean"}},
							}),
						},
					}),
				},
			},
		},
		"components": map[string]any{
			"securitySchemes": map[string]any{
				"bearerAuth": map[string]any{
					"type":         "http",
					"scheme":       "bearer",
					"bearerFormat": "ss_live_... API Key or OAuth 2.1 Access Token",
					"description":  "Pass a workspace API Key (`ss_live_...` generated in Control Panel -> Settings -> API Keys) or an OAuth 2.1 access token in `Authorization: Bearer <token>`.",
				},
				"oauth2": map[string]any{
					"type":        "oauth2",
					"description": "Built-in OAuth 2.1 Authorization Server with PKCE (S256) and Dynamic Client Registration.",
					"flows": map[string]any{
						"authorizationCode": map[string]any{
							"authorizationUrl": baseURL + "/oauth/authorize",
							"tokenUrl":         baseURL + "/oauth/token",
							"scopes": map[string]string{
								"mcp:tools": "Invoke StockSlip MCP tools within the chosen workspace",
								"read":      "Read catalog, stock, batches, counts, warehouses, and suppliers",
								"write":     "Create and mutate products, batches, counts, and (for admins) settings",
							},
						},
					},
				},
			},
			"responses": map[string]any{
				"BadRequest": map[string]any{
					"description": "Invalid request payload or query parameters.",
					"content":     jsonContent(schemaRef("ErrorResponse")),
				},
				"Unauthorized": map[string]any{
					"description": "Missing, expired, revoked, or invalid Bearer token.",
					"content":     jsonContent(schemaRef("ErrorResponse")),
				},
				"Forbidden": map[string]any{
					"description": "Caller lacks Admin role, warehouse access, or required ScannerPermissions.",
					"content":     jsonContent(schemaRef("ErrorResponse")),
				},
				"NotFound": map[string]any{
					"description": "Requested resource does not exist in the caller's tenant workspace.",
					"content":     jsonContent(schemaRef("ErrorResponse")),
				},
				"InternalError": map[string]any{
					"description": "Unexpected server error.",
					"content":     jsonContent(schemaRef("ErrorResponse")),
				},
			},
			"schemas": map[string]any{
				"ErrorResponse": map[string]any{
					"type":     "object",
					"required": []string{"error"},
					"properties": map[string]any{
						"error":   map[string]any{"type": "string", "example": "unauthorized"},
						"message": map[string]any{"type": "string", "example": "Missing or invalid Bearer token"},
					},
				},
				"Product": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"id":              map[string]any{"type": "integer", "format": "int64"},
						"account_id":      map[string]any{"type": "integer", "format": "int64"},
						"product_id":      map[string]any{"type": "string", "description": "SKU / internal product code", "example": "SKU-2001-NVY-L"},
						"barcode":         map[string]any{"type": "string", "example": "4006381440042"},
						"name":            map[string]any{"type": "string", "example": "Cotton Crew T-Shirt"},
						"category":        map[string]any{"type": "string", "example": "Apparel"},
						"size":            map[string]any{"type": "string", "description": "Optional apparel/variant size", "example": "L"},
						"color":           map[string]any{"type": "string", "description": "Optional variant color", "example": "Navy"},
						"unit":            map[string]any{"type": "string", "example": "pcs"},
						"cost_price":      map[string]any{"type": []string{"number", "null"}, "format": "double", "description": "Omitted when caller lacks `show_cost_price`."},
						"sell_price":      map[string]any{"type": []string{"number", "null"}, "format": "double", "description": "Omitted when caller lacks `show_sales_price`."},
						"stock_qty":       map[string]any{"type": []string{"integer", "null"}, "description": "Aggregate or scoped stock quantity (omitted when `show_warehouse_stock` is false)."},
						"warehouse_stock": map[string]any{"type": []string{"integer", "null"}, "description": "Stock quantity in the requested warehouse."},
						"min_stock":       map[string]any{"type": "integer"},
						"updated_at":      map[string]any{"type": "string", "format": "date-time"},
						"created_at":      map[string]any{"type": "string", "format": "date-time"},
					},
				},
				"ProductInput": map[string]any{
					"type":     "object",
					"required": []string{"product_id", "name"},
					"properties": map[string]any{
						"product_id": map[string]any{"type": "string", "example": "SKU-2001-NVY-L"},
						"barcode":    map[string]any{"type": "string", "example": "4006381440042"},
						"name":       map[string]any{"type": "string", "example": "Cotton Crew T-Shirt"},
						"category":   map[string]any{"type": "string", "example": "Apparel"},
						"size":       map[string]any{"type": "string", "example": "L"},
						"color":      map[string]any{"type": "string", "example": "Navy"},
						"unit":       map[string]any{"type": "string", "default": "pcs"},
						"cost_price": map[string]any{"type": "number", "format": "double"},
						"sell_price": map[string]any{"type": "number", "format": "double"},
						"min_stock":  map[string]any{"type": "integer", "default": 0},
					},
				},
				"ProductLookupResponse": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"product":  schemaRef("Product"),
						"variants": arrayOf("Product"),
					},
				},
				"ProductPrice": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"id":         map[string]any{"type": "integer", "format": "int64"},
						"product_pk": map[string]any{"type": "integer", "format": "int64"},
						"product_id": map[string]any{"type": "string"},
						"price_type": map[string]any{"type": "string", "enum": []string{"sales", "cost"}},
						"amount":     map[string]any{"type": "number", "format": "double"},
						"updated_at": map[string]any{"type": "string", "format": "date-time"},
					},
				},
				"Batch": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"id":             map[string]any{"type": "integer", "format": "int64"},
						"account_id":     map[string]any{"type": "integer", "format": "int64"},
						"warehouse_id":   map[string]any{"type": "integer", "format": "int64"},
						"warehouse_name": map[string]any{"type": "string"},
						"doc_type":       map[string]any{"type": "string", "enum": []string{"purchase_order", "goods_in"}},
						"price_type":     map[string]any{"type": "string", "enum": []string{"cost", "sales"}},
						"doc_number":     map[string]any{"type": "string", "example": "PO-2026-0001"},
						"status":         map[string]any{"type": "string", "enum": []string{"draft", "submitted", "posted", "cancelled"}},
						"supplier_id":    map[string]any{"type": []string{"integer", "null"}, "format": "int64"},
						"supplier":       map[string]any{"type": "string"},
						"reference":      map[string]any{"type": "string"},
						"notes":          map[string]any{"type": "string"},
						"line_count":     map[string]any{"type": "integer"},
						"total_qty":      map[string]any{"type": "integer"},
						"total_amt":      map[string]any{"type": "number", "format": "double"},
						"created_at":     map[string]any{"type": "string", "format": "date-time"},
						"updated_at":     map[string]any{"type": "string", "format": "date-time"},
						"posted_at":      map[string]any{"type": []string{"string", "null"}, "format": "date-time"},
						"lines":          arrayOf("BatchLine"),
					},
				},
				"BatchLine": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"id":          map[string]any{"type": "integer", "format": "int64"},
						"document_id": map[string]any{"type": "integer", "format": "int64"},
						"product_pk":  map[string]any{"type": "integer", "format": "int64"},
						"product_id":  map[string]any{"type": "string"},
						"barcode":     map[string]any{"type": "string"},
						"name":        map[string]any{"type": "string"},
						"unit":        map[string]any{"type": "string"},
						"qty":         map[string]any{"type": "integer"},
						"unit_price":  map[string]any{"type": "number", "format": "double"},
						"line_total":  map[string]any{"type": "number", "format": "double"},
					},
				},
				"InventoryCount": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"id":             map[string]any{"type": "integer", "format": "int64"},
						"account_id":     map[string]any{"type": "integer", "format": "int64"},
						"warehouse_id":   map[string]any{"type": "integer", "format": "int64"},
						"warehouse_name": map[string]any{"type": "string"},
						"count_number":   map[string]any{"type": "string", "example": "CNT-2026-0001"},
						"location":       map[string]any{"type": "string"},
						"status":         map[string]any{"type": "string", "enum": []string{"open", "applied", "cancelled"}},
						"notes":          map[string]any{"type": "string"},
						"line_count":     map[string]any{"type": "integer"},
						"total_counted":  map[string]any{"type": "integer"},
						"total_variance": map[string]any{"type": "integer"},
						"created_at":     map[string]any{"type": "string", "format": "date-time"},
						"updated_at":     map[string]any{"type": "string", "format": "date-time"},
						"applied_at":     map[string]any{"type": []string{"string", "null"}, "format": "date-time"},
						"lines":          arrayOf("InventoryCountLine"),
					},
				},
				"InventoryCountLine": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"id":          map[string]any{"type": "integer", "format": "int64"},
						"count_id":    map[string]any{"type": "integer", "format": "int64"},
						"product_pk":  map[string]any{"type": "integer", "format": "int64"},
						"product_id":  map[string]any{"type": "string"},
						"barcode":     map[string]any{"type": "string"},
						"name":        map[string]any{"type": "string"},
						"unit":        map[string]any{"type": "string"},
						"system_qty":  map[string]any{"type": "integer"},
						"counted_qty": map[string]any{"type": "integer"},
						"variance":    map[string]any{"type": "integer"},
					},
				},
				"Warehouse": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"id":            map[string]any{"type": "integer", "format": "int64"},
						"account_id":    map[string]any{"type": "integer", "format": "int64"},
						"code":          map[string]any{"type": "string", "example": "WH-MAIN"},
						"name":          map[string]any{"type": "string", "example": "Main Warehouse"},
						"address":       map[string]any{"type": "string"},
						"is_default":    map[string]any{"type": "boolean"},
						"product_count": map[string]any{"type": "integer"},
						"total_stock":   map[string]any{"type": "integer"},
						"created_at":    map[string]any{"type": "string", "format": "date-time"},
					},
				},
				"Supplier": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"id":         map[string]any{"type": "integer", "format": "int64"},
						"account_id": map[string]any{"type": "integer", "format": "int64"},
						"code":       map[string]any{"type": "string", "example": "SUP-ACME"},
						"name":       map[string]any{"type": "string", "example": "Acme Apparel Supply"},
						"email":      map[string]any{"type": "string"},
						"phone":      map[string]any{"type": "string"},
						"address":    map[string]any{"type": "string"},
						"notes":      map[string]any{"type": "string"},
						"created_at": map[string]any{"type": "string", "format": "date-time"},
						"updated_at": map[string]any{"type": "string", "format": "date-time"},
					},
				},
				"SupplierInput": map[string]any{
					"type":     "object",
					"required": []string{"code", "name"},
					"properties": map[string]any{
						"code":    map[string]any{"type": "string", "example": "SUP-ACME"},
						"name":    map[string]any{"type": "string", "example": "Acme Apparel Supply"},
						"email":   map[string]any{"type": "string"},
						"phone":   map[string]any{"type": "string"},
						"address": map[string]any{"type": "string"},
						"notes":   map[string]any{"type": "string"},
					},
				},
				"AccountMember": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"user_id":         map[string]any{"type": "integer", "format": "int64"},
						"email":           map[string]any{"type": "string", "format": "email"},
						"full_name":       map[string]any{"type": "string"},
						"role":            map[string]any{"type": "string", "enum": []string{"admin", "standard"}},
						"all_warehouses":  map[string]any{"type": "boolean"},
						"warehouse_id":    map[string]any{"type": "integer", "format": "int64"},
						"warehouse_name":  map[string]any{"type": "string"},
						"warehouse_ids":   map[string]any{"type": "array", "items": map[string]any{"type": "integer", "format": "int64"}},
						"user_group_id":   map[string]any{"type": "integer", "format": "int64"},
						"user_group_name": map[string]any{"type": "string"},
					},
				},
				"UserGroup": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"id":                   map[string]any{"type": "integer", "format": "int64"},
						"account_id":           map[string]any{"type": "integer", "format": "int64"},
						"name":                 map[string]any{"type": "string"},
						"is_default":           map[string]any{"type": "boolean"},
						"can_price_check":      map[string]any{"type": "boolean"},
						"can_purchase_order":   map[string]any{"type": "boolean"},
						"can_goods_in":         map[string]any{"type": "boolean"},
						"can_stock_take":       map[string]any{"type": "boolean"},
						"show_sales_price":     map[string]any{"type": "boolean"},
						"show_cost_price":      map[string]any{"type": "boolean"},
						"show_warehouse_stock": map[string]any{"type": "boolean"},
						"user_count":           map[string]any{"type": "integer"},
						"created_at":           map[string]any{"type": "string", "format": "date-time"},
					},
				},
				"UserGroupInput": map[string]any{
					"type":     "object",
					"required": []string{"name"},
					"properties": map[string]any{
						"name":                 map[string]any{"type": "string", "example": "Sales Floor Associates"},
						"can_price_check":      map[string]any{"type": "boolean"},
						"can_purchase_order":   map[string]any{"type": "boolean"},
						"can_goods_in":         map[string]any{"type": "boolean"},
						"can_stock_take":       map[string]any{"type": "boolean"},
						"show_sales_price":     map[string]any{"type": "boolean"},
						"show_cost_price":      map[string]any{"type": "boolean"},
						"show_warehouse_stock": map[string]any{"type": "boolean"},
					},
				},
			},
		},
	}
}
