package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"inventory-saas/internal/auth"
	"inventory-saas/internal/db"
	"inventory-saas/internal/models"
)

var (
	errMissingBearer = errors.New("missing or malformed Authorization Bearer token")
	errInvalidBearer = errors.New("invalid or revoked Bearer token")

	// oauthBearerValidator is registered by the OAuth module (e.g. oauth_handlers.go)
	// so authenticateBearer can validate OAuth 2.1 access tokens without merge conflicts.
	oauthBearerValidator func(ctx context.Context, s *Server, token string) (*models.BearerIdentity, error)
)

// RegisterOAuthBearerValidator registers the OAuth 2.1 Bearer token validator hook.
func RegisterOAuthBearerValidator(fn func(ctx context.Context, s *Server, token string) (*models.BearerIdentity, error)) {
	oauthBearerValidator = fn
}

func (s *Server) validateOAuthBearer(ctx context.Context, token string) (*models.BearerIdentity, error) {
	if oauthBearerValidator == nil {
		return nil, errInvalidBearer
	}
	return oauthBearerValidator(ctx, s, token)
}

// BuildBearerIdentity resolves the user, tenant account membership, allowed warehouses,
// and scanner permissions for an authenticated API key or OAuth access token.
func (s *Server) BuildBearerIdentity(ctx context.Context, accountID, userID int64, scopes []string, authMethod string) (*models.BearerIdentity, error) {
	if s.Store == nil {
		return nil, errInvalidBearer
	}
	user, err := s.Store.GetUserByID(ctx, userID)
	if err != nil || user == nil {
		return nil, errInvalidBearer
	}
	acc, err := s.Store.GetAccountForUserByID(ctx, accountID, userID)
	if err != nil || acc == nil {
		return nil, errInvalidBearer
	}
	whs, err := s.Store.ListAllowedWarehouses(ctx, acc.ID, user.ID)
	if err != nil {
		return nil, err
	}
	perms := models.FullScannerPermissions()
	if !acc.IsAdmin() {
		if p, err := s.Store.GetScannerPermissionsForUser(ctx, acc.ID, user.ID); err == nil {
			perms = p
		}
	}
	return &models.BearerIdentity{
		UserID:            user.ID,
		AccountID:         acc.ID,
		Account:           acc,
		User:              user,
		AllowedWarehouses: whs,
		Perms:             perms,
		Scopes:            scopes,
		AuthMethod:        authMethod,
	}, nil
}

// authenticateBearer validates Authorization: Bearer <token> against API keys (SHA-256)
// and falls back to the registered OAuth 2.1 token validator.
func (s *Server) authenticateBearer(r *http.Request) (*models.BearerIdentity, error) {
	rawHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	if rawHeader == "" {
		return nil, errMissingBearer
	}
	parts := strings.SplitN(rawHeader, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return nil, errMissingBearer
	}
	token := strings.TrimSpace(parts[1])
	if token == "" {
		return nil, errMissingBearer
	}

	// 1. Check tenant API keys (SHA-256 hash lookup)
	if s.Store != nil {
		keyHash := db.HashAPIKey(token)
		apiKey, err := s.Store.LookupAPIKeyByHash(r.Context(), keyHash)
		if err != nil {
			return nil, err
		}
		if apiKey != nil {
			ident, err := s.BuildBearerIdentity(r.Context(), apiKey.AccountID, apiKey.UserID, strings.Fields(apiKey.Scopes), "api_key")
			if err != nil {
				return nil, err
			}
			go func(id int64) {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				_ = s.Store.TouchAPIKeyLastUsed(ctx, id)
			}(apiKey.ID)
			return ident, nil
		}
	}

	// 2. Fallback to OAuth 2.1 access tokens
	if ident, err := s.validateOAuthBearer(r.Context(), token); err == nil && ident != nil {
		return ident, nil
	}
	return nil, errInvalidBearer
}

type apiHandlerFunc func(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity)

func (s *Server) withAPIAuth(requiredScope string, adminOnly bool, fn apiHandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ident, err := s.authenticateBearer(r)
		if err != nil {
			w.Header().Set("WWW-Authenticate", `Bearer realm="StockSlip API"`)
			writeAPIError(w, http.StatusUnauthorized, "unauthorized: valid Bearer API key or OAuth token required")
			return
		}
		if requiredScope != "" && !ident.HasScope(requiredScope) {
			writeAPIError(w, http.StatusForbidden, fmt.Sprintf("insufficient scope: %q required", requiredScope))
			return
		}
		if adminOnly && !ident.IsAdmin() {
			writeAPIError(w, http.StatusForbidden, "admin role required")
			return
		}
		fn(w, r, ident)
	}
}

