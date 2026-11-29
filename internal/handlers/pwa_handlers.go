package handlers

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"inventory-saas/internal/auth"
	"inventory-saas/internal/models"
)

func (s *Server) handlePWAManifest(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	acc := auth.CurrentAccount(r.Context())
	if acc == nil && slug != "" {
		acc, _ = s.Store.GetAccountBySlug(r.Context(), slug)
	}
	name := "StockSlip"
	if acc != nil && acc.Name != "" {
		name = acc.Name
	}
	if slug == "" && acc != nil {
		slug = acc.Slug
	}
	manifest := map[string]any{
		"name":             name + " Scanner",
		"short_name":       name,
		"description":      "Barcode & Product ID scanner for price check, Purchase Orders, Goods In, and Inventory Counting.",
		"start_url":        "/a/" + slug + "/pwa",
		"scope":            "/a/" + slug + "/pwa",
		"display":          "standalone",
		"background_color": "#0b1120",
		"theme_color":      "#0f172a",
		"icons": []map[string]string{
			{"src": "/static/icons/apple-touch-icon.png?v=7", "sizes": "180x180", "type": "image/png", "purpose": "any"},
			{"src": "/static/icons/icon-192.png?v=7", "sizes": "192x192", "type": "image/png", "purpose": "any"},
			{"src": "/static/icons/icon-192.png?v=7", "sizes": "192x192", "type": "image/png", "purpose": "maskable"},
			{"src": "/static/icons/icon-512.png?v=7", "sizes": "512x512", "type": "image/png", "purpose": "any"},
			{"src": "/static/icons/icon-512.png?v=7", "sizes": "512x512", "type": "image/png", "purpose": "maskable"},
			{"src": "/static/icons/icon-192.svg?v=7", "sizes": "any", "type": "image/svg+xml", "purpose": "any"},
		},
	}
	w.Header().Set("Content-Type", "application/manifest+json")
	_ = json.NewEncoder(w).Encode(manifest)
}

func (s *Server) handlePWAApp(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	user := auth.CurrentUser(r.Context())
	perms := auth.CurrentScannerPermissions(r.Context())
	allowed := auth.AllowedWarehouses(r.Context())
	scopedIDs, activeWHID, activeWHName := resolveWarehouseScope(r)
	if activeWHID == 0 && len(allowed) > 0 {
		activeWHID = allowed[0].ID
		activeWHName = allowed[0].Name
	}
	sampleProducts, _ := s.Store.ListProducts(r.Context(), acc.ID, "", scopedIDs)
	if len(sampleProducts) > 5 {
		sampleProducts = sampleProducts[:5]
	}
	s.renderPage(w, "pwa.html", "pwa/app.html", PageData{
		Title:               acc.Name + " — PWA Scanner",
		User:                user,
		Account:             acc,
		Warehouses:          allowed,
		ActiveWarehouseID:   activeWHID,
		ActiveWarehouseName: activeWHName,
		ScannerPerms:        perms,
		Data: map[string]any{
			"Samples": sampleProducts,
		},
	})
}

func (s *Server) handlePWAPriceCheck(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	perms := auth.CurrentScannerPermissions(r.Context())
	if !perms.CanPriceCheck {
		http.Error(w, "Scan Price module is disabled for your user group", http.StatusForbidden)
		return
	}
	code := strings.TrimSpace(r.FormValue("code"))
	whID := resolveMutationWarehouse(r, "warehouse_id")
	whName := ""
	for _, wh := range auth.AllowedWarehouses(r.Context()) {
		if wh.ID == whID {
			whName = wh.Name
			break
		}
	}
	prod, err := s.Store.LookupProductByCode(r.Context(), acc.ID, code, whID)
	if err != nil {
		s.renderPartial(w, "pwa/price_result.html", map[string]any{
			"Account":       acc,
			"Code":          code,
			"WarehouseID":   whID,
			"WarehouseName": whName,
			"Perms":         perms,
			"Error":         "Lookup error. Please try again.",
		})
		return
	}
	var variants []models.Product
	if prod != nil {
		if list, vErr := s.Store.ListProductVariants(r.Context(), acc.ID, prod.Name, whID); vErr == nil && len(list) > 1 {
			variants = list
		}
	}
	s.renderPartial(w, "pwa/price_result.html", map[string]any{
		"Account":       acc,
		"Code":          code,
		"Product":       prod,
		"Variants":      variants,
		"WarehouseID":   whID,
		"WarehouseName": whName,
		"Perms":         perms,
	})
}

