package handlers

import (
	"bytes"
	"html/template"
	"strings"
	"testing"

	"inventory-saas/internal/config"
	"inventory-saas/internal/models"
	"inventory-saas/internal/web"
)

func TestAllTemplatesParse(t *testing.T) {
	srv := NewServer(nil, config.Config{})

	pages := []struct {
		layout string
		page   string
	}{
		{"base.html", "auth/landing.html"},
		{"base.html", "auth/login.html"},
		{"base.html", "auth/signup.html"},
		{"base.html", "auth/accounts.html"},
		{"base.html", "auth/oauth_consent.html"},
		{"base.html", "docs/portal.html"},
		{"panel.html", "panel/dashboard.html"},
		{"panel.html", "panel/warehouses.html"},
		{"panel.html", "panel/users.html"},
		{"panel.html", "panel/user_groups.html"},
		{"panel.html", "panel/prices.html"},
		{"panel.html", "panel/products.html"},
		{"panel.html", "panel/documents.html"},
		{"panel.html", "panel/document_detail.html"},
		{"panel.html", "panel/counts.html"},
		{"panel.html", "panel/count_detail.html"},
		{"panel.html", "panel/settings.html"},
		{"panel.html", "panel/connectors.html"},
		{"pwa.html", "pwa/app.html"},
	}

	for _, tc := range pages {
		_, err := template.New("").Funcs(srv.Funcs).ParseFS(web.Assets,
			"templates/layouts/"+tc.layout,
			"templates/"+tc.page,
		)
		if err != nil {
			t.Errorf("failed to parse page %s + %s: %v", tc.layout, tc.page, err)
		}
	}

	partials := []string{
		"panel/product_rows.html",
		"pwa/price_result.html",
		"pwa/doc_scanner.html",
		"pwa/doc_lines.html",
		"pwa/count_scanner.html",
		"pwa/count_lines.html",
	}

	for _, p := range partials {
		_, err := template.New("").Funcs(srv.Funcs).ParseFS(web.Assets, "templates/"+p)
		if err != nil {
			t.Errorf("failed to parse partial %s: %v", p, err)
		}
	}
}

func TestMemberWarehouseAccess(t *testing.T) {
	adminAll := models.AccountMember{Role: models.RoleAdmin, AllWarehouses: true}
	if !adminAll.HasWarehouse(1) || !adminAll.HasWarehouse(99) {
		t.Fatal("admin with all_warehouses should access any warehouse")
	}

	adminSubset := models.AccountMember{Role: models.RoleAdmin, AllWarehouses: false, WarehouseIDs: []int64{1, 3}}
	if !adminSubset.HasWarehouse(1) || adminSubset.HasWarehouse(2) || !adminSubset.HasWarehouse(3) {
		t.Fatal("admin with subset should only access linked warehouses")
	}

	std := models.AccountMember{Role: models.RoleStandard, WarehouseID: 2}
	if std.HasWarehouse(1) || !std.HasWarehouse(2) {
		t.Fatal("standard user should only access their single assigned warehouse")
	}
}

func TestScannerPermissions(t *testing.T) {
	full := models.FullScannerPermissions()
	if !full.HasAnyModule() || full.FirstEnabledTab() != "price" {
		t.Fatal("full permissions should default to price tab")
	}

	poOnly := models.ScannerPermissions{CanPurchaseOrder: true}
	if !poOnly.HasAnyModule() || poOnly.FirstEnabledTab() != "po" {
		t.Fatalf("expected first enabled tab 'po', got %q", poOnly.FirstEnabledTab())
	}

	none := models.ScannerPermissions{}
	if none.HasAnyModule() || none.FirstEnabledTab() != "" {
		t.Fatal("empty permissions should have no enabled module")
	}
}

func TestFilterPWASyncProductPermissions(t *testing.T) {
	cost := 12.5
	sell := 29.99
	total := models.WholeQty(42)
	base := models.PWASyncProduct{
		ID:              1,
		ProductID:       "SKU-1001",
		Barcode:         "4006381333931",
		Name:            "Scanner",
		CostPrice:       &cost,
		SellPrice:       &sell,
		StockQty:        &total,
		WarehouseStocks: map[int64]models.Qty{1: models.WholeQty(16)},
	}

	restricted := models.ScannerPermissions{
		ShowSalesPrice:     true,
		ShowCostPrice:      false,
		ShowWarehouseStock: true,
	}
	stdOut := filterPWASyncProduct(base, restricted, false)
	if stdOut.SellPrice == nil || *stdOut.SellPrice != 29.99 {
		t.Fatal("expected sales price to remain visible")
	}
	if stdOut.CostPrice != nil {
		t.Fatal("expected cost price to be stripped for restricted group")
	}
	if stdOut.StockQty != nil {
		t.Fatal("expected aggregate stock_qty to be stripped for standard user")
	}
	if stdOut.WarehouseStocks[1] != models.WholeQty(16) {
		t.Fatal("expected allowed warehouse stock to remain visible")
	}

	noStock := models.ScannerPermissions{ShowWarehouseStock: false}
	noStockOut := filterPWASyncProduct(base, noStock, true)
	if noStockOut.WarehouseStocks != nil || noStockOut.StockQty != nil {
		t.Fatal("expected all stock fields to be stripped when ShowWarehouseStock is false")
	}
}

func TestPWAPriceResultRendersVariants(t *testing.T) {
	srv := NewServer(nil, config.Config{})
	tmpl, err := template.New("").Funcs(srv.Funcs).ParseFS(web.Assets, "templates/pwa/price_result.html")
	if err != nil {
		t.Fatalf("parse price_result.html: %v", err)
	}

	prod := &models.Product{
		ID:             1,
		ProductID:      "SKU-2001-BLK-M",
		Barcode:        "4006381440011",
		Name:           "Cotton Crew T-Shirt",
		Category:       "Apparel",
		Size:           "M",
		Color:          "Black",
		Unit:           "pcs",
		SellPrice:      19.99,
		WarehouseStock: models.WholeQty(14),
		MinStock:       models.WholeQty(5),
	}
	variants := []models.Product{
		*prod,
		{
			ID:             2,
			ProductID:      "SKU-2001-NVY-L",
			Barcode:        "4006381440042",
			Name:           "Cotton Crew T-Shirt",
			Category:       "Apparel",
			Size:           "L",
			Color:          "Navy",
			Unit:           "pcs",
			SellPrice:      19.99,
			WarehouseStock: 0,
			MinStock:       models.WholeQty(5),
		},
	}

	var buf bytes.Buffer
	err = tmpl.ExecuteTemplate(&buf, "price_result.html", map[string]any{
		"Account":       &models.Account{ID: 1, Slug: "demo-store", Currency: "USD", Role: models.RoleStandard},
		"Product":       prod,
		"Variants":      variants,
		"WarehouseID":   int64(1),
		"WarehouseName": "Main Warehouse",
		"Perms":         models.FullScannerPermissions(),
	})
	if err != nil {
		t.Fatalf("execute price_result.html: %v", err)
	}
	out := buf.String()
	for _, want := range []string{"Color:", "Black", "Size:", "Other Sizes &amp; Colors (2)", "Navy &middot; L", "Out"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected rendered price_result.html to contain %q", want)
		}
	}
}