func (s *Server) registerAPIRoutes(mux *http.ServeMux) {
	// Batches (Purchase Orders & Goods In)
	mux.HandleFunc("GET /api/v1/batches", s.withAPIAuth("read", false, s.apiListBatches))
	mux.HandleFunc("POST /api/v1/batches", s.withAPIAuth("write", false, s.apiCreateBatch))
	mux.HandleFunc("GET /api/v1/batches/{id}", s.withAPIAuth("read", false, s.apiGetBatch))
	mux.HandleFunc("POST /api/v1/batches/{id}/scan", s.withAPIAuth("write", false, s.apiScanBatch))
	mux.HandleFunc("PUT /api/v1/batches/{id}/lines/{lineId}", s.withAPIAuth("write", false, s.apiUpdateBatchLine))
	mux.HandleFunc("POST /api/v1/batches/{id}/submit", s.withAPIAuth("write", false, s.apiSubmitBatch))
	mux.HandleFunc("POST /api/v1/batches/{id}/post", s.withAPIAuth("write", false, s.apiPostBatch))

	// Inventory Counts
	mux.HandleFunc("GET /api/v1/counts", s.withAPIAuth("read", false, s.apiListCounts))
	mux.HandleFunc("POST /api/v1/counts", s.withAPIAuth("write", false, s.apiCreateCount))
	mux.HandleFunc("GET /api/v1/counts/{id}", s.withAPIAuth("read", false, s.apiGetCount))
	mux.HandleFunc("POST /api/v1/counts/{id}/scan", s.withAPIAuth("write", false, s.apiScanCount))
	mux.HandleFunc("PUT /api/v1/counts/{id}/lines/{lineId}", s.withAPIAuth("write", false, s.apiUpdateCountLine))
	mux.HandleFunc("POST /api/v1/counts/{id}/apply", s.withAPIAuth("write", false, s.apiApplyCount))

	// Products & Prices
	mux.HandleFunc("GET /api/v1/products", s.withAPIAuth("read", false, s.apiListProducts))
	mux.HandleFunc("POST /api/v1/products", s.withAPIAuth("write", false, s.apiCreateProduct))
	mux.HandleFunc("GET /api/v1/products/lookup", s.withAPIAuth("read", false, s.apiLookupProduct))
	mux.HandleFunc("PUT /api/v1/products/{id}", s.withAPIAuth("write", false, s.apiUpdateProduct))
	mux.HandleFunc("DELETE /api/v1/products/{id}", s.withAPIAuth("write", true, s.apiDeleteProduct))
	mux.HandleFunc("GET /api/v1/products/{id}/prices", s.withAPIAuth("read", false, s.apiGetProductPrices))
	mux.HandleFunc("PUT /api/v1/products/{id}/prices/{priceType}", s.withAPIAuth("write", true, s.apiUpdateProductPrice))

	// Warehouses
	mux.HandleFunc("GET /api/v1/warehouses", s.withAPIAuth("read", false, s.apiListWarehouses))
	mux.HandleFunc("POST /api/v1/warehouses", s.withAPIAuth("write", true, s.apiCreateWarehouse))
	mux.HandleFunc("PUT /api/v1/warehouses/{id}", s.withAPIAuth("write", true, s.apiUpdateWarehouse))
	mux.HandleFunc("DELETE /api/v1/warehouses/{id}", s.withAPIAuth("write", true, s.apiDeleteWarehouse))

	// Suppliers
	mux.HandleFunc("GET /api/v1/suppliers", s.withAPIAuth("read", false, s.apiListSuppliers))
	mux.HandleFunc("POST /api/v1/suppliers", s.withAPIAuth("write", true, s.apiCreateSupplier))
	mux.HandleFunc("PUT /api/v1/suppliers/{id}", s.withAPIAuth("write", true, s.apiUpdateSupplier))
	mux.HandleFunc("DELETE /api/v1/suppliers/{id}", s.withAPIAuth("write", true, s.apiDeleteSupplier))

	// Users & User Groups (admin only)
	mux.HandleFunc("GET /api/v1/users", s.withAPIAuth("read", true, s.apiListUsers))
	mux.HandleFunc("POST /api/v1/users", s.withAPIAuth("write", true, s.apiCreateUser))
	mux.HandleFunc("PUT /api/v1/users/{id}", s.withAPIAuth("write", true, s.apiUpdateUser))
	mux.HandleFunc("DELETE /api/v1/users/{id}", s.withAPIAuth("write", true, s.apiDeleteUser))

	mux.HandleFunc("GET /api/v1/user-groups", s.withAPIAuth("read", true, s.apiListUserGroups))
	mux.HandleFunc("POST /api/v1/user-groups", s.withAPIAuth("write", true, s.apiCreateUserGroup))
	mux.HandleFunc("PUT /api/v1/user-groups/{id}", s.withAPIAuth("write", true, s.apiUpdateUserGroup))
	mux.HandleFunc("DELETE /api/v1/user-groups/{id}", s.withAPIAuth("write", true, s.apiDeleteUserGroup))
}

// --- JSON Helpers & DTOs ---

func writeAPIJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeAPIError(w http.ResponseWriter, status int, msg string) {
	writeAPIJSON(w, status, map[string]string{"error": msg})
}

func decodeAPIJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	if err := dec.Decode(dst); err != nil {
		return err
	}
	return nil
}

func resolveAPIWarehouseFilter(id *models.BearerIdentity, requestedWHID int64) ([]int64, error) {
	if requestedWHID > 0 {
		if !id.CanAccessWarehouse(requestedWHID) {
			return nil, fmt.Errorf("warehouse %d is not accessible to this user", requestedWHID)
		}
		return []int64{requestedWHID}, nil
	}
	if id.IsAdmin() && id.Account.AllWarehouses {
		return nil, nil // unscoped across all tenant warehouses
	}
	return id.AllowedWarehouseIDs(), nil
}

func resolveAPIWriteWarehouse(id *models.BearerIdentity, requestedWHID int64) (int64, error) {
	if requestedWHID > 0 {
		if !id.CanAccessWarehouse(requestedWHID) {
			return 0, fmt.Errorf("warehouse %d is not accessible to this user", requestedWHID)
		}
		return requestedWHID, nil
	}
	if len(id.AllowedWarehouses) == 0 {
		return 0, fmt.Errorf("no warehouse assigned to this user")
	}
	return id.AllowedWarehouses[0].ID, nil
}

type apiProductDTO struct {
	ID             int64     `json:"id"`
	AccountID      int64     `json:"account_id"`
	ProductID      string    `json:"product_id"`
	Barcode        string    `json:"barcode"`
	Name           string    `json:"name"`
	Category       string    `json:"category"`
	Size           string    `json:"size,omitempty"`
	Color          string    `json:"color,omitempty"`
	Unit           string    `json:"unit"`
	CostPrice      *float64  `json:"cost_price,omitempty"`
	SellPrice      *float64  `json:"sell_price,omitempty"`
	StockQty       *models.Qty      `json:"stock_qty,omitempty"`
	WarehouseStock *models.Qty      `json:"warehouse_stock,omitempty"`
	MinStock       models.Qty       `json:"min_stock"`
	UpdatedAt      time.Time `json:"updated_at"`
	CreatedAt      time.Time `json:"created_at"`
}

func toAPIProduct(p models.Product, id *models.BearerIdentity) apiProductDTO {
	dto := apiProductDTO{
		ID:        p.ID,
		AccountID: p.AccountID,
		ProductID: p.ProductID,
		Barcode:   p.Barcode,
		Name:      p.Name,
		Category:  p.Category,
		Size:      p.Size,
		Color:     p.Color,
		Unit:      p.Unit,
		MinStock:  p.MinStock,
		UpdatedAt: p.UpdatedAt,
		CreatedAt: p.CreatedAt,
	}
	if id.IsAdmin() || id.Perms.ShowCostPrice {
		v := p.CostPrice
		dto.CostPrice = &v
	}
	if id.IsAdmin() || id.Perms.ShowSalesPrice {
		v := p.SellPrice
		dto.SellPrice = &v
	}
	if id.IsAdmin() || id.Perms.ShowWarehouseStock {
		ws := p.WarehouseStock
		dto.WarehouseStock = &ws
		if id.IsAdmin() {
			tot := p.StockQty
			dto.StockQty = &tot
		}
	}
	return dto
}

type apiDocumentLineDTO struct {
	ID         int64   `json:"id"`
	DocumentID int64   `json:"document_id"`
	ProductPK  int64   `json:"product_pk"`
	ProductID  string  `json:"product_id"`
	Barcode    string  `json:"barcode"`
	Name       string  `json:"name"`
	Unit       string  `json:"unit"`
	Qty        models.Qty     `json:"qty"`
	UnitPrice  float64 `json:"unit_price"`
	LineTotal  float64 `json:"line_total"`
}

type apiDocumentDTO struct {
	ID            int64                `json:"id"`
	AccountID     int64                `json:"account_id"`
	WarehouseID   int64                `json:"warehouse_id"`
	WarehouseName string               `json:"warehouse_name,omitempty"`
	DocType       string               `json:"doc_type"`
	PriceType     string               `json:"price_type"`
	DocNumber     string               `json:"doc_number"`
	Status        string               `json:"status"`
	Supplier      string               `json:"supplier"`
	Reference     string               `json:"reference"`
	Notes         string               `json:"notes"`
	LineCount     int                  `json:"line_count"`
	TotalQty      models.Qty                  `json:"total_qty"`
	TotalAmt      float64              `json:"total_amt"`
	CreatedAt     time.Time            `json:"created_at"`
	UpdatedAt     time.Time            `json:"updated_at"`
	PostedAt      *time.Time           `json:"posted_at,omitempty"`
	Lines         []apiDocumentLineDTO `json:"lines,omitempty"`
}