func canAccessDocModule(perms models.ScannerPermissions, docType string) bool {
	if docType == "goods_in" {
		return perms.CanGoodsIn
	}
	if docType == "purchase_order" {
		return perms.CanPurchaseOrder
	}
	return false
}

// --- PWA Document Scanning (Purchase Order & Goods In) ---

func (s *Server) handlePWADocTab(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	perms := auth.CurrentScannerPermissions(r.Context())
	docType := r.PathValue("docType")
	if docType != "purchase_order" && docType != "goods_in" {
		http.NotFound(w, r)
		return
	}
	if !canAccessDocModule(perms, docType) {
		http.Error(w, "This scanner module is disabled for your user group", http.StatusForbidden)
		return
	}
	scopedIDs, _, _ := resolveWarehouseScope(r)
	docs, _ := s.Store.ListDocuments(r.Context(), acc.ID, docType, scopedIDs)
	selectedID := parseInt64(r.URL.Query().Get("doc_id"))
	if selectedID == 0 {
		for _, d := range docs {
			if d.Status == "draft" {
				selectedID = d.ID
				break
			}
		}
		if selectedID == 0 && len(docs) > 0 {
			selectedID = docs[0].ID
		}
	}
	var activeDoc any
	if selectedID > 0 {
		if d, err := s.Store.GetDocumentWithLines(r.Context(), acc.ID, selectedID); err == nil && d != nil {
			if d.WarehouseID == 0 || auth.CanAccessWarehouse(r.Context(), d.WarehouseID) {
				activeDoc = d
			}
		}
	}
	s.renderPartial(w, "pwa/doc_scanner.html", map[string]any{
		"Account":    acc,
		"DocType":    docType,
		"Docs":       docs,
		"ActiveDoc":  activeDoc,
		"Warehouses": auth.AllowedWarehouses(r.Context()),
	})
}

func (s *Server) handlePWADocCreate(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	user := auth.CurrentUser(r.Context())
	perms := auth.CurrentScannerPermissions(r.Context())
	docType := r.PathValue("docType")
	if docType != "purchase_order" && docType != "goods_in" {
		http.NotFound(w, r)
		return
	}
	if !canAccessDocModule(perms, docType) {
		http.Error(w, "This scanner module is disabled for your user group", http.StatusForbidden)
		return
	}
	whID := resolveMutationWarehouse(r, "warehouse_id")
	priceType := r.FormValue("price_type")
	if priceType != models.PriceTypeSales && priceType != models.PriceTypeCost {
		priceType = models.PriceTypeCost
	}
	doc, err := s.Store.CreateDocument(r.Context(), acc.ID, user.ID, whID, docType, priceType,
		r.FormValue("supplier"), r.FormValue("reference"), "Created from PWA Scanner")
	if err != nil {
		http.Error(w, "Failed to create document", http.StatusInternalServerError)
		return
	}
	scopedIDs, _, _ := resolveWarehouseScope(r)
	docs, _ := s.Store.ListDocuments(r.Context(), acc.ID, docType, scopedIDs)
	fullDoc, _ := s.Store.GetDocumentWithLines(r.Context(), acc.ID, doc.ID)
	s.renderPartial(w, "pwa/doc_scanner.html", map[string]any{
		"Account":    acc,
		"DocType":    docType,
		"Docs":       docs,
		"ActiveDoc":  fullDoc,
		"Warehouses": auth.AllowedWarehouses(r.Context()),
		"Flash":      "Created " + doc.DocNumber,
	})
}

