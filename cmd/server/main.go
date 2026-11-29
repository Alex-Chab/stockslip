package main

import (
	"context"
	"log"
	"net/http"
	"time"

	"inventory-saas/internal/config"
	"inventory-saas/internal/db"
	"inventory-saas/internal/handlers"
)

func main() {
	cfg := config.Load()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	store, err := db.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("database connection failed: %v", err)
	}
	defer store.Close()

	if err := store.Migrate(ctx); err != nil {
		log.Fatalf("database migration failed: %v", err)
	}
	if cfg.SeedDemo {
		if err := store.SeedDemo(ctx); err != nil {
			log.Printf("seed warning: %v", err)
		}
	}

	srv := handlers.NewServer(store, cfg)
	addr := ":" + cfg.Port
	log.Printf("StockSlip Inventory SaaS listening on http://localhost%s", addr)
	if cfg.SeedDemo {
		log.Printf("Demo login: admin@demo.local / demo1234 (account: demo-store)")
	}
	if err := http.ListenAndServe(addr, srv.Routes()); err != nil {
		log.Fatalf("server error: %v", err)
	}
}