func toAPIDocument(d models.Document) apiDocumentDTO {
	out := apiDocumentDTO{
		ID:            d.ID,
		AccountID:     d.AccountID,
		WarehouseID:   d.WarehouseID,
		WarehouseName: d.WarehouseName,
		DocType:       d.DocType,
		PriceType:     d.PriceType,
		DocNumber:     d.DocNumber,
		Status:        d.Status,
		Supplier:      d.Supplier,
		Reference:     d.Reference,
		Notes:         d.Notes,
		LineCount:     d.LineCount,
		TotalQty:      d.TotalQty,
		TotalAmt:      d.TotalAmt,
		CreatedAt:     d.CreatedAt,
		UpdatedAt:     d.UpdatedAt,
		PostedAt:      d.PostedAt,
	}
	if len(d.Lines) > 0 {
		out.Lines = make([]apiDocumentLineDTO, 0, len(d.Lines))
		for _, l := range d.Lines {
			out.Lines = append(out.Lines, apiDocumentLineDTO{
				ID:         l.ID,
				DocumentID: l.DocumentID,
				ProductPK:  l.ProductPK,
				ProductID:  l.ProductID,
				Barcode:    l.Barcode,
				Name:       l.Name,
				Unit:       l.Unit,
				Qty:        l.Qty,
				UnitPrice:  l.UnitPrice,
				LineTotal:  l.LineTotal,
			})
		}
	}
	return out
}

type apiCountLineDTO struct {
	ID         int64  `json:"id"`
	CountID    int64  `json:"count_id"`
	ProductPK  int64  `json:"product_pk"`
	ProductID  string `json:"product_id"`
	Barcode    string `json:"barcode"`
	Name       string `json:"name"`
	Unit       string `json:"unit"`
	SystemQty  models.Qty    `json:"system_qty"`
	CountedQty models.Qty    `json:"counted_qty"`
	Variance   models.Qty    `json:"variance"`
}

type apiCountDTO struct {
	ID            int64             `json:"id"`
	AccountID     int64             `json:"account_id"`
	WarehouseID   int64             `json:"warehouse_id"`
	WarehouseName string            `json:"warehouse_name,omitempty"`
	CountNumber   string            `json:"count_number"`
	Location      string            `json:"location"`
	Status        string            `json:"status"`
	Notes         string            `json:"notes"`
	LineCount     int               `json:"line_count"`
	TotalCounted  models.Qty               `json:"total_counted"`
	TotalVariance models.Qty               `json:"total_variance"`
	CreatedAt     time.Time         `json:"created_at"`
	UpdatedAt     time.Time         `json:"updated_at"`
	AppliedAt     *time.Time        `json:"applied_at,omitempty"`
	Lines         []apiCountLineDTO `json:"lines,omitempty"`
}

func toAPICount(c models.InventoryCount) apiCountDTO {
	out := apiCountDTO{
		ID:            c.ID,
		AccountID:     c.AccountID,
		WarehouseID:   c.WarehouseID,
		WarehouseName: c.WarehouseName,
		CountNumber:   c.CountNumber,
		Location:      c.Location,
		Status:        c.Status,
		Notes:         c.Notes,
		LineCount:     c.LineCount,
		TotalCounted:  c.TotalCounted,
		TotalVariance: c.TotalVariance,
		CreatedAt:     c.CreatedAt,
		UpdatedAt:     c.UpdatedAt,
		AppliedAt:     c.AppliedAt,
	}
	if len(c.Lines) > 0 {
		out.Lines = make([]apiCountLineDTO, 0, len(c.Lines))
		for _, l := range c.Lines {
			out.Lines = append(out.Lines, apiCountLineDTO{
				ID:         l.ID,
				CountID:    l.CountID,
				ProductPK:  l.ProductPK,
				ProductID:  l.ProductID,
				Barcode:    l.Barcode,
				Name:       l.Name,
				Unit:       l.Unit,
				SystemQty:  l.SystemQty,
				CountedQty: l.CountedQty,
				Variance:   l.Variance,
			})
		}
	}
	return out
}