func (s *Server) handlePWADocScan(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	perms := auth.CurrentScannerPermissions(r.Context())
	docType := r.PathValue("docType")
	if !canAccessDocModule(perms, docType) {
		http.Error(w, "This scanner module is disabled for your user group", http.StatusForbidden)
		return
	}
	docID := parseInt64(r.PathValue("id"))
	code := strings.TrimSpace(r.FormValue("code"))
	qty, qtyErr := parseQty(r.FormValue("qty"), models.WholeQty(1))
	if qtyErr != nil {
		http.Error(w, qtyErr.Error(), http.StatusBadRequest)
		return
	}

	prod, err := s.Store.ScanProductIntoDocument(r.Context(), acc.ID, docID, code, qty)
	doc, _ := s.Store.GetDocumentWithLines(r.Context(), acc.ID, docID)

	var scanMsg, scanErr string
	if err != nil {
		scanErr = err.Error()
	} else if prod == nil {
		scanErr = "Product not found for code: " + code
	} else {
		scanMsg = "Scanned " + prod.Name + " (" + prod.ProductID + ")"
	}

	s.renderPartial(w, "pwa/doc_lines.html", map[string]any{
		"Account":   acc,
		"DocType":   docType,
		"ActiveDoc": doc,
		"ScanMsg":   scanMsg,
		"ScanErr":   scanErr,
	})
}

func (s *Server) handlePWADocLineQty(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	perms := auth.CurrentScannerPermissions(r.Context())
	docType := r.PathValue("docType")
	if !canAccessDocModule(perms, docType) {
		http.Error(w, "This scanner module is disabled for your user group", http.StatusForbidden)
		return
	}
	docID := parseInt64(r.PathValue("id"))
	lineID := parseInt64(r.PathValue("lineId"))
	qty, qtyErr := parseQty(r.FormValue("qty"), 0)
	if qtyErr != nil {
		http.Error(w, qtyErr.Error(), http.StatusBadRequest)
		return
	}

	_ = s.Store.UpdateDocumentLineQty(r.Context(), acc.ID, docID, lineID, qty)
	doc, _ := s.Store.GetDocumentWithLines(r.Context(), acc.ID, docID)
	s.renderPartial(w, "pwa/doc_lines.html", map[string]any{
		"Account":   acc,
		"DocType":   docType,
		"ActiveDoc": doc,
	})
}

func (s *Server) handlePWADocFinalize(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	perms := auth.CurrentScannerPermissions(r.Context())
	docType := r.PathValue("docType")
	if !canAccessDocModule(perms, docType) {
		http.Error(w, "This scanner module is disabled for your user group", http.StatusForbidden)
		return
	}
	docID := parseInt64(r.PathValue("id"))

	var err error
	var msg string
	if docType == "goods_in" {
		err = s.Store.PostGoodsIn(r.Context(), acc.ID, docID)
		msg = "Goods In posted! Warehouse stock has been updated."
	} else {
		err = s.Store.SubmitPurchaseOrder(r.Context(), acc.ID, docID)
		msg = "Purchase Order submitted!"
	}

	scopedIDs, _, _ := resolveWarehouseScope(r)
	docs, _ := s.Store.ListDocuments(r.Context(), acc.ID, docType, scopedIDs)
	doc, _ := s.Store.GetDocumentWithLines(r.Context(), acc.ID, docID)
	var errMsg string
	if err != nil {
		errMsg = err.Error()
		msg = ""
	}
	s.renderPartial(w, "pwa/doc_scanner.html", map[string]any{
		"Account":    acc,
		"DocType":    docType,
		"Docs":       docs,
		"ActiveDoc":  doc,
		"Warehouses": auth.AllowedWarehouses(r.Context()),
		"Flash":      msg,
		"Error":      errMsg,
	})
}

