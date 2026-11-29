package handlers

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"inventory-saas/internal/auth"
	"inventory-saas/internal/models"
)

// resolveWarehouseScope determines which warehouse IDs a request should query based on user permissions and optional ?wh= filter.
func resolveWarehouseScope(r *http.Request) (scopedIDs []int64, activeID int64, activeName string) {
	acc := auth.CurrentAccount(r.Context())
	allowed := auth.AllowedWarehouses(r.Context())
	if len(allowed) == 0 {
		return nil, 0, "No Warehouse"
	}

	// Standard users are locked to their single assigned warehouse
	if !acc.IsAdmin() {
		return []int64{allowed[0].ID}, allowed[0].ID, allowed[0].Name
	}

	reqWH := parseInt64(r.URL.Query().Get("wh"))
	if reqWH > 0 {
		for _, w := range allowed {
			if w.ID == reqWH {
				return []int64{w.ID}, w.ID, w.Name
			}
		}
	}

	// Admin viewing all their allowed warehouses
	if acc.AllWarehouses {
		return nil, 0, "All Warehouses"
	}
	ids := make([]int64, 0, len(allowed))
	for _, w := range allowed {
		ids = append(ids, w.ID)
	}
	return ids, 0, "My Warehouses"
}

// resolveMutationWarehouse picks a single valid warehouse ID for creating documents, counts, or stock entries.
func resolveMutationWarehouse(r *http.Request, formField string) int64 {
	allowed := auth.AllowedWarehouses(r.Context())
	if len(allowed) == 0 {
		return 0
	}
	acc := auth.CurrentAccount(r.Context())
	if !acc.IsAdmin() {
		return allowed[0].ID
	}
	reqWH := parseInt64(r.FormValue(formField))
	if reqWH == 0 {
		reqWH = parseInt64(r.URL.Query().Get("wh"))
	}
	for _, w := range allowed {
		if w.ID == reqWH {
			return w.ID
		}
	}
	return allowed[0].ID
}

func (s *Server) panelData(r *http.Request, title, active string, data any) PageData {
	user := auth.CurrentUser(r.Context())
	acc := auth.CurrentAccount(r.Context())
	accounts, _ := s.Store.ListAccountsForUser(r.Context(), user.ID)
	allowed := auth.AllowedWarehouses(r.Context())
	_, activeWHID, activeWHName := resolveWarehouseScope(r)

	return PageData{
		Title:               title + " — " + acc.Name,
		User:                user,
		Account:             acc,
		Accounts:            accounts,
		Warehouses:          allowed,
		ActiveWarehouseID:   activeWHID,
		ActiveWarehouseName: activeWHName,
		Active:              active,
		Flash:               r.URL.Query().Get("flash"),
		Error:               r.URL.Query().Get("error"),
		Data:                data,
	}
}

func (s *Server) handlePanelDashboard(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	scopedIDs, _, _ := resolveWarehouseScope(r)
	stats, err := s.Store.GetDashboardStats(r.Context(), acc.ID, scopedIDs)
	if err != nil {
		http.Error(w, "Failed to load stats", http.StatusInternalServerError)
		return
	}
	products, _ := s.Store.ListProducts(r.Context(), acc.ID, "", scopedIDs)
	if len(products) > 6 {
		products = products[:6]
	}
	s.renderPage(w, "panel.html", "panel/dashboard.html", s.panelData(r, "Dashboard", "dashboard", map[string]any{
		"Stats":    stats,
		"Products": products,
		"PWAURL":   s.Config.AppBaseURL + "/a/" + acc.Slug + "/pwa",
	}))
}

// --- Products ---

func (s *Server) handleProductsPage(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	q := r.URL.Query().Get("q")
	scopedIDs, _, _ := resolveWarehouseScope(r)
	products, err := s.Store.ListProducts(r.Context(), acc.ID, q, scopedIDs)
	if err != nil {
		http.Error(w, "Failed to load products", http.StatusInternalServerError)
		return
	}
	s.renderPage(w, "panel.html", "panel/products.html", s.panelData(r, "Products", "products", map[string]any{
		"Products": products,
		"Query":    q,
	}))
}

