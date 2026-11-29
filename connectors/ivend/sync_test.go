package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestStateAtomicSaveAndLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")

	st, err := LoadState(path)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	wm := time.Date(2026, 11, 29, 20, 0, 0, 0, time.UTC)
	if err := st.Update("stock", func(es *EntityState) {
		es.BackfillDone = true
		es.Watermark = wm
		es.TotalSent = 500
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}

	reloaded, err := LoadState(path)
	if err != nil {
		t.Fatalf("reload LoadState: %v", err)
	}
	got := reloaded.Get("stock")
	if !got.BackfillDone || !got.Watermark.Equal(wm) || got.TotalSent != 500 {
		t.Fatalf("unexpected reloaded state: %+v", got)
	}
}

func TestConfigSaveLoadAndNormalize(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")

	cfg := DefaultConfig()
	cfg.StockSlipURL = "https://stockslip.app/"
	cfg.ConnectorToken = "ssc_testtoken"
	cfg.SQLHost = "devserver"
	cfg.SQLDatabase = "CXSRetail_SNN1"
	cfg.SQLUser = "stockslip_ro"
	cfg.BatchSize = 9999 // must clamp to 500

	if err := SaveConfig(path, cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	got, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if got.StockSlipURL != "https://stockslip.app" {
		t.Fatalf("StockSlipURL = %q", got.StockSlipURL)
	}
	if got.BatchSize != 500 {
		t.Fatalf("BatchSize = %d, want 500", got.BatchSize)
	}
	if !got.IsConfigured() {
		t.Fatalf("expected IsConfigured() == true")
	}
}

func TestStockSlipClientRetriesOn5xx(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ssc_demo" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"retry"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(BatchResult{Received: 1, Created: 1, Rejected: []BatchRejection{}})
	}))
	defer srv.Close()

	client := NewStockSlipClient(srv.URL, "ssc_demo")
	res, err := client.SendBatch(context.Background(), "warehouses", []WarehouseRecord{
		{ExternalID: "wh-1", Code: "SHOP", Name: "Shop"},
	})
	if err != nil {
		t.Fatalf("SendBatch: %v", err)
	}
	if res.Created != 1 || attempts.Load() != 2 {
		t.Fatalf("res=%+v attempts=%d", res, attempts.Load())
	}
}

func TestBatchLimit(t *testing.T) {
	if got := batchLimit(500, 0, 1000); got != 500 {
		t.Fatalf("unlimited batchLimit = %d, want 500", got)
	}
	if got := batchLimit(500, 120, 100); got != 20 {
		t.Fatalf("remaining batchLimit = %d, want 20", got)
	}
	if got := batchLimit(500, 100, 100); got != 0 {
		t.Fatalf("exhausted batchLimit = %d, want 0", got)
	}
}

func TestLiveIVend66Reads(t *testing.T) {
	if os.Getenv("IVEND_LIVE_TEST") != "1" {
		t.Skip("set IVEND_LIVE_TEST=1 with IVEND_SQL_* env vars to run live iVend 6.6 read test")
	}
	cfg := DefaultConfig()
	cfg.applyEnvOverrides()
	cfg.normalize()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	reader, err := OpenIVend(ctx, cfg)
	if err != nil {
		t.Fatalf("OpenIVend: %v", err)
	}
	defer reader.Close()

	info, err := reader.Check(ctx)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	t.Logf("iVend %s: warehouses=%d vendors=%d products=%d barcodes=%d price_lists=%d",
		info.DBVersion, info.Warehouses, info.Vendors, info.Products, info.Barcodes, info.PriceLists)

	whs, err := reader.ReadWarehouses(ctx, 10, "", nil, nil)
	if err != nil {
		t.Fatalf("ReadWarehouses: %v", err)
	}
	t.Logf("ReadWarehouses: %d records", len(whs.Records))

	sups, err := reader.ReadSuppliers(ctx, 10, "", nil)
	if err != nil {
		t.Fatalf("ReadSuppliers: %v", err)
	}
	t.Logf("ReadSuppliers: %d records", len(sups.Records))

	prods, err := reader.ReadProducts(ctx, 10, "", nil)
	if err != nil {
		t.Fatalf("ReadProducts: %v", err)
	}
	t.Logf("ReadProducts: %d records", len(prods.Records))

	bcs, err := reader.ReadBarcodes(ctx, 10, "", nil)
	if err != nil {
		t.Fatalf("ReadBarcodes: %v", err)
	}
	t.Logf("ReadBarcodes: %d records", len(bcs.Records))

	pls, err := reader.ListPriceLists(ctx)
	if err != nil {
		t.Fatalf("ListPriceLists: %v", err)
	}
	if len(pls) > 0 {
		prices, err := reader.ReadPriceListMatrix(ctx, pls[0].Key, "sales", 10, "", nil)
		if err != nil {
			t.Fatalf("ReadPriceListMatrix: %v", err)
		}
		t.Logf("ReadPriceListMatrix (%s): %d records", pls[0].Name, len(prices.Records))
	}

	costs, err := reader.ReadLatestProductCosts(ctx, 10, "", nil)
	if err != nil {
		t.Fatalf("ReadLatestProductCosts: %v", err)
	}
	t.Logf("ReadLatestProductCosts: %d records", len(costs.Records))

	var whKeys []string
	for _, w := range whs.Records {
		whKeys = append(whKeys, w.ExternalID)
	}
	stock, err := reader.ReadStock(ctx, 10, "", nil, whKeys, false, true)
	if err != nil {
		t.Fatalf("ReadStock: %v", err)
	}
	t.Logf("ReadStock: %d records", len(stock.Records))
}