// --- PWA Inventory Counting ---

func (s *Server) handlePWACountTab(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	if !auth.CurrentScannerPermissions(r.Context()).CanStockTake {
		http.Error(w, "Stock Take module is disabled for your user group", http.StatusForbidden)
		return
	}
	scopedIDs, _, _ := resolveWarehouseScope(r)
	counts, _ := s.Store.ListInventoryCounts(r.Context(), acc.ID, scopedIDs)
	selectedID := parseInt64(r.URL.Query().Get("count_id"))
	if selectedID == 0 {
		for _, c := range counts {
			if c.Status == "open" {
				selectedID = c.ID
				break
			}
		}
		if selectedID == 0 && len(counts) > 0 {
			selectedID = counts[0].ID
		}
	}
	var activeCount any
	if selectedID > 0 {
		if c, err := s.Store.GetInventoryCountWithLines(r.Context(), acc.ID, selectedID); err == nil && c != nil {
			if c.WarehouseID == 0 || auth.CanAccessWarehouse(r.Context(), c.WarehouseID) {
				activeCount = c
			}
		}
	}
	s.renderPartial(w, "pwa/count_scanner.html", map[string]any{
		"Account":     acc,
		"Counts":      counts,
		"ActiveCount": activeCount,
		"Warehouses":  auth.AllowedWarehouses(r.Context()),
	})
}

func (s *Server) handlePWACountCreate(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	user := auth.CurrentUser(r.Context())
	if !auth.CurrentScannerPermissions(r.Context()).CanStockTake {
		http.Error(w, "Stock Take module is disabled for your user group", http.StatusForbidden)
		return
	}
	whID := resolveMutationWarehouse(r, "warehouse_id")
	cnt, err := s.Store.CreateInventoryCount(r.Context(), acc.ID, user.ID, whID,
		r.FormValue("location"), "Started from PWA Scanner")
	if err != nil {
		http.Error(w, "Failed to create count", http.StatusInternalServerError)
		return
	}
	scopedIDs, _, _ := resolveWarehouseScope(r)
	counts, _ := s.Store.ListInventoryCounts(r.Context(), acc.ID, scopedIDs)
	fullCnt, _ := s.Store.GetInventoryCountWithLines(r.Context(), acc.ID, cnt.ID)
	s.renderPartial(w, "pwa/count_scanner.html", map[string]any{
		"Account":     acc,
		"Counts":      counts,
		"ActiveCount": fullCnt,
		"Warehouses":  auth.AllowedWarehouses(r.Context()),
		"Flash":       "Started " + cnt.CountNumber,
	})
}

func (s *Server) handlePWACountScan(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	if !auth.CurrentScannerPermissions(r.Context()).CanStockTake {
		http.Error(w, "Stock Take module is disabled for your user group", http.StatusForbidden)
		return
	}
	cntID := parseInt64(r.PathValue("id"))
	code := strings.TrimSpace(r.FormValue("code"))
	qty, qtyErr := parseQty(r.FormValue("qty"), models.WholeQty(1))
	if qtyErr != nil {
		http.Error(w, qtyErr.Error(), http.StatusBadRequest)
		return
	}

	prod, err := s.Store.ScanProductIntoCount(r.Context(), acc.ID, cntID, code, qty)
	cnt, _ := s.Store.GetInventoryCountWithLines(r.Context(), acc.ID, cntID)

	var scanMsg, scanErr string
	if err != nil {
		scanErr = err.Error()
	} else if prod == nil {
		scanErr = "Product not found for code: " + code
	} else {
		scanMsg = "Counted +1 " + prod.Name + " (" + prod.ProductID + ")"
	}

	s.renderPartial(w, "pwa/count_lines.html", map[string]any{
		"Account":     acc,
		"ActiveCount": cnt,
		"ScanMsg":     scanMsg,
		"ScanErr":     scanErr,
	})
}