type apiWarehouseDTO struct {
	ID           int64     `json:"id"`
	AccountID    int64     `json:"account_id"`
	Code         string    `json:"code"`
	Name         string    `json:"name"`
	Address      string    `json:"address"`
	IsDefault    bool      `json:"is_default"`
	ProductCount int       `json:"product_count,omitempty"`
	TotalStock   models.Qty       `json:"total_stock,omitempty"`
	UserCount    int       `json:"user_count,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
}

func toAPIWarehouse(w models.Warehouse) apiWarehouseDTO {
	return apiWarehouseDTO{
		ID:           w.ID,
		AccountID:    w.AccountID,
		Code:         w.Code,
		Name:         w.Name,
		Address:      w.Address,
		IsDefault:    w.IsDefault,
		ProductCount: w.ProductCount,
		TotalStock:   w.TotalStock,
		UserCount:    w.UserCount,
		CreatedAt:    w.CreatedAt,
	}
}

type apiMemberDTO struct {
	UserID        int64   `json:"user_id"`
	Email         string  `json:"email"`
	FullName      string  `json:"full_name"`
	Role          string  `json:"role"`
	AllWarehouses bool    `json:"all_warehouses"`
	WarehouseID   int64   `json:"warehouse_id,omitempty"`
	WarehouseName string  `json:"warehouse_name,omitempty"`
	WarehouseIDs  []int64 `json:"warehouse_ids,omitempty"`
	UserGroupID   int64   `json:"user_group_id,omitempty"`
	UserGroupName string  `json:"user_group_name,omitempty"`
}

func toAPIMember(m models.AccountMember) apiMemberDTO {
	return apiMemberDTO{
		UserID:        m.UserID,
		Email:         m.Email,
		FullName:      m.FullName,
		Role:          m.Role,
		AllWarehouses: m.AllWarehouses,
		WarehouseID:   m.WarehouseID,
		WarehouseName: m.WarehouseName,
		WarehouseIDs:  m.WarehouseIDs,
		UserGroupID:   m.UserGroupID,
		UserGroupName: m.UserGroupName,
	}
}

type apiUserGroupDTO struct {
	ID                 int64     `json:"id"`
	AccountID          int64     `json:"account_id"`
	Name               string    `json:"name"`
	IsDefault          bool      `json:"is_default"`
	CanPriceCheck      bool      `json:"can_price_check"`
	CanPurchaseOrder   bool      `json:"can_purchase_order"`
	CanGoodsIn         bool      `json:"can_goods_in"`
	CanStockTake       bool      `json:"can_stock_take"`
	ShowSalesPrice     bool      `json:"show_sales_price"`
	ShowCostPrice      bool      `json:"show_cost_price"`
	ShowWarehouseStock bool      `json:"show_warehouse_stock"`
	UserCount          int       `json:"user_count"`
	CreatedAt          time.Time `json:"created_at"`
}

func toAPIUserGroup(g models.UserGroup) apiUserGroupDTO {
	return apiUserGroupDTO{
		ID:                 g.ID,
		AccountID:          g.AccountID,
		Name:               g.Name,
		IsDefault:          g.IsDefault,
		CanPriceCheck:      g.CanPriceCheck,
		CanPurchaseOrder:   g.CanPurchaseOrder,
		CanGoodsIn:         g.CanGoodsIn,
		CanStockTake:       g.CanStockTake,
		ShowSalesPrice:     g.ShowSalesPrice,
		ShowCostPrice:      g.ShowCostPrice,
		ShowWarehouseStock: g.ShowWarehouseStock,
		UserCount:          g.UserCount,
		CreatedAt:          g.CreatedAt,
	}
}

func canAccessDocType(id *models.BearerIdentity, docType string) bool {
	if id.IsAdmin() {
		return true
	}
	if docType == "goods_in" {
		return id.Perms.CanGoodsIn
	}
	return id.Perms.CanPurchaseOrder
}

// --- Batches (Purchase Orders & Goods In) ---

func (s *Server) apiListBatches(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	docType := strings.TrimSpace(r.URL.Query().Get("doc_type"))
	whIDs, err := resolveAPIWarehouseFilter(id, parseInt64(r.URL.Query().Get("warehouse_id")))
	if err != nil {
		writeAPIError(w, http.StatusForbidden, err.Error())
		return
	}

	var docTypes []string
	switch docType {
	case "purchase_order", "goods_in":
		if !canAccessDocType(id, docType) {
			writeAPIError(w, http.StatusForbidden, "module access denied by user group permissions")
			return
		}
		docTypes = []string{docType}
	case "":
		if canAccessDocType(id, "purchase_order") {
			docTypes = append(docTypes, "purchase_order")
		}
		if canAccessDocType(id, "goods_in") {
			docTypes = append(docTypes, "goods_in")
		}
	default:
		writeAPIError(w, http.StatusBadRequest, "doc_type must be 'purchase_order' or 'goods_in'")
		return
	}

	out := make([]apiDocumentDTO, 0)
	for _, dt := range docTypes {
		docs, err := s.Store.ListDocuments(r.Context(), id.AccountID, dt, whIDs)
		if err != nil {
			writeAPIError(w, http.StatusInternalServerError, "failed to list batches")
			return
		}
		for _, d := range docs {
			out = append(out, toAPIDocument(d))
		}
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{"batches": out})
}

func (s *Server) apiCreateBatch(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	var req struct {
		DocType     string `json:"doc_type"`
		WarehouseID int64  `json:"warehouse_id"`
		PriceType   string `json:"price_type"`
		Supplier    string `json:"supplier"`
		SupplierID  int64  `json:"supplier_id"`
		Reference   string `json:"reference"`
		Notes       string `json:"notes"`
	}
	if err := decodeAPIJSON(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if req.DocType != "purchase_order" && req.DocType != "goods_in" {
		writeAPIError(w, http.StatusBadRequest, "doc_type must be 'purchase_order' or 'goods_in'")
		return
	}
	if !canAccessDocType(id, req.DocType) {
		writeAPIError(w, http.StatusForbidden, "module access denied by user group permissions")
		return
	}
	whID, err := resolveAPIWriteWarehouse(id, req.WarehouseID)
	if err != nil {
		writeAPIError(w, http.StatusForbidden, err.Error())
		return
	}

	supplierName := strings.TrimSpace(req.Supplier)
	if req.SupplierID > 0 {
		sup, err := s.Store.GetSupplier(r.Context(), id.AccountID, req.SupplierID)
		if err != nil {
			writeAPIError(w, http.StatusInternalServerError, "failed to resolve supplier")
			return
		}
		if sup == nil {
			writeAPIError(w, http.StatusBadRequest, "supplier_id not found in this account")
			return
		}
		if supplierName == "" {
			supplierName = sup.Name
		}
	}

	doc, err := s.Store.CreateDocument(r.Context(), id.AccountID, id.UserID, whID, req.DocType, req.PriceType, supplierName, req.Reference, req.Notes)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.SupplierID > 0 {
		_ = s.Store.SetDocumentSupplierID(r.Context(), id.AccountID, doc.ID, req.SupplierID)
	}
	full, err := s.Store.GetDocumentWithLines(r.Context(), id.AccountID, doc.ID)
	if err == nil && full != nil {
		writeAPIJSON(w, http.StatusCreated, toAPIDocument(*full))
		return
	}
	writeAPIJSON(w, http.StatusCreated, toAPIDocument(*doc))
}

func (s *Server) apiGetBatch(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	docID := parseInt64(r.PathValue("id"))
	doc, err := s.Store.GetDocumentWithLines(r.Context(), id.AccountID, docID)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "failed to load batch")
		return
	}
	if doc == nil {
		writeAPIError(w, http.StatusNotFound, "batch not found")
		return
	}
	if !canAccessDocType(id, doc.DocType) || !id.CanAccessWarehouse(doc.WarehouseID) {
		writeAPIError(w, http.StatusForbidden, "access denied to this batch")
		return
	}
	writeAPIJSON(w, http.StatusOK, toAPIDocument(*doc))
}

func (s *Server) apiScanBatch(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	docID := parseInt64(r.PathValue("id"))
	doc, err := s.Store.GetDocumentWithLines(r.Context(), id.AccountID, docID)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "failed to load batch")
		return
	}
	if doc == nil {
		writeAPIError(w, http.StatusNotFound, "batch not found")
		return
	}
	if !canAccessDocType(id, doc.DocType) || !id.CanAccessWarehouse(doc.WarehouseID) {
		writeAPIError(w, http.StatusForbidden, "access denied to this batch")
		return
	}
	var req struct {
		Code string `json:"code"`
		Qty  models.Qty    `json:"qty"`
	}
	if err := decodeAPIJSON(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(req.Code) == "" {
		writeAPIError(w, http.StatusBadRequest, "code is required")
		return
	}
	prod, err := s.Store.ScanProductIntoDocument(r.Context(), id.AccountID, docID, req.Code, req.Qty)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	if prod == nil {
		writeAPIError(w, http.StatusNotFound, "product not found for scanned code")
		return
	}
	updated, _ := s.Store.GetDocumentWithLines(r.Context(), id.AccountID, docID)
	resp := map[string]any{
		"scanned_product": toAPIProduct(*prod, id),
	}
	if updated != nil {
		resp["batch"] = toAPIDocument(*updated)
	}
	writeAPIJSON(w, http.StatusOK, resp)
}

func (s *Server) apiUpdateBatchLine(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	docID := parseInt64(r.PathValue("id"))
	lineID := parseInt64(r.PathValue("lineId"))
	doc, err := s.Store.GetDocumentWithLines(r.Context(), id.AccountID, docID)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "failed to load batch")
		return
	}
	if doc == nil {
		writeAPIError(w, http.StatusNotFound, "batch not found")
		return
	}
	if !canAccessDocType(id, doc.DocType) || !id.CanAccessWarehouse(doc.WarehouseID) {
		writeAPIError(w, http.StatusForbidden, "access denied to this batch")
		return
	}
	var req struct {
		Qty models.Qty `json:"qty"`
	}
	if err := decodeAPIJSON(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if err := s.Store.UpdateDocumentLineQty(r.Context(), id.AccountID, docID, lineID, req.Qty); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	updated, _ := s.Store.GetDocumentWithLines(r.Context(), id.AccountID, docID)
	if updated != nil {
		writeAPIJSON(w, http.StatusOK, toAPIDocument(*updated))
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]string{"status": "updated"})
}

func (s *Server) apiSubmitBatch(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	docID := parseInt64(r.PathValue("id"))
	doc, err := s.Store.GetDocumentWithLines(r.Context(), id.AccountID, docID)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "failed to load batch")
		return
	}
	if doc == nil {
		writeAPIError(w, http.StatusNotFound, "batch not found")
		return
	}
	if doc.DocType != "purchase_order" {
		writeAPIError(w, http.StatusBadRequest, "only purchase_order batches can be submitted")
		return
	}
	if !canAccessDocType(id, doc.DocType) || !id.CanAccessWarehouse(doc.WarehouseID) {
		writeAPIError(w, http.StatusForbidden, "access denied to this batch")
		return
	}
	if err := s.Store.SubmitPurchaseOrder(r.Context(), id.AccountID, docID); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	updated, _ := s.Store.GetDocumentWithLines(r.Context(), id.AccountID, docID)
	if updated != nil {
		writeAPIJSON(w, http.StatusOK, toAPIDocument(*updated))
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]string{"status": "submitted"})
}

func (s *Server) apiPostBatch(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	docID := parseInt64(r.PathValue("id"))
	doc, err := s.Store.GetDocumentWithLines(r.Context(), id.AccountID, docID)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "failed to load batch")
		return
	}
	if doc == nil {
		writeAPIError(w, http.StatusNotFound, "batch not found")
		return
	}
	if doc.DocType != "goods_in" {
		writeAPIError(w, http.StatusBadRequest, "only goods_in batches can be posted")
		return
	}
	if !canAccessDocType(id, doc.DocType) || !id.CanAccessWarehouse(doc.WarehouseID) {
		writeAPIError(w, http.StatusForbidden, "access denied to this batch")
		return
	}
	if err := s.Store.PostGoodsIn(r.Context(), id.AccountID, docID); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	updated, _ := s.Store.GetDocumentWithLines(r.Context(), id.AccountID, docID)
	if updated != nil {
		writeAPIJSON(w, http.StatusOK, toAPIDocument(*updated))
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]string{"status": "posted"})
}

// --- Inventory Counts ---

func (s *Server) apiListCounts(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	if !id.IsAdmin() && !id.Perms.CanStockTake {
		writeAPIError(w, http.StatusForbidden, "stock take module access denied")
		return
	}
	whIDs, err := resolveAPIWarehouseFilter(id, parseInt64(r.URL.Query().Get("warehouse_id")))
	if err != nil {
		writeAPIError(w, http.StatusForbidden, err.Error())
		return
	}
	counts, err := s.Store.ListInventoryCounts(r.Context(), id.AccountID, whIDs)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "failed to list counts")
		return
	}
	out := make([]apiCountDTO, 0, len(counts))
	for _, c := range counts {
		out = append(out, toAPICount(c))
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{"counts": out})
}

func (s *Server) apiCreateCount(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	if !id.IsAdmin() && !id.Perms.CanStockTake {
		writeAPIError(w, http.StatusForbidden, "stock take module access denied")
		return
	}
	var req struct {
		WarehouseID int64  `json:"warehouse_id"`
		Location    string `json:"location"`
		Notes       string `json:"notes"`
	}
	if err := decodeAPIJSON(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	whID, err := resolveAPIWriteWarehouse(id, req.WarehouseID)
	if err != nil {
		writeAPIError(w, http.StatusForbidden, err.Error())
		return
	}
	cnt, err := s.Store.CreateInventoryCount(r.Context(), id.AccountID, id.UserID, whID, req.Location, req.Notes)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	full, err := s.Store.GetInventoryCountWithLines(r.Context(), id.AccountID, cnt.ID)
	if err == nil && full != nil {
		writeAPIJSON(w, http.StatusCreated, toAPICount(*full))
		return
	}
	writeAPIJSON(w, http.StatusCreated, toAPICount(*cnt))
}

func (s *Server) apiGetCount(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	if !id.IsAdmin() && !id.Perms.CanStockTake {
		writeAPIError(w, http.StatusForbidden, "stock take module access denied")
		return
	}
	countID := parseInt64(r.PathValue("id"))
	cnt, err := s.Store.GetInventoryCountWithLines(r.Context(), id.AccountID, countID)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "failed to load count")
		return
	}
	if cnt == nil {
		writeAPIError(w, http.StatusNotFound, "inventory count not found")
		return
	}
	if !id.CanAccessWarehouse(cnt.WarehouseID) {
		writeAPIError(w, http.StatusForbidden, "access denied to this inventory count")
		return
	}
	writeAPIJSON(w, http.StatusOK, toAPICount(*cnt))
}

func (s *Server) apiScanCount(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	if !id.IsAdmin() && !id.Perms.CanStockTake {
		writeAPIError(w, http.StatusForbidden, "stock take module access denied")
		return
	}
	countID := parseInt64(r.PathValue("id"))
	cnt, err := s.Store.GetInventoryCountWithLines(r.Context(), id.AccountID, countID)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "failed to load count")
		return
	}
	if cnt == nil {
		writeAPIError(w, http.StatusNotFound, "inventory count not found")
		return
	}
	if !id.CanAccessWarehouse(cnt.WarehouseID) {
		writeAPIError(w, http.StatusForbidden, "access denied to this inventory count")
		return
	}
	var req struct {
		Code string `json:"code"`
		Qty  models.Qty    `json:"qty"`
	}
	if err := decodeAPIJSON(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(req.Code) == "" {
		writeAPIError(w, http.StatusBadRequest, "code is required")
		return
	}
	prod, err := s.Store.ScanProductIntoCount(r.Context(), id.AccountID, countID, req.Code, req.Qty)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	if prod == nil {
		writeAPIError(w, http.StatusNotFound, "product not found for scanned code")
		return
	}
	updated, _ := s.Store.GetInventoryCountWithLines(r.Context(), id.AccountID, countID)
	resp := map[string]any{
		"scanned_product": toAPIProduct(*prod, id),
	}
	if updated != nil {
		resp["count"] = toAPICount(*updated)
	}
	writeAPIJSON(w, http.StatusOK, resp)
}

func (s *Server) apiUpdateCountLine(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	if !id.IsAdmin() && !id.Perms.CanStockTake {
		writeAPIError(w, http.StatusForbidden, "stock take module access denied")
		return
	}
	countID := parseInt64(r.PathValue("id"))
	lineID := parseInt64(r.PathValue("lineId"))
	cnt, err := s.Store.GetInventoryCountWithLines(r.Context(), id.AccountID, countID)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "failed to load count")
		return
	}
	if cnt == nil {
		writeAPIError(w, http.StatusNotFound, "inventory count not found")
		return
	}
	if !id.CanAccessWarehouse(cnt.WarehouseID) {
		writeAPIError(w, http.StatusForbidden, "access denied to this inventory count")
		return
	}
	var req struct {
		Qty models.Qty `json:"qty"`
	}
	if err := decodeAPIJSON(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if err := s.Store.SetCountLineQty(r.Context(), id.AccountID, countID, lineID, req.Qty); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	updated, _ := s.Store.GetInventoryCountWithLines(r.Context(), id.AccountID, countID)
	if updated != nil {
		writeAPIJSON(w, http.StatusOK, toAPICount(*updated))
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]string{"status": "updated"})
}

func (s *Server) apiApplyCount(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	if !id.IsAdmin() && !id.Perms.CanStockTake {
		writeAPIError(w, http.StatusForbidden, "stock take module access denied")
		return
	}
	countID := parseInt64(r.PathValue("id"))
	cnt, err := s.Store.GetInventoryCountWithLines(r.Context(), id.AccountID, countID)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "failed to load count")
		return
	}
	if cnt == nil {
		writeAPIError(w, http.StatusNotFound, "inventory count not found")
		return
	}
	if !id.CanAccessWarehouse(cnt.WarehouseID) {
		writeAPIError(w, http.StatusForbidden, "access denied to this inventory count")
		return
	}
	if err := s.Store.ApplyInventoryCount(r.Context(), id.AccountID, countID); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	updated, _ := s.Store.GetInventoryCountWithLines(r.Context(), id.AccountID, countID)
	if updated != nil {
		writeAPIJSON(w, http.StatusOK, toAPICount(*updated))
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]string{"status": "applied"})
}

// --- Products & Prices ---

func (s *Server) apiListProducts(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	whIDs, err := resolveAPIWarehouseFilter(id, parseInt64(r.URL.Query().Get("warehouse_id")))
	if err != nil {
		writeAPIError(w, http.StatusForbidden, err.Error())
		return
	}
	products, err := s.Store.ListProducts(r.Context(), id.AccountID, q, whIDs)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "failed to list products")
		return
	}
	out := make([]apiProductDTO, 0, len(products))
	for _, p := range products {
		out = append(out, toAPIProduct(p, id))
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{"products": out})
}

func (s *Server) apiLookupProduct(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	if !id.IsAdmin() && !id.Perms.CanPriceCheck {
		writeAPIError(w, http.StatusForbidden, "price check module access denied")
		return
	}
	code := strings.TrimSpace(r.URL.Query().Get("code"))
	if code == "" {
		writeAPIError(w, http.StatusBadRequest, "code query parameter is required")
		return
	}
	whID, err := resolveAPIWriteWarehouse(id, parseInt64(r.URL.Query().Get("warehouse_id")))
	if err != nil {
		writeAPIError(w, http.StatusForbidden, err.Error())
		return
	}
	prod, err := s.Store.LookupProductByCode(r.Context(), id.AccountID, code, whID)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "failed to lookup product")
		return
	}
	if prod == nil {
		writeAPIError(w, http.StatusNotFound, "product not found")
		return
	}

	variants, _ := s.Store.ListProductVariants(r.Context(), id.AccountID, prod.Name, whID)
	variantDTOs := make([]apiProductDTO, 0, len(variants))
	for _, v := range variants {
		variantDTOs = append(variantDTOs, toAPIProduct(v, id))
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{
		"product":      toAPIProduct(*prod, id),
		"warehouse_id": whID,
		"variants":     variantDTOs,
	})
}

func (s *Server) apiCreateProduct(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	var req struct {
		ProductID   string  `json:"product_id"`
		Barcode     string  `json:"barcode"`
		Name        string  `json:"name"`
		Category    string  `json:"category"`
		Size        string  `json:"size"`
		Color       string  `json:"color"`
		Unit        string  `json:"unit"`
		CostPrice   float64 `json:"cost_price"`
		SellPrice   float64 `json:"sell_price"`
		StockQty    models.Qty     `json:"stock_qty"`
		MinStock    models.Qty     `json:"min_stock"`
		WarehouseID int64   `json:"warehouse_id"`
	}
	if err := decodeAPIJSON(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(req.ProductID) == "" || strings.TrimSpace(req.Name) == "" {
		writeAPIError(w, http.StatusBadRequest, "product_id and name are required")
		return
	}
	whID, err := resolveAPIWriteWarehouse(id, req.WarehouseID)
	if err != nil {
		writeAPIError(w, http.StatusForbidden, err.Error())
		return
	}
	unit := strings.TrimSpace(req.Unit)
	if unit == "" {
		unit = "pcs"
	}
	p := models.Product{
		AccountID: id.AccountID,
		ProductID: req.ProductID,
		Barcode:   req.Barcode,
		Name:      req.Name,
		Category:  req.Category,
		Size:      req.Size,
		Color:     req.Color,
		Unit:      unit,
		CostPrice: req.CostPrice,
		SellPrice: req.SellPrice,
		StockQty:  req.StockQty,
		MinStock:  req.MinStock,
	}
	if err := s.Store.CreateProduct(r.Context(), p, whID); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	created, err := s.Store.LookupProductByCode(r.Context(), id.AccountID, p.ProductID, whID)
	if err == nil && created != nil {
		writeAPIJSON(w, http.StatusCreated, toAPIProduct(*created, id))
		return
	}
	writeAPIJSON(w, http.StatusCreated, map[string]string{"status": "created"})
}

func (s *Server) apiUpdateProduct(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	prodPK := parseInt64(r.PathValue("id"))
	existing, err := s.Store.GetProductByID(r.Context(), id.AccountID, prodPK)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "failed to load product")
		return
	}
	if existing == nil {
		writeAPIError(w, http.StatusNotFound, "product not found")
		return
	}
	var req struct {
		ProductID   string   `json:"product_id"`
		Barcode     string   `json:"barcode"`
		Name        string   `json:"name"`
		Category    string   `json:"category"`
		Size        string   `json:"size"`
		Color       string   `json:"color"`
		Unit        string   `json:"unit"`
		CostPrice   *float64 `json:"cost_price"`
		SellPrice   *float64 `json:"sell_price"`
		StockQty    *models.Qty     `json:"stock_qty"`
		MinStock    *models.Qty     `json:"min_stock"`
		WarehouseID int64    `json:"warehouse_id"`
	}
	if err := decodeAPIJSON(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	p := *existing
	if strings.TrimSpace(req.ProductID) != "" {
		p.ProductID = req.ProductID
	}
	if req.Barcode != "" {
		p.Barcode = req.Barcode
	}
	if strings.TrimSpace(req.Name) != "" {
		p.Name = req.Name
	}
	if req.Category != "" {
		p.Category = req.Category
	}
	if req.Size != "" {
		p.Size = req.Size
	}
	if req.Color != "" {
		p.Color = req.Color
	}
	if strings.TrimSpace(req.Unit) != "" {
		p.Unit = req.Unit
	}
	if req.CostPrice != nil {
		p.CostPrice = *req.CostPrice
	}
	if req.SellPrice != nil {
		p.SellPrice = *req.SellPrice
	}
	if req.MinStock != nil {
		p.MinStock = *req.MinStock
	}

	var whID int64
	if req.StockQty != nil || req.WarehouseID > 0 {
		resolvedWH, err := resolveAPIWriteWarehouse(id, req.WarehouseID)
		if err != nil {
			writeAPIError(w, http.StatusForbidden, err.Error())
			return
		}
		// Warehouse stock changes only when a quantity is sent. Passing the
		// warehouse alone must not write the product's total into it.
		if req.StockQty != nil {
			whID = resolvedWH
			p.StockQty = *req.StockQty
		}
	}

	if err := s.Store.UpdateProduct(r.Context(), p, whID); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	updated, err := s.Store.GetProductByID(r.Context(), id.AccountID, prodPK)
	if err == nil && updated != nil {
		writeAPIJSON(w, http.StatusOK, toAPIProduct(*updated, id))
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]string{"status": "updated"})
}

func (s *Server) apiDeleteProduct(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	prodPK := parseInt64(r.PathValue("id"))
	existing, err := s.Store.GetProductByID(r.Context(), id.AccountID, prodPK)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "failed to load product")
		return
	}
	if existing == nil {
		writeAPIError(w, http.StatusNotFound, "product not found")
		return
	}
	if err := s.Store.DeleteProduct(r.Context(), id.AccountID, prodPK); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": prodPK})
}

func (s *Server) apiGetProductPrices(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	prodPK := parseInt64(r.PathValue("id"))
	prod, err := s.Store.GetProductByID(r.Context(), id.AccountID, prodPK)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "failed to load product")
		return
	}
	if prod == nil {
		writeAPIError(w, http.StatusNotFound, "product not found")
		return
	}
	prices := map[string]float64{}
	if id.IsAdmin() || id.Perms.ShowSalesPrice {
		prices[models.PriceTypeSales] = prod.SellPrice
	}
	if id.IsAdmin() || id.Perms.ShowCostPrice {
		prices[models.PriceTypeCost] = prod.CostPrice
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{
		"product_pk": prod.ID,
		"product_id": prod.ProductID,
		"currency":   id.Account.Currency,
		"prices":     prices,
	})
}

func (s *Server) apiUpdateProductPrice(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	prodPK := parseInt64(r.PathValue("id"))
	priceType := strings.ToLower(strings.TrimSpace(r.PathValue("priceType")))
	if priceType != models.PriceTypeSales && priceType != models.PriceTypeCost {
		writeAPIError(w, http.StatusBadRequest, "priceType must be 'sales' or 'cost'")
		return
	}
	existing, err := s.Store.GetProductByID(r.Context(), id.AccountID, prodPK)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "failed to load product")
		return
	}
	if existing == nil {
		writeAPIError(w, http.StatusNotFound, "product not found")
		return
	}
	var req struct {
		Amount float64 `json:"amount"`
	}
	if err := decodeAPIJSON(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if err := s.Store.UpsertProductPrice(r.Context(), id.AccountID, prodPK, priceType, req.Amount); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{
		"product_pk": prodPK,
		"price_type": priceType,
		"amount":     req.Amount,
	})
}

// --- Warehouses ---

func (s *Server) apiListWarehouses(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	var whs []models.Warehouse
	if id.IsAdmin() && id.Account.AllWarehouses {
		var err error
		whs, err = s.Store.ListWarehouses(r.Context(), id.AccountID)
		if err != nil {
			writeAPIError(w, http.StatusInternalServerError, "failed to list warehouses")
			return
		}
	} else {
		whs = id.AllowedWarehouses
	}
	out := make([]apiWarehouseDTO, 0, len(whs))
	for _, wh := range whs {
		out = append(out, toAPIWarehouse(wh))
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{"warehouses": out})
}

func (s *Server) apiCreateWarehouse(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	var req struct {
		Code      string `json:"code"`
		Name      string `json:"name"`
		Address   string `json:"address"`
		IsDefault bool   `json:"is_default"`
	}
	if err := decodeAPIJSON(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(req.Code) == "" || strings.TrimSpace(req.Name) == "" {
		writeAPIError(w, http.StatusBadRequest, "code and name are required")
		return
	}
	wh, err := s.Store.CreateWarehouse(r.Context(), id.AccountID, req.Code, req.Name, req.Address, req.IsDefault)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAPIJSON(w, http.StatusCreated, toAPIWarehouse(*wh))
}

func (s *Server) apiUpdateWarehouse(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	whID := parseInt64(r.PathValue("id"))
	var req struct {
		Code      string `json:"code"`
		Name      string `json:"name"`
		Address   string `json:"address"`
		IsDefault bool   `json:"is_default"`
	}
	if err := decodeAPIJSON(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(req.Code) == "" || strings.TrimSpace(req.Name) == "" {
		writeAPIError(w, http.StatusBadRequest, "code and name are required")
		return
	}
	if err := s.Store.UpdateWarehouse(r.Context(), id.AccountID, whID, req.Code, req.Name, req.Address, req.IsDefault); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{"updated": true, "id": whID})
}

func (s *Server) apiDeleteWarehouse(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	whID := parseInt64(r.PathValue("id"))
	if err := s.Store.DeleteWarehouse(r.Context(), id.AccountID, whID); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": whID})
}

// --- Suppliers ---

func (s *Server) apiListSuppliers(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	list, err := s.Store.ListSuppliers(r.Context(), id.AccountID, q)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "failed to list suppliers")
		return
	}
	if list == nil {
		list = []models.Supplier{}
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{"suppliers": list})
}

func (s *Server) apiCreateSupplier(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	var req struct {
		Code    string `json:"code"`
		Name    string `json:"name"`
		Email   string `json:"email"`
		Phone   string `json:"phone"`
		Address string `json:"address"`
		Notes   string `json:"notes"`
	}
	if err := decodeAPIJSON(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	sup, err := s.Store.CreateSupplier(r.Context(), models.Supplier{
		AccountID: id.AccountID,
		Code:      req.Code,
		Name:      req.Name,
		Email:     req.Email,
		Phone:     req.Phone,
		Address:   req.Address,
		Notes:     req.Notes,
	})
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAPIJSON(w, http.StatusCreated, sup)
}

func (s *Server) apiUpdateSupplier(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	supID := parseInt64(r.PathValue("id"))
	var req struct {
		Code    string `json:"code"`
		Name    string `json:"name"`
		Email   string `json:"email"`
		Phone   string `json:"phone"`
		Address string `json:"address"`
		Notes   string `json:"notes"`
	}
	if err := decodeAPIJSON(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	sup, err := s.Store.UpdateSupplier(r.Context(), models.Supplier{
		ID:        supID,
		AccountID: id.AccountID,
		Code:      req.Code,
		Name:      req.Name,
		Email:     req.Email,
		Phone:     req.Phone,
		Address:   req.Address,
		Notes:     req.Notes,
	})
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	if sup == nil {
		writeAPIError(w, http.StatusNotFound, "supplier not found")
		return
	}
	writeAPIJSON(w, http.StatusOK, sup)
}

func (s *Server) apiDeleteSupplier(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	supID := parseInt64(r.PathValue("id"))
	if err := s.Store.DeleteSupplier(r.Context(), id.AccountID, supID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeAPIError(w, http.StatusNotFound, "supplier not found")
			return
		}
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": supID})
}

// --- Users (Admin Only) ---

func (s *Server) apiListUsers(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	members, err := s.Store.ListAccountMembers(r.Context(), id.AccountID)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "failed to list users")
		return
	}
	out := make([]apiMemberDTO, 0, len(members))
	for _, m := range members {
		out = append(out, toAPIMember(m))
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{"users": out})
}

func (s *Server) apiCreateUser(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	var req struct {
		Email         string  `json:"email"`
		FullName      string  `json:"full_name"`
		Password      string  `json:"password"`
		Role          string  `json:"role"`
		AllWarehouses bool    `json:"all_warehouses"`
		WarehouseID   int64   `json:"warehouse_id"`
		WarehouseIDs  []int64 `json:"warehouse_ids"`
		UserGroupID   int64   `json:"user_group_id"`
	}
	if err := decodeAPIJSON(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(req.Email) == "" || strings.TrimSpace(req.FullName) == "" {
		writeAPIError(w, http.StatusBadRequest, "email and full_name are required")
		return
	}
	if len(req.Password) < 6 {
		writeAPIError(w, http.StatusBadRequest, "password must be at least 6 characters")
		return
	}
	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "failed to hash password")
		return
	}
	if err := s.Store.UpsertAccountMember(
		r.Context(), id.AccountID, req.Email, req.FullName, hash,
		req.Role, req.AllWarehouses, req.WarehouseID, req.WarehouseIDs, req.UserGroupID,
	); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAPIJSON(w, http.StatusCreated, map[string]any{"created": true, "email": strings.ToLower(strings.TrimSpace(req.Email))})
}

func (s *Server) apiUpdateUser(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	userID := parseInt64(r.PathValue("id"))
	var req struct {
		Role          string  `json:"role"`
		AllWarehouses bool    `json:"all_warehouses"`
		WarehouseID   int64   `json:"warehouse_id"`
		WarehouseIDs  []int64 `json:"warehouse_ids"`
		UserGroupID   int64   `json:"user_group_id"`
	}
	if err := decodeAPIJSON(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if err := s.Store.UpdateAccountMember(
		r.Context(), id.AccountID, userID,
		req.Role, req.AllWarehouses, req.WarehouseID, req.WarehouseIDs, req.UserGroupID,
	); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{"updated": true, "user_id": userID})
}

func (s *Server) apiDeleteUser(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	userID := parseInt64(r.PathValue("id"))
	if err := s.Store.RemoveAccountMember(r.Context(), id.AccountID, userID); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{"deleted": true, "user_id": userID})
}

// --- User Groups (Admin Only) ---

func (s *Server) apiListUserGroups(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	groups, err := s.Store.ListUserGroups(r.Context(), id.AccountID)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "failed to list user groups")
		return
	}
	out := make([]apiUserGroupDTO, 0, len(groups))
	for _, g := range groups {
		out = append(out, toAPIUserGroup(g))
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{"user_groups": out})
}

func (s *Server) apiCreateUserGroup(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	var req struct {
		Name               string `json:"name"`
		IsDefault          bool   `json:"is_default"`
		CanPriceCheck      bool   `json:"can_price_check"`
		CanPurchaseOrder   bool   `json:"can_purchase_order"`
		CanGoodsIn         bool   `json:"can_goods_in"`
		CanStockTake       bool   `json:"can_stock_take"`
		ShowSalesPrice     bool   `json:"show_sales_price"`
		ShowCostPrice      bool   `json:"show_cost_price"`
		ShowWarehouseStock bool   `json:"show_warehouse_stock"`
	}
	if err := decodeAPIJSON(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		writeAPIError(w, http.StatusBadRequest, "name is required")
		return
	}
	g, err := s.Store.CreateUserGroup(r.Context(), models.UserGroup{
		AccountID:          id.AccountID,
		Name:               req.Name,
		IsDefault:          req.IsDefault,
		CanPriceCheck:      req.CanPriceCheck,
		CanPurchaseOrder:   req.CanPurchaseOrder,
		CanGoodsIn:         req.CanGoodsIn,
		CanStockTake:       req.CanStockTake,
		ShowSalesPrice:     req.ShowSalesPrice,
		ShowCostPrice:      req.ShowCostPrice,
		ShowWarehouseStock: req.ShowWarehouseStock,
	})
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAPIJSON(w, http.StatusCreated, toAPIUserGroup(*g))
}

func (s *Server) apiUpdateUserGroup(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	groupID := parseInt64(r.PathValue("id"))
	var req struct {
		Name               string `json:"name"`
		IsDefault          bool   `json:"is_default"`
		CanPriceCheck      bool   `json:"can_price_check"`
		CanPurchaseOrder   bool   `json:"can_purchase_order"`
		CanGoodsIn         bool   `json:"can_goods_in"`
		CanStockTake       bool   `json:"can_stock_take"`
		ShowSalesPrice     bool   `json:"show_sales_price"`
		ShowCostPrice      bool   `json:"show_cost_price"`
		ShowWarehouseStock bool   `json:"show_warehouse_stock"`
	}
	if err := decodeAPIJSON(r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		writeAPIError(w, http.StatusBadRequest, "name is required")
		return
	}
	if err := s.Store.UpdateUserGroup(r.Context(), models.UserGroup{
		ID:                 groupID,
		AccountID:          id.AccountID,
		Name:               req.Name,
		IsDefault:          req.IsDefault,
		CanPriceCheck:      req.CanPriceCheck,
		CanPurchaseOrder:   req.CanPurchaseOrder,
		CanGoodsIn:         req.CanGoodsIn,
		CanStockTake:       req.CanStockTake,
		ShowSalesPrice:     req.ShowSalesPrice,
		ShowCostPrice:      req.ShowCostPrice,
		ShowWarehouseStock: req.ShowWarehouseStock,
	}); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{"updated": true, "id": groupID})
}

func (s *Server) apiDeleteUserGroup(w http.ResponseWriter, r *http.Request, id *models.BearerIdentity) {
	groupID := parseInt64(r.PathValue("id"))
	if err := s.Store.DeleteUserGroup(r.Context(), id.AccountID, groupID); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": groupID})
}