func (s *Server) handleProductsRows(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	q := r.URL.Query().Get("q")
	scopedIDs, _, _ := resolveWarehouseScope(r)
	products, err := s.Store.ListProducts(r.Context(), acc.ID, q, scopedIDs)
	if err != nil {
		http.Error(w, "Failed to load products", http.StatusInternalServerError)
		return
	}
	s.renderPartial(w, "panel/product_rows.html", map[string]any{
		"Account":  acc,
		"Products": products,
	})
}

func (s *Server) handleProductCreate(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	whID := resolveMutationWarehouse(r, "warehouse_id")
	stockQty, stockErr := parseQty(r.FormValue("stock_qty"), 0)
	minStock, minErr := parseQty(r.FormValue("min_stock"), models.WholeQty(5))
	if err := errors.Join(stockErr, minErr); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	p := models.Product{
		AccountID: acc.ID,
		ProductID: r.FormValue("product_id"),
		Barcode:   r.FormValue("barcode"),
		Name:      r.FormValue("name"),
		Category:  r.FormValue("category"),
		Size:      r.FormValue("size"),
		Color:     r.FormValue("color"),
		Unit:      r.FormValue("unit"),
		CostPrice: parseFloat(r.FormValue("cost_price")),
		SellPrice: parseFloat(r.FormValue("sell_price")),
		StockQty:  stockQty,
		MinStock:  minStock,
	}
	if p.Category == "" {
		p.Category = "General"
	}
	if p.Unit == "" {
		p.Unit = "pcs"
	}
	if strings.TrimSpace(p.ProductID) == "" || strings.TrimSpace(p.Barcode) == "" || strings.TrimSpace(p.Name) == "" {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/products?error=Product+ID,+Barcode,+and+Name+are+required", http.StatusSeeOther)
		return
	}
	if err := s.Store.CreateProduct(r.Context(), p, whID); err != nil {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/products?error=Duplicate+Product+ID+or+Barcode", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/a/"+acc.Slug+"/panel/products?flash=Product+created", http.StatusSeeOther)
}

func (s *Server) handleProductUpdate(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	id := parseInt64(r.PathValue("id"))
	whID := resolveMutationWarehouse(r, "warehouse_id")
	stockQty, stockErr := parseQty(r.FormValue("stock_qty"), 0)
	minStock, minErr := parseQty(r.FormValue("min_stock"), models.WholeQty(5))
	if err := errors.Join(stockErr, minErr); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	p := models.Product{
		ID:        id,
		AccountID: acc.ID,
		ProductID: r.FormValue("product_id"),
		Barcode:   r.FormValue("barcode"),
		Name:      r.FormValue("name"),
		Category:  r.FormValue("category"),
		Size:      r.FormValue("size"),
		Color:     r.FormValue("color"),
		Unit:      r.FormValue("unit"),
		CostPrice: parseFloat(r.FormValue("cost_price")),
		SellPrice: parseFloat(r.FormValue("sell_price")),
		StockQty:  stockQty,
		MinStock:  minStock,
	}
	if err := s.Store.UpdateProduct(r.Context(), p, whID); err != nil {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/products?error=Update+failed+(check+unique+SKU/barcode)", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/a/"+acc.Slug+"/panel/products?flash=Product+updated", http.StatusSeeOther)
}

func (s *Server) handleProductDelete(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	id := parseInt64(r.PathValue("id"))
	if err := s.Store.DeleteProduct(r.Context(), acc.ID, id); err != nil {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/products?error=Cannot+delete+product+referenced+by+documents", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/a/"+acc.Slug+"/panel/products?flash=Product+deleted", http.StatusSeeOther)
}

// --- Prices (2 Price Types: sales & cost) ---