func (s *Server) handlePWACountLineQty(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	if !auth.CurrentScannerPermissions(r.Context()).CanStockTake {
		http.Error(w, "Stock Take module is disabled for your user group", http.StatusForbidden)
		return
	}
	cntID := parseInt64(r.PathValue("id"))
	lineID := parseInt64(r.PathValue("lineId"))
	qty, qtyErr := parseQty(r.FormValue("qty"), models.WholeQty(-1))
	if qtyErr != nil {
		http.Error(w, qtyErr.Error(), http.StatusBadRequest)
		return
	}

	_ = s.Store.SetCountLineQty(r.Context(), acc.ID, cntID, lineID, qty)
	cnt, _ := s.Store.GetInventoryCountWithLines(r.Context(), acc.ID, cntID)
	s.renderPartial(w, "pwa/count_lines.html", map[string]any{
		"Account":     acc,
		"ActiveCount": cnt,
	})
}

func (s *Server) handlePWACountApply(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	if !auth.CurrentScannerPermissions(r.Context()).CanStockTake {
		http.Error(w, "Stock Take module is disabled for your user group", http.StatusForbidden)
		return
	}
	cntID := parseInt64(r.PathValue("id"))
	err := s.Store.ApplyInventoryCount(r.Context(), acc.ID, cntID)
	scopedIDs, _, _ := resolveWarehouseScope(r)
	counts, _ := s.Store.ListInventoryCounts(r.Context(), acc.ID, scopedIDs)
	cnt, _ := s.Store.GetInventoryCountWithLines(r.Context(), acc.ID, cntID)
	var msg, errMsg string
	if err != nil {
		errMsg = err.Error()
	} else {
		msg = "Inventory count applied! Warehouse stock levels have been reconciled."
	}
	s.renderPartial(w, "pwa/count_scanner.html", map[string]any{
		"Account":     acc,
		"Counts":      counts,
		"ActiveCount": cnt,
		"Warehouses":  auth.AllowedWarehouses(r.Context()),
		"Flash":       msg,
		"Error":       errMsg,
	})
}

// --- PWA Offline IndexedDB Sync API ---

type pwaSyncPermsJSON struct {
	CanPriceCheck      bool `json:"can_price_check"`
	CanPurchaseOrder   bool `json:"can_purchase_order"`
	CanGoodsIn         bool `json:"can_goods_in"`
	CanStockTake       bool `json:"can_stock_take"`
	ShowSalesPrice     bool `json:"show_sales_price"`
	ShowCostPrice      bool `json:"show_cost_price"`
	ShowWarehouseStock bool `json:"show_warehouse_stock"`
}

type pwaSyncWarehouseJSON struct {
	ID   int64  `json:"id"`
	Code string `json:"code"`
	Name string `json:"name"`
}

func filterPWASyncProduct(p models.PWASyncProduct, perms models.ScannerPermissions, isAdmin bool) models.PWASyncProduct {
	if !perms.ShowSalesPrice {
		p.SellPrice = nil
	}
	if !perms.ShowCostPrice {
		p.CostPrice = nil
	}
	if !perms.ShowWarehouseStock {
		p.WarehouseStocks = nil
		p.StockQty = nil
	} else if !isAdmin {
		p.StockQty = nil
	}
	return p
}

