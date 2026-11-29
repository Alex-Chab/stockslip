package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	cfgPath := flag.String("config", "config.json", "Path to connector JSON config file")
	statePath := flag.String("state", "state.json", "Path to connector sync watermark state file")
	listenAddr := flag.String("listen", "127.0.0.1:8787", "Loopback address for local setup/status web UI")
	runOnce := flag.Bool("once", false, "Run a single sync pass and exit")
	checkOnly := flag.Bool("check", false, "Verify StockSlip heartbeat and iVend 6.6 SQL Server connectivity, then exit")
	fullResync := flag.Bool("full", false, "Reset watermarks and run a full resync")
	stockOnly := flag.Bool("stock-only", false, "Sync only stock and prices/costs")
	maxRecords := flag.Int("limit", 0, "Optional max records per entity (for smoke testing)")
	flag.Parse()

	cfg, err := LoadConfig(*cfgPath)
	if err != nil {
		log.Fatalf("load config %s: %v", *cfgPath, err)
	}
	state, err := LoadState(*statePath)
	if err != nil {
		log.Fatalf("load state %s: %v", *statePath, err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *checkOnly {
		if err := runCheck(ctx, cfg); err != nil {
			log.Fatalf("check failed: %v", err)
		}
		return
	}

	engine := NewEngine(*cfgPath, state)

	if *runOnce {
		summary, err := engine.Run(ctx, cfg, SyncOptions{
			FullResync: *fullResync,
			StockOnly:  *stockOnly,
			MaxRecords: *maxRecords,
		})
		if err != nil {
			log.Fatalf("sync failed: %v", err)
		}
		fmt.Printf("Sync completed in %s\n", summary.FinishedAt.Sub(summary.StartedAt).Round(time.Millisecond))
		return
	}

	// Daemon mode: start local loopback setup UI + scheduled background sync loops
	ui := NewWebUI(*cfgPath, state, engine)
	srv := &http.Server{
		Addr:              *listenAddr,
		Handler:           ui.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		log.Printf("StockSlip iVend 6.6 Connector v%s setup UI listening on http://%s", ConnectorVersion, *listenAddr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("web UI server: %v", err)
		}
	}()

	go runScheduler(ctx, *cfgPath, engine)

	<-ctx.Done()
	log.Printf("shutting down connector...")
	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
}

func runCheck(ctx context.Context, cfg Config) error {
	if !cfg.IsConfigured() {
		return fmt.Errorf("missing required config (StockSlip URL/token and iVend SQL host/db/user)")
	}
	client := NewStockSlipClient(cfg.StockSlipURL, cfg.ConnectorToken)
	hb, err := client.Heartbeat(ctx)
	if err != nil {
		return fmt.Errorf("StockSlip heartbeat: %w", err)
	}
	fmt.Printf("StockSlip OK: workspace=/%s (%s), connector=%s (id=%d)\n",
		hb.Workspace.Slug, hb.Workspace.Currency, hb.Connector.Name, hb.Connector.ID)

	reader, err := OpenIVend(ctx, cfg)
	if err != nil {
		return fmt.Errorf("iVend SQL connect: %w", err)
	}
	defer reader.Close()

	info, err := reader.Check(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("iVend 6.6 OK: version=%s warehouses=%d vendors=%d products=%d barcodes=%d price_lists=%d\n",
		info.DBVersion, info.Warehouses, info.Vendors, info.Products, info.Barcodes, info.PriceLists)
	return nil
}

func runScheduler(ctx context.Context, cfgPath string, engine *Engine) {
	// Run an initial sync shortly after startup if already configured
	select {
	case <-ctx.Done():
		return
	case <-time.After(3 * time.Second):
	}
	if cfg, err := LoadConfig(cfgPath); err == nil && cfg.IsConfigured() {
		if _, err := engine.Run(ctx, cfg, SyncOptions{}); err != nil {
			log.Printf("[scheduler] initial sync error: %v", err)
		}
	}

	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	lastStock := time.Now()
	lastMaster := time.Now()
	lastFull := time.Now()

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			cfg, err := LoadConfig(cfgPath)
			if err != nil || !cfg.IsConfigured() || engine.IsRunning() {
				continue
			}
			if now.Sub(lastFull) >= time.Duration(cfg.FullResyncHours)*time.Hour {
				if _, err := engine.Run(ctx, cfg, SyncOptions{FullResync: true}); err != nil {
					log.Printf("[scheduler] full resync error: %v", err)
				}
				lastFull = now
				lastMaster = now
				lastStock = now
			} else if now.Sub(lastMaster) >= time.Duration(cfg.MasterDataIntervalMinutes)*time.Minute {
				if _, err := engine.Run(ctx, cfg, SyncOptions{}); err != nil {
					log.Printf("[scheduler] master data sync error: %v", err)
				}
				lastMaster = now
				lastStock = now
			} else if now.Sub(lastStock) >= time.Duration(cfg.StockIntervalMinutes)*time.Minute {
				if _, err := engine.Run(ctx, cfg, SyncOptions{StockOnly: true}); err != nil {
					log.Printf("[scheduler] stock/price sync error: %v", err)
				}
				lastStock = now
			}
		}
	}
}