func (s *Server) handlePricesPage(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	priceType := strings.TrimSpace(r.URL.Query().Get("type"))
	if priceType != models.PriceTypeSales && priceType != models.PriceTypeCost {
		priceType = "all"
	}
	q := r.URL.Query().Get("q")
	prices, err := s.Store.ListProductPrices(r.Context(), acc.ID, priceType, q)
	if err != nil {
		http.Error(w, "Failed to load prices", http.StatusInternalServerError)
		return
	}
	s.renderPage(w, "panel.html", "panel/prices.html", s.panelData(r, "Prices", "prices", map[string]any{
		"Prices":    prices,
		"PriceType": priceType,
		"Query":     q,
	}))
}

func (s *Server) handlePriceUpdate(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	productPK := parseInt64(r.PathValue("productId"))
	priceType := strings.TrimSpace(r.FormValue("price_type"))
	returnType := strings.TrimSpace(r.FormValue("return_type"))
	if returnType == "" {
		returnType = "all"
	}

	if priceType == "both" {
		costAmt := parseFloat(r.FormValue("cost_price"))
		salesAmt := parseFloat(r.FormValue("sales_price"))
		if err := s.Store.UpsertProductPrice(r.Context(), acc.ID, productPK, models.PriceTypeCost, costAmt); err != nil {
			http.Redirect(w, r, "/a/"+acc.Slug+"/panel/prices?type="+url.QueryEscape(returnType)+"&error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
			return
		}
		if err := s.Store.UpsertProductPrice(r.Context(), acc.ID, productPK, models.PriceTypeSales, salesAmt); err != nil {
			http.Redirect(w, r, "/a/"+acc.Slug+"/panel/prices?type="+url.QueryEscape(returnType)+"&error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
			return
		}
	} else {
		amt := parseFloat(r.FormValue("amount"))
		if err := s.Store.UpsertProductPrice(r.Context(), acc.ID, productPK, priceType, amt); err != nil {
			http.Redirect(w, r, "/a/"+acc.Slug+"/panel/prices?type="+url.QueryEscape(returnType)+"&error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
			return
		}
	}
	http.Redirect(w, r, "/a/"+acc.Slug+"/panel/prices?type="+url.QueryEscape(returnType)+"&flash=Price+updated", http.StatusSeeOther)
}

// --- Warehouses ---

func (s *Server) handleWarehousesPage(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	var warehouses []models.Warehouse
	var err error
	if acc.IsAdmin() {
		warehouses, err = s.Store.ListWarehouses(r.Context(), acc.ID)
	} else {
		warehouses = auth.AllowedWarehouses(r.Context())
	}
	if err != nil {
		http.Error(w, "Failed to load warehouses", http.StatusInternalServerError)
		return
	}
	s.renderPage(w, "panel.html", "panel/warehouses.html", s.panelData(r, "Warehouses", "warehouses", map[string]any{
		"AllWarehouses": warehouses,
	}))
}

func (s *Server) handleWarehouseCreate(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	code := strings.TrimSpace(r.FormValue("code"))
	name := strings.TrimSpace(r.FormValue("name"))
	address := strings.TrimSpace(r.FormValue("address"))
	isDefault := r.FormValue("is_default") == "1" || r.FormValue("is_default") == "on"
	if code == "" || name == "" {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/warehouses?error=Warehouse+code+and+name+are+required", http.StatusSeeOther)
		return
	}
	if _, err := s.Store.CreateWarehouse(r.Context(), acc.ID, code, name, address, isDefault); err != nil {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/warehouses?error=Could+not+create+warehouse+(code+may+already+exist)", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/a/"+acc.Slug+"/panel/warehouses?flash=Warehouse+created", http.StatusSeeOther)
}

func (s *Server) handleWarehouseUpdate(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	whID := parseInt64(r.PathValue("id"))
	code := strings.TrimSpace(r.FormValue("code"))
	name := strings.TrimSpace(r.FormValue("name"))
	address := strings.TrimSpace(r.FormValue("address"))
	isDefault := r.FormValue("is_default") == "1" || r.FormValue("is_default") == "on"
	if code == "" || name == "" {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/warehouses?error=Warehouse+code+and+name+are+required", http.StatusSeeOther)
		return
	}
	if err := s.Store.UpdateWarehouse(r.Context(), acc.ID, whID, code, name, address, isDefault); err != nil {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/warehouses?error=Could+not+update+warehouse", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/a/"+acc.Slug+"/panel/warehouses?flash=Warehouse+updated", http.StatusSeeOther)
}

func (s *Server) handleWarehouseDelete(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	whID := parseInt64(r.PathValue("id"))
	if err := s.Store.DeleteWarehouse(r.Context(), acc.ID, whID); err != nil {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/warehouses?error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/a/"+acc.Slug+"/panel/warehouses?flash=Warehouse+deleted", http.StatusSeeOther)
}

// --- User Groups (PWA Scanner Permissions) ---

func formBool(r *http.Request, name string) bool {
	v := r.FormValue(name)
	return v == "1" || v == "on" || v == "true"
}

func (s *Server) handleUserGroupsPage(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	groups, err := s.Store.ListUserGroups(r.Context(), acc.ID)
	if err != nil {
		http.Error(w, "Failed to load user groups", http.StatusInternalServerError)
		return
	}
	s.renderPage(w, "panel.html", "panel/user_groups.html", s.panelData(r, "User Groups", "user_groups", map[string]any{
		"Groups": groups,
	}))
}

func (s *Server) handleUserGroupCreate(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/user-groups?error=Group+name+is+required", http.StatusSeeOther)
		return
	}
	g := models.UserGroup{
		AccountID:          acc.ID,
		Name:               name,
		IsDefault:          formBool(r, "is_default"),
		CanPriceCheck:      formBool(r, "can_price_check"),
		CanPurchaseOrder:   formBool(r, "can_purchase_order"),
		CanGoodsIn:         formBool(r, "can_goods_in"),
		CanStockTake:       formBool(r, "can_stock_take"),
		ShowSalesPrice:     formBool(r, "show_sales_price"),
		ShowCostPrice:      formBool(r, "show_cost_price"),
		ShowWarehouseStock: formBool(r, "show_warehouse_stock"),
	}
	if _, err := s.Store.CreateUserGroup(r.Context(), g); err != nil {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/user-groups?error=Could+not+create+user+group+(name+may+already+exist)", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/a/"+acc.Slug+"/panel/user-groups?flash=User+group+created", http.StatusSeeOther)
}

func (s *Server) handleUserGroupUpdate(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	groupID := parseInt64(r.PathValue("id"))
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/user-groups?error=Group+name+is+required", http.StatusSeeOther)
		return
	}
	g := models.UserGroup{
		ID:                 groupID,
		AccountID:          acc.ID,
		Name:               name,
		IsDefault:          formBool(r, "is_default"),
		CanPriceCheck:      formBool(r, "can_price_check"),
		CanPurchaseOrder:   formBool(r, "can_purchase_order"),
		CanGoodsIn:         formBool(r, "can_goods_in"),
		CanStockTake:       formBool(r, "can_stock_take"),
		ShowSalesPrice:     formBool(r, "show_sales_price"),
		ShowCostPrice:      formBool(r, "show_cost_price"),
		ShowWarehouseStock: formBool(r, "show_warehouse_stock"),
	}
	if err := s.Store.UpdateUserGroup(r.Context(), g); err != nil {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/user-groups?error=Could+not+update+user+group", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/a/"+acc.Slug+"/panel/user-groups?flash=User+group+permissions+updated", http.StatusSeeOther)
}

func (s *Server) handleUserGroupDelete(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	groupID := parseInt64(r.PathValue("id"))
	if err := s.Store.DeleteUserGroup(r.Context(), acc.ID, groupID); err != nil {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/user-groups?error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/a/"+acc.Slug+"/panel/user-groups?flash=User+group+deleted", http.StatusSeeOther)
}

// --- Tenant Users (Admin & Standard User) ---

func (s *Server) handleUsersPage(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	members, err := s.Store.ListAccountMembers(r.Context(), acc.ID)
	if err != nil {
		http.Error(w, "Failed to load users", http.StatusInternalServerError)
		return
	}
	allWarehouses, _ := s.Store.ListWarehouses(r.Context(), acc.ID)
	userGroups, _ := s.Store.ListUserGroups(r.Context(), acc.ID)
	s.renderPage(w, "panel.html", "panel/users.html", s.panelData(r, "Users", "users", map[string]any{
		"Members":       members,
		"AllWarehouses": allWarehouses,
		"UserGroups":    userGroups,
	}))
}

func (s *Server) handleUserCreate(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	_ = r.ParseForm()
	email := strings.TrimSpace(r.FormValue("email"))
	fullName := strings.TrimSpace(r.FormValue("full_name"))
	password := r.FormValue("password")
	role := r.FormValue("role")
	if role != models.RoleAdmin && role != models.RoleStandard {
		role = models.RoleStandard
	}
	if email == "" || fullName == "" {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/users?error=Email+and+full+name+are+required", http.StatusSeeOther)
		return
	}
	var hash string
	if password != "" {
		if len(password) < 6 {
			http.Redirect(w, r, "/a/"+acc.Slug+"/panel/users?error=Password+must+be+at+least+6+characters+(or+leave+blank+for+Google+Sign-In)", http.StatusSeeOther)
			return
		}
		var err error
		hash, err = auth.HashPassword(password)
		if err != nil {
			http.Redirect(w, r, "/a/"+acc.Slug+"/panel/users?error=Password+error", http.StatusSeeOther)
			return
		}
	}

	allWH := r.FormValue("all_warehouses") == "1" || r.FormValue("all_warehouses") == "on"
	singleWHID := parseInt64(r.FormValue("warehouse_id"))
	userGroupID := parseInt64(r.FormValue("user_group_id"))
	var multiWHIDs []int64
	for _, v := range r.Form["warehouse_ids"] {
		if id := parseInt64(v); id > 0 {
			multiWHIDs = append(multiWHIDs, id)
		}
	}
	if role == models.RoleAdmin && !allWH && len(multiWHIDs) == 0 {
		allWH = true
	}

	if err := s.Store.UpsertAccountMember(r.Context(), acc.ID, email, fullName, hash, role, allWH, singleWHID, multiWHIDs, userGroupID); err != nil {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/users?error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/a/"+acc.Slug+"/panel/users?flash=User+added+to+tenant", http.StatusSeeOther)
}

func (s *Server) handleUserUpdate(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	targetUserID := parseInt64(r.PathValue("userId"))
	_ = r.ParseForm()
	role := r.FormValue("role")
	if role != models.RoleAdmin && role != models.RoleStandard {
		role = models.RoleStandard
	}
	allWH := r.FormValue("all_warehouses") == "1" || r.FormValue("all_warehouses") == "on"
	singleWHID := parseInt64(r.FormValue("warehouse_id"))
	userGroupID := parseInt64(r.FormValue("user_group_id"))
	var multiWHIDs []int64
	for _, v := range r.Form["warehouse_ids"] {
		if id := parseInt64(v); id > 0 {
			multiWHIDs = append(multiWHIDs, id)
		}
	}
	if role == models.RoleAdmin && !allWH && len(multiWHIDs) == 0 {
		allWH = true
	}

	if err := s.Store.UpdateAccountMember(r.Context(), acc.ID, targetUserID, role, allWH, singleWHID, multiWHIDs, userGroupID); err != nil {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/users?error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/a/"+acc.Slug+"/panel/users?flash=User+access+updated", http.StatusSeeOther)
}

func (s *Server) handleUserDelete(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	curUser := auth.CurrentUser(r.Context())
	targetUserID := parseInt64(r.PathValue("userId"))
	if targetUserID == curUser.ID {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/users?error=You+cannot+remove+yourself", http.StatusSeeOther)
		return
	}
	if err := s.Store.RemoveAccountMember(r.Context(), acc.ID, targetUserID); err != nil {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/users?error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/a/"+acc.Slug+"/panel/users?flash=User+removed+from+tenant", http.StatusSeeOther)
}

// --- Documents (Purchase Order & Goods In) ---

func (s *Server) handleDocumentsList(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	docType := r.PathValue("docType")
	if docType != "purchase_order" && docType != "goods_in" {
		http.NotFound(w, r)
		return
	}
	scopedIDs, _, _ := resolveWarehouseScope(r)
	docs, err := s.Store.ListDocuments(r.Context(), acc.ID, docType, scopedIDs)
	if err != nil {
		http.Error(w, "Failed to load documents", http.StatusInternalServerError)
		return
	}
	title := "Purchase Orders"
	if docType == "goods_in" {
		title = "Goods In"
	}
	s.renderPage(w, "panel.html", "panel/documents.html", s.panelData(r, title, docType, map[string]any{
		"DocType": docType,
		"Title":   title,
		"Docs":    docs,
	}))
}

func (s *Server) handleDocumentCreate(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	user := auth.CurrentUser(r.Context())
	docType := r.PathValue("docType")
	if docType != "purchase_order" && docType != "goods_in" {
		http.NotFound(w, r)
		return
	}
	whID := resolveMutationWarehouse(r, "warehouse_id")
	priceType := r.FormValue("price_type")
	if priceType != models.PriceTypeSales && priceType != models.PriceTypeCost {
		priceType = models.PriceTypeCost
	}
	doc, err := s.Store.CreateDocument(r.Context(), acc.ID, user.ID, whID, docType, priceType,
		r.FormValue("supplier"), r.FormValue("reference"), r.FormValue("notes"))
	if err != nil {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/documents/"+docType+"?error=Could+not+create+document", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/a/"+acc.Slug+"/panel/documents/view/"+strconvInt64(doc.ID), http.StatusSeeOther)
}

func (s *Server) handleDocumentDetail(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	docID := parseInt64(r.PathValue("id"))
	doc, err := s.Store.GetDocumentWithLines(r.Context(), acc.ID, docID)
	if err != nil || doc == nil {
		http.NotFound(w, r)
		return
	}
	if doc.WarehouseID > 0 && !auth.CanAccessWarehouse(r.Context(), doc.WarehouseID) {
		http.Error(w, "Warehouse access denied", http.StatusForbidden)
		return
	}
	s.renderPage(w, "panel.html", "panel/document_detail.html", s.panelData(r, doc.DocNumber, doc.DocType, map[string]any{
		"Doc": doc,
	}))
}

func (s *Server) handleDocumentPanelScan(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	docID := parseInt64(r.PathValue("id"))
	doc, err := s.Store.GetDocumentWithLines(r.Context(), acc.ID, docID)
	if err != nil || doc == nil || (doc.WarehouseID > 0 && !auth.CanAccessWarehouse(r.Context(), doc.WarehouseID)) {
		http.Error(w, "Access denied", http.StatusForbidden)
		return
	}
	code := strings.TrimSpace(r.FormValue("code"))
	qty, qtyErr := parseQty(r.FormValue("qty"), models.WholeQty(1))
	if qtyErr != nil {
		http.Error(w, qtyErr.Error(), http.StatusBadRequest)
		return
	}
	prod, err := s.Store.ScanProductIntoDocument(r.Context(), acc.ID, docID, code, qty)
	if err != nil {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/documents/view/"+strconvInt64(docID)+"?error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	if prod == nil {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/documents/view/"+strconvInt64(docID)+"?error=No+product+found+for+"+url.QueryEscape(code), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/a/"+acc.Slug+"/panel/documents/view/"+strconvInt64(docID)+"?flash=Added+"+url.QueryEscape(prod.ProductID), http.StatusSeeOther)
}

func (s *Server) handleDocumentPanelUpdateLine(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	docID := parseInt64(r.PathValue("id"))
	lineID := parseInt64(r.PathValue("lineId"))
	qty, qtyErr := parseQty(r.FormValue("qty"), 0)
	if qtyErr != nil {
		http.Error(w, qtyErr.Error(), http.StatusBadRequest)
		return
	}
	_ = s.Store.UpdateDocumentLineQty(r.Context(), acc.ID, docID, lineID, qty)
	http.Redirect(w, r, "/a/"+acc.Slug+"/panel/documents/view/"+strconvInt64(docID), http.StatusSeeOther)
}

func (s *Server) handleDocumentSubmit(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	docID := parseInt64(r.PathValue("id"))
	if err := s.Store.SubmitPurchaseOrder(r.Context(), acc.ID, docID); err != nil {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/documents/view/"+strconvInt64(docID)+"?error=Failed+to+submit+PO", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/a/"+acc.Slug+"/panel/documents/view/"+strconvInt64(docID)+"?flash=Purchase+Order+submitted", http.StatusSeeOther)
}

func (s *Server) handleDocumentPostGoodsIn(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	docID := parseInt64(r.PathValue("id"))
	if err := s.Store.PostGoodsIn(r.Context(), acc.ID, docID); err != nil {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/documents/view/"+strconvInt64(docID)+"?error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/a/"+acc.Slug+"/panel/documents/view/"+strconvInt64(docID)+"?flash=Goods+In+posted+and+warehouse+stock+updated", http.StatusSeeOther)
}

// --- Inventory Counts ---

func (s *Server) handleCountsList(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	scopedIDs, _, _ := resolveWarehouseScope(r)
	counts, err := s.Store.ListInventoryCounts(r.Context(), acc.ID, scopedIDs)
	if err != nil {
		http.Error(w, "Failed to load counts", http.StatusInternalServerError)
		return
	}
	s.renderPage(w, "panel.html", "panel/counts.html", s.panelData(r, "Inventory Counting", "counts", map[string]any{
		"Counts": counts,
	}))
}

func (s *Server) handleCountCreate(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	user := auth.CurrentUser(r.Context())
	whID := resolveMutationWarehouse(r, "warehouse_id")
	cnt, err := s.Store.CreateInventoryCount(r.Context(), acc.ID, user.ID, whID, r.FormValue("location"), r.FormValue("notes"))
	if err != nil {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/counts?error=Failed+to+create+count", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/a/"+acc.Slug+"/panel/counts/"+strconvInt64(cnt.ID), http.StatusSeeOther)
}

func (s *Server) handleCountDetail(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	cntID := parseInt64(r.PathValue("id"))
	cnt, err := s.Store.GetInventoryCountWithLines(r.Context(), acc.ID, cntID)
	if err != nil || cnt == nil {
		http.NotFound(w, r)
		return
	}
	if cnt.WarehouseID > 0 && !auth.CanAccessWarehouse(r.Context(), cnt.WarehouseID) {
		http.Error(w, "Warehouse access denied", http.StatusForbidden)
		return
	}
	s.renderPage(w, "panel.html", "panel/count_detail.html", s.panelData(r, cnt.CountNumber, "counts", map[string]any{
		"Count": cnt,
	}))
}

func (s *Server) handleCountPanelScan(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	cntID := parseInt64(r.PathValue("id"))
	cnt, err := s.Store.GetInventoryCountWithLines(r.Context(), acc.ID, cntID)
	if err != nil || cnt == nil || (cnt.WarehouseID > 0 && !auth.CanAccessWarehouse(r.Context(), cnt.WarehouseID)) {
		http.Error(w, "Access denied", http.StatusForbidden)
		return
	}
	code := strings.TrimSpace(r.FormValue("code"))
	qty, qtyErr := parseQty(r.FormValue("qty"), models.WholeQty(1))
	if qtyErr != nil {
		http.Error(w, qtyErr.Error(), http.StatusBadRequest)
		return
	}
	prod, err := s.Store.ScanProductIntoCount(r.Context(), acc.ID, cntID, code, qty)
	if err != nil {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/counts/"+strconvInt64(cntID)+"?error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	if prod == nil {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/counts/"+strconvInt64(cntID)+"?error=No+product+found+for+"+url.QueryEscape(code), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/a/"+acc.Slug+"/panel/counts/"+strconvInt64(cntID)+"?flash=Counted+"+url.QueryEscape(prod.ProductID), http.StatusSeeOther)
}

func (s *Server) handleCountPanelUpdateLine(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	cntID := parseInt64(r.PathValue("id"))
	lineID := parseInt64(r.PathValue("lineId"))
	qty, qtyErr := parseQty(r.FormValue("qty"), models.WholeQty(-1))
	if qtyErr != nil {
		http.Error(w, qtyErr.Error(), http.StatusBadRequest)
		return
	}
	_ = s.Store.SetCountLineQty(r.Context(), acc.ID, cntID, lineID, qty)
	http.Redirect(w, r, "/a/"+acc.Slug+"/panel/counts/"+strconvInt64(cntID), http.StatusSeeOther)
}

func (s *Server) handleCountApply(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	cntID := parseInt64(r.PathValue("id"))
	if err := s.Store.ApplyInventoryCount(r.Context(), acc.ID, cntID); err != nil {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/counts/"+strconvInt64(cntID)+"?error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/a/"+acc.Slug+"/panel/counts/"+strconvInt64(cntID)+"?flash=Inventory+count+applied+to+warehouse+stock", http.StatusSeeOther)
}

// --- Settings ---

func (s *Server) handleSettingsPage(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	members, _ := s.Store.ListAccountMembers(r.Context(), acc.ID)
	warehouses, _ := s.Store.ListWarehouses(r.Context(), acc.ID)
	groups, _ := s.Store.ListUserGroups(r.Context(), acc.ID)
	s.renderPage(w, "panel.html", "panel/settings.html", s.panelData(r, "Settings", "settings", map[string]any{
		"Members":       members,
		"AllWarehouses": warehouses,
		"UserGroups":    groups,
		"PWAURL":        s.Config.AppBaseURL + "/a/" + acc.Slug + "/pwa",
		"GoogleEnabled": s.Config.GoogleAuthEnabled(),
	}))
}

func (s *Server) handleSettingsUpdate(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	name := strings.TrimSpace(r.FormValue("name"))
	currency := strings.TrimSpace(r.FormValue("currency"))
	if name == "" {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/settings?error=Name+is+required", http.StatusSeeOther)
		return
	}
	_ = s.Store.UpdateAccount(r.Context(), acc.ID, name, currency)
	http.Redirect(w, r, "/a/"+acc.Slug+"/panel/settings?flash=Settings+saved", http.StatusSeeOther)
}

func (s *Server) handleSettingsAuthPolicyUpdate(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	allowGoogle := r.FormValue("allow_google_auth") == "1" || r.FormValue("allow_google_auth") == "on"
	googleDomain := strings.TrimSpace(r.FormValue("google_allowed_domain"))
	requireMFAAdmins := r.FormValue("require_mfa_admins") == "1" || r.FormValue("require_mfa_admins") == "on"

	if err := s.Store.UpdateAccountAuthPolicy(r.Context(), acc.ID, allowGoogle, googleDomain, requireMFAAdmins); err != nil {
		http.Redirect(w, r, "/a/"+acc.Slug+"/panel/settings?error="+url.QueryEscape("Failed to update authentication policy"), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/a/"+acc.Slug+"/panel/settings?flash="+url.QueryEscape("Authentication & security policy saved"), http.StatusSeeOther)
}

func strconvInt64(v int64) string {
	return strings.TrimSpace(fmtInt64(v))
}

func fmtInt64(v int64) string {
	if v == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	neg := v < 0
	if neg {
		v = -v
	}
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