func (s *Server) handlePWACatalogSync(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	perms := auth.CurrentScannerPermissions(r.Context())
	allowed := auth.AllowedWarehouses(r.Context())

	whIDs := make([]int64, 0, len(allowed))
	whPayload := make([]pwaSyncWarehouseJSON, 0, len(allowed))
	for _, wh := range allowed {
		whIDs = append(whIDs, wh.ID)
		whPayload = append(whPayload, pwaSyncWarehouseJSON{
			ID:   wh.ID,
			Code: wh.Code,
			Name: wh.Name,
		})
	}

	var since *time.Time
	fullSync := true
	if rawSince := strings.TrimSpace(r.URL.Query().Get("since")); rawSince != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, rawSince); err == nil {
			since = &parsed
			fullSync = false
		} else if parsed, err := time.Parse(time.RFC3339, rawSince); err == nil {
			since = &parsed
			fullSync = false
		}
	}

	products, err := s.Store.ListProductsForPWASync(r.Context(), acc.ID, whIDs, since)
	if err != nil {
		http.Error(w, "Failed to load catalog for sync", http.StatusInternalServerError)
		return
	}

	isAdmin := acc.IsAdmin()
	filtered := make([]models.PWASyncProduct, 0, len(products))
	for _, p := range products {
		filtered = append(filtered, filterPWASyncProduct(p, perms, isAdmin))
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"account_id": acc.ID,
		"slug":       acc.Slug,
		"currency":   acc.Currency,
		"is_admin":   isAdmin,
		"synced_at":  time.Now().UTC().Format(time.RFC3339Nano),
		"full_sync":  fullSync,
		"perms": pwaSyncPermsJSON{
			CanPriceCheck:      perms.CanPriceCheck,
			CanPurchaseOrder:   perms.CanPurchaseOrder,
			CanGoodsIn:         perms.CanGoodsIn,
			CanStockTake:       perms.CanStockTake,
			ShowSalesPrice:     perms.ShowSalesPrice,
			ShowCostPrice:      perms.ShowCostPrice,
			ShowWarehouseStock: perms.ShowWarehouseStock,
		},
		"warehouses": whPayload,
		"products":   filtered,
	})
}

type pwaSyncEventRequest struct {
	IdempotencyKey string `json:"idempotency_key"`
	Type           string `json:"type"`     // "doc_scan" or "count_scan"
	DocType        string `json:"doc_type"` // "purchase_order" or "goods_in"
	DocID          int64  `json:"doc_id"`
	CountID        int64  `json:"count_id"`
	Code           string `json:"code"`
	Qty            models.Qty    `json:"qty"`
}

type pwaSyncBatchRequest struct {
	Events []pwaSyncEventRequest `json:"events"`
}

type pwaSyncEventResult struct {
	IdempotencyKey string `json:"idempotency_key"`
	Status         string `json:"status"` // "synced", "duplicate", "error"
	Message        string `json:"message,omitempty"`
	Error          string `json:"error,omitempty"`
}

func (s *Server) handlePWASyncEvents(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	perms := auth.CurrentScannerPermissions(r.Context())

	var req pwaSyncBatchRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "Invalid sync payload", http.StatusBadRequest)
		return
	}

	results := make([]pwaSyncEventResult, 0, len(req.Events))
	for _, ev := range req.Events {
		key := strings.TrimSpace(ev.IdempotencyKey)
		code := strings.TrimSpace(ev.Code)
		qty := ev.Qty
		if qty <= 0 {
			qty = models.WholeQty(1)
		}
		if key == "" || code == "" {
			results = append(results, pwaSyncEventResult{
				IdempotencyKey: key,
				Status:         "error",
				Error:          "Missing idempotency_key or code",
			})
			continue
		}

		switch ev.Type {
		case "doc_scan":
			if !canAccessDocModule(perms, ev.DocType) {
				results = append(results, pwaSyncEventResult{
					IdempotencyKey: key,
					Status:         "error",
					Error:          "Scanner module is disabled for your user group",
				})
				continue
			}
			doc, err := s.Store.GetDocumentWithLines(r.Context(), acc.ID, ev.DocID)
			if err != nil || doc == nil || doc.DocType != ev.DocType {
				results = append(results, pwaSyncEventResult{
					IdempotencyKey: key,
					Status:         "error",
					Error:          "Target document not found",
				})
				continue
			}
			if doc.WarehouseID > 0 && !auth.CanAccessWarehouse(r.Context(), doc.WarehouseID) {
				results = append(results, pwaSyncEventResult{
					IdempotencyKey: key,
					Status:         "error",
					Error:          "Warehouse access denied",
				})
				continue
			}
			claimed, err := s.Store.ClaimPWASyncEvent(r.Context(), acc.ID, key, "doc_scan")
			if err != nil {
				results = append(results, pwaSyncEventResult{
					IdempotencyKey: key,
					Status:         "error",
					Error:          "Failed to record sync event",
				})
				continue
			}
			if !claimed {
				results = append(results, pwaSyncEventResult{
					IdempotencyKey: key,
					Status:         "duplicate",
					Message:        "Already synced",
				})
				continue
			}
			prod, err := s.Store.ScanProductIntoDocument(r.Context(), acc.ID, ev.DocID, code, qty)
			if err != nil {
				s.Store.ReleasePWASyncEvent(r.Context(), acc.ID, key)
				results = append(results, pwaSyncEventResult{
					IdempotencyKey: key,
					Status:         "error",
					Error:          err.Error(),
				})
				continue
			}
			if prod == nil {
				s.Store.ReleasePWASyncEvent(r.Context(), acc.ID, key)
				results = append(results, pwaSyncEventResult{
					IdempotencyKey: key,
					Status:         "error",
					Error:          "Product not found for code: " + code,
				})
				continue
			}
			results = append(results, pwaSyncEventResult{
				IdempotencyKey: key,
				Status:         "synced",
				Message:        "Synced " + prod.Name + " (" + prod.ProductID + ")",
			})

		case "count_scan":
			if !perms.CanStockTake {
				results = append(results, pwaSyncEventResult{
					IdempotencyKey: key,
					Status:         "error",
					Error:          "Stock Take module is disabled for your user group",
				})
				continue
			}
			cnt, err := s.Store.GetInventoryCountWithLines(r.Context(), acc.ID, ev.CountID)
			if err != nil || cnt == nil {
				results = append(results, pwaSyncEventResult{
					IdempotencyKey: key,
					Status:         "error",
					Error:          "Target inventory count not found",
				})
				continue
			}
			if cnt.WarehouseID > 0 && !auth.CanAccessWarehouse(r.Context(), cnt.WarehouseID) {
				results = append(results, pwaSyncEventResult{
					IdempotencyKey: key,
					Status:         "error",
					Error:          "Warehouse access denied",
				})
				continue
			}
			claimed, err := s.Store.ClaimPWASyncEvent(r.Context(), acc.ID, key, "count_scan")
			if err != nil {
				results = append(results, pwaSyncEventResult{
					IdempotencyKey: key,
					Status:         "error",
					Error:          "Failed to record sync event",
				})
				continue
			}
			if !claimed {
				results = append(results, pwaSyncEventResult{
					IdempotencyKey: key,
					Status:         "duplicate",
					Message:        "Already synced",
				})
				continue
			}
			prod, err := s.Store.ScanProductIntoCount(r.Context(), acc.ID, ev.CountID, code, qty)
			if err != nil {
				s.Store.ReleasePWASyncEvent(r.Context(), acc.ID, key)
				results = append(results, pwaSyncEventResult{
					IdempotencyKey: key,
					Status:         "error",
					Error:          err.Error(),
				})
				continue
			}
			if prod == nil {
				s.Store.ReleasePWASyncEvent(r.Context(), acc.ID, key)
				results = append(results, pwaSyncEventResult{
					IdempotencyKey: key,
					Status:         "error",
					Error:          "Product not found for code: " + code,
				})
				continue
			}
			results = append(results, pwaSyncEventResult{
				IdempotencyKey: key,
				Status:         "synced",
				Message:        "Synced count " + prod.Name + " (" + prod.ProductID + ")",
			})

		default:
			results = append(results, pwaSyncEventResult{
				IdempotencyKey: key,
				Status:         "error",
				Error:          "Unsupported sync event type: " + ev.Type,
			})
		}
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"synced_at": time.Now().UTC().Format(time.RFC3339Nano),
		"results":   results,
	})
}
