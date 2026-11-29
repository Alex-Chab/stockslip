package main

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
)

const watermarkSafetyOverlap = 2 * time.Second

// SyncOptions controls a single sync invocation.
type SyncOptions struct {
	FullResync bool // reset backfills and re-scan everything
	StockOnly  bool // only poll stock + prices/costs (fast 5-min loop)
	MaxRecords int  // optional cap per entity for quick smoke testing (0 = unlimited)
}

type SyncSummary struct {
	StartedAt  time.Time
	FinishedAt time.Time
	Counts     map[string]EntityStats
	Error      string
}

type EntityStats struct {
	Sent     int
	Created  int
	Updated  int
	Rejected int
}

// LiveProgress tracks what the currently running sync pass is doing for the local UI.
type LiveProgress struct {
	Running      bool   `json:"running"`
	Step         string `json:"step"`
	StepIndex    int    `json:"step_index"`
	StepTotal    int    `json:"step_total"`
	SentInStep   int    `json:"sent_in_step"`
	TargetInStep int    `json:"target_in_step"` // estimated total rows for this step (0 if unknown)
	Message      string `json:"message"`
}

// Engine coordinates read-only iVend 6.6 reads and StockSlip Connector API pushes.
type Engine struct {
	mu       sync.Mutex
	running  bool
	progress LiveProgress
	cfgPath  string
	state    *SyncState
}

func NewEngine(cfgPath string, state *SyncState) *Engine {
	return &Engine{cfgPath: cfgPath, state: state}
}

func (e *Engine) IsRunning() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.running
}

func (e *Engine) Progress() LiveProgress {
	e.mu.Lock()
	defer e.mu.Unlock()
	p := e.progress
	p.Running = e.running
	return p
}

func (e *Engine) setProgress(step string, idx, total, sent, target int, msg string) {
	e.mu.Lock()
	e.progress = LiveProgress{
		Running:      e.running,
		Step:         step,
		StepIndex:    idx,
		StepTotal:    total,
		SentInStep:   sent,
		TargetInStep: target,
		Message:      msg,
	}
	e.mu.Unlock()
}

func (e *Engine) addStepProgress(sent int) {
	e.mu.Lock()
	e.progress.SentInStep += sent
	e.mu.Unlock()
}

func (e *Engine) Run(ctx context.Context, cfg Config, opts SyncOptions) (*SyncSummary, error) {
	e.mu.Lock()
	if e.running {
		e.mu.Unlock()
		return nil, fmt.Errorf("a sync is already in progress")
	}
	e.running = true
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		e.running = false
		e.progress = LiveProgress{}
		e.mu.Unlock()
	}()

	e.setProgress("connecting", 0, 7, 0, 0, "Connecting to StockSlip and iVend 6.6...")

	summary := &SyncSummary{
		StartedAt: time.Now().UTC(),
		Counts:    map[string]EntityStats{},
	}

	if !cfg.IsConfigured() {
		return summary, fmt.Errorf("connector is not configured (set StockSlip URL, token, and iVend SQL Server settings)")
	}

	client := NewStockSlipClient(cfg.StockSlipURL, cfg.ConnectorToken)
	hb, err := client.Heartbeat(ctx)
	if err != nil {
		_ = e.state.SetLastSync("error: "+err.Error(), false)
		return summary, fmt.Errorf("StockSlip heartbeat failed: %w", err)
	}
	log.Printf("[sync] connected to StockSlip workspace /%s (%s)", hb.Workspace.Slug, hb.Workspace.Currency)

	reader, err := OpenIVend(ctx, cfg)
	if err != nil {
		_ = e.state.SetLastSync("error: "+err.Error(), false)
		return summary, fmt.Errorf("iVend SQL connect failed: %w", err)
	}
	defer reader.Close()

	info, err := reader.Check(ctx)
	if err != nil {
		_ = e.state.SetLastSync("error: "+err.Error(), false)
		return summary, err
	}
	log.Printf("[sync] connected to iVend %s (%d products, %d warehouses, %d vendors)", info.DBVersion, info.Products, info.Warehouses, info.Vendors)

	if opts.FullResync {
		if err := e.state.ResetBackfill(); err != nil {
			return summary, err
		}
	}

	// Never run StockOnly before warehouses & products have completed their initial backfill!
	if opts.StockOnly && (!e.state.Get("warehouses").BackfillDone || !e.state.Get("products").BackfillDone) {
		log.Printf("[sync] promoting stock-only run to full master-data sync because initial products backfill is not complete yet")
		opts.StockOnly = false
	}

	// Resolve active warehouse keys if user didn't filter them explicitly
	whKeys := cfg.WarehouseKeys
	if len(whKeys) == 0 {
		if whs, err := reader.ListActiveWarehouses(ctx); err == nil {
			for _, w := range whs {
				whKeys = append(whKeys, w.Key)
			}
		}
	}

	// Dependency order: warehouses -> suppliers -> products -> barcodes -> sales_prices -> cost_prices -> stock
	// Note: stock & prices are ALWAYS checked even on StockOnly runs because iVend updates them independently of InvProduct!
	type step struct {
		name   string
		target int
		run    func() (EntityStats, error)
	}
	var steps []step
	if !opts.StockOnly {
		steps = append(steps,
			step{"warehouses", info.Warehouses, func() (EntityStats, error) { return e.syncWarehouses(ctx, reader, client, cfg, whKeys, opts.MaxRecords) }},
			step{"suppliers", info.Vendors, func() (EntityStats, error) { return e.syncSuppliers(ctx, reader, client, cfg, opts.MaxRecords) }},
			step{"products", info.Products, func() (EntityStats, error) { return e.syncProducts(ctx, reader, client, cfg, opts.MaxRecords) }},
			step{"barcodes", info.Barcodes, func() (EntityStats, error) { return e.syncBarcodes(ctx, reader, client, cfg, opts.MaxRecords) }},
		)
	}
	steps = append(steps,
		step{"sales_prices", info.Products, func() (EntityStats, error) { return e.syncSalesPrices(ctx, reader, client, cfg, opts.MaxRecords) }},
		step{"cost_prices", info.Products, func() (EntityStats, error) { return e.syncCostPrices(ctx, reader, client, cfg, opts.MaxRecords) }},
		step{"stock", 0, func() (EntityStats, error) { return e.syncStock(ctx, reader, client, cfg, whKeys, opts.MaxRecords) }},
	)

	for i, st := range steps {
		target := st.target
		if opts.MaxRecords > 0 && (target == 0 || opts.MaxRecords < target) {
			target = opts.MaxRecords
		}
		if e.state.Get(st.name).BackfillDone {
			target = 0 // incremental pass: unknown delta count
		}
		e.setProgress(st.name, i+1, len(steps), 0, target, fmt.Sprintf("Syncing %s...", st.name))
		stats, err := st.run()
		summary.Counts[st.name] = stats
		if err != nil {
			summary.Error = fmt.Sprintf("%s: %v", st.name, err)
			summary.FinishedAt = time.Now().UTC()
			_ = e.state.Update(st.name, func(es *EntityState) {
				es.LastRunAt = time.Now().UTC()
				es.LastError = err.Error()
			})
			_ = e.state.SetLastSync("error: "+summary.Error, false)
			return summary, err
		}
		log.Printf("[sync] %-12s sent=%d created=%d updated=%d rejected=%d", st.name, stats.Sent, stats.Created, stats.Updated, stats.Rejected)
	}

	summary.FinishedAt = time.Now().UTC()
	_ = e.state.SetLastSync("ok", opts.FullResync)
	return summary, nil
}

func (e *Engine) entityQueryParams(entity string) (afterKey string, since *time.Time, isBackfill bool) {
	es := e.state.Get(entity)
	if !es.BackfillDone {
		return es.CursorKey, nil, true
	}
	if !es.Watermark.IsZero() {
		s := es.Watermark.Add(-watermarkSafetyOverlap)
		return "", &s, false
	}
	return "", nil, false
}

func (e *Engine) recordBatchProgress(entity string, res *BatchResult, lastKey string, maxMod time.Time, isBackfill bool) {
	e.addStepProgress(res.Received)
	_ = e.state.Update(entity, func(es *EntityState) {
		es.LastRunAt = time.Now().UTC()
		es.LastError = ""
		es.TotalSent += res.Received
		es.TotalCreated += res.Created
		es.TotalUpdated += res.Updated
		es.TotalReject += len(res.Rejected)
		if len(res.Rejected) > 0 {
			es.SampleRejection = fmt.Sprintf("%s: %s", res.Rejected[0].ExternalID, res.Rejected[0].Error)
		}
		if isBackfill {
			es.CursorKey = lastKey
		}
		if !maxMod.IsZero() && maxMod.After(es.Watermark) {
			es.Watermark = maxMod
		}
	})
}

func (e *Engine) markEntityDone(entity string, isBackfill bool, hitCap bool) {
	if hitCap {
		return // don't mark backfill complete if --limit capped it
	}
	_ = e.state.Update(entity, func(es *EntityState) {
		es.LastRunAt = time.Now().UTC()
		es.LastError = ""
		if isBackfill {
			es.BackfillDone = true
			es.CursorKey = ""
		}
		if es.Watermark.IsZero() {
			es.Watermark = time.Now().UTC()
		}
	})
}

func batchLimit(batchSize, maxRecords, sentSoFar int) int {
	lim := batchSize
	if maxRecords > 0 {
		rem := maxRecords - sentSoFar
		if rem <= 0 {
			return 0
		}
		if rem < lim {
			lim = rem
		}
	}
	return lim
}

func (e *Engine) syncWarehouses(ctx context.Context, r *IVendReader, c *StockSlipClient, cfg Config, whKeys []string, maxRecs int) (EntityStats, error) {
	var stats EntityStats
	afterKey, since, isBackfill := e.entityQueryParams("warehouses")
	for {
		lim := batchLimit(cfg.BatchSize, maxRecs, stats.Sent)
		if lim == 0 {
			e.markEntityDone("warehouses", isBackfill, true)
			return stats, nil
		}
		batch, err := r.ReadWarehouses(ctx, lim, afterKey, since, whKeys)
		if err != nil {
			return stats, err
		}
		if len(batch.Records) == 0 {
			e.markEntityDone("warehouses", isBackfill, false)
			return stats, nil
		}
		res, err := c.SendBatch(ctx, "warehouses", batch.Records)
		if err != nil {
			return stats, err
		}
		stats.Sent += res.Received
		stats.Created += res.Created
		stats.Updated += res.Updated
		stats.Rejected += len(res.Rejected)
		e.recordBatchProgress("warehouses", res, batch.LastKey, batch.MaxMod, isBackfill)
		afterKey = batch.LastKey
		if len(batch.Records) < lim {
			e.markEntityDone("warehouses", isBackfill, false)
			return stats, nil
		}
	}
}

func (e *Engine) syncSuppliers(ctx context.Context, r *IVendReader, c *StockSlipClient, cfg Config, maxRecs int) (EntityStats, error) {
	var stats EntityStats
	afterKey, since, isBackfill := e.entityQueryParams("suppliers")
	for {
		lim := batchLimit(cfg.BatchSize, maxRecs, stats.Sent)
		if lim == 0 {
			e.markEntityDone("suppliers", isBackfill, true)
			return stats, nil
		}
		batch, err := r.ReadSuppliers(ctx, lim, afterKey, since)
		if err != nil {
			return stats, err
		}
		if len(batch.Records) == 0 {
			e.markEntityDone("suppliers", isBackfill, false)
			return stats, nil
		}
		res, err := c.SendBatch(ctx, "suppliers", batch.Records)
		if err != nil {
			return stats, err
		}
		stats.Sent += res.Received
		stats.Created += res.Created
		stats.Updated += res.Updated
		stats.Rejected += len(res.Rejected)
		e.recordBatchProgress("suppliers", res, batch.LastKey, batch.MaxMod, isBackfill)
		afterKey = batch.LastKey
		if len(batch.Records) < lim {
			e.markEntityDone("suppliers", isBackfill, false)
			return stats, nil
		}
	}
}

func (e *Engine) syncProducts(ctx context.Context, r *IVendReader, c *StockSlipClient, cfg Config, maxRecs int) (EntityStats, error) {
	var stats EntityStats
	afterKey, since, isBackfill := e.entityQueryParams("products")
	for {
		lim := batchLimit(cfg.BatchSize, maxRecs, stats.Sent)
		if lim == 0 {
			e.markEntityDone("products", isBackfill, true)
			return stats, nil
		}
		batch, err := r.ReadProducts(ctx, lim, afterKey, since)
		if err != nil {
			return stats, err
		}
		if len(batch.Records) == 0 {
			e.markEntityDone("products", isBackfill, false)
			return stats, nil
		}
		res, err := c.SendBatch(ctx, "products", batch.Records)
		if err != nil {
			return stats, err
		}
		// Real-world iVend catalogs often have duplicate InvProduct.UPC across two SKUs.
		// StockSlip enforces unique barcodes per workspace, so retry any duplicate-barcode
		// rejections with an empty barcode so the product, its prices, and its stock still sync!
		var dupRetries []ProductRecord
		var remainingRejects []BatchRejection
		for _, rej := range res.Rejected {
			if rej.Index >= 0 && rej.Index < len(batch.Records) && strings.Contains(rej.Error, "belongs to another product") {
				rec := batch.Records[rej.Index]
				empty := ""
				rec.Barcode = &empty
				dupRetries = append(dupRetries, rec)
			} else {
				remainingRejects = append(remainingRejects, rej)
			}
		}
		if len(dupRetries) > 0 {
			retryRes, retryErr := c.SendBatch(ctx, "products", dupRetries)
			if retryErr != nil {
				return stats, retryErr
			}
			res.Created += retryRes.Created
			res.Updated += retryRes.Updated
			res.Rejected = append(remainingRejects, retryRes.Rejected...)
			log.Printf("[sync] products: retried %d duplicate-UPC item(s) without barcode (created=%d updated=%d rejected=%d)",
				len(dupRetries), retryRes.Created, retryRes.Updated, len(retryRes.Rejected))
		}
		// If no SalesPriceListKey is configured, push InvProduct.BasePrice right after products
		if cfg.SalesPriceListKey == "" && len(batch.BasePrices) > 0 {
			_, _ = c.SendBatch(ctx, "prices", batch.BasePrices)
		}
		stats.Sent += res.Received
		stats.Created += res.Created
		stats.Updated += res.Updated
		stats.Rejected += len(res.Rejected)
		e.recordBatchProgress("products", res, batch.LastKey, batch.MaxMod, isBackfill)
		afterKey = batch.LastKey
		if len(batch.Records) < lim {
			e.markEntityDone("products", isBackfill, false)
			return stats, nil
		}
	}
}

func (e *Engine) syncBarcodes(ctx context.Context, r *IVendReader, c *StockSlipClient, cfg Config, maxRecs int) (EntityStats, error) {
	var stats EntityStats
	afterKey, since, isBackfill := e.entityQueryParams("barcodes")
	for {
		lim := batchLimit(cfg.BatchSize, maxRecs, stats.Sent)
		if lim == 0 {
			e.markEntityDone("barcodes", isBackfill, true)
			return stats, nil
		}
		batch, err := r.ReadBarcodes(ctx, lim, afterKey, since)
		if err != nil {
			return stats, err
		}
		if len(batch.Records) == 0 {
			e.markEntityDone("barcodes", isBackfill, false)
			return stats, nil
		}
		res, err := c.SendBatch(ctx, "barcodes", batch.Records)
		if err != nil {
			return stats, err
		}
		stats.Sent += res.Received
		stats.Created += res.Created
		stats.Updated += res.Updated
		stats.Rejected += len(res.Rejected)
		e.recordBatchProgress("barcodes", res, batch.LastKey, batch.MaxMod, isBackfill)
		afterKey = batch.LastKey
		if len(batch.Records) < lim {
			e.markEntityDone("barcodes", isBackfill, false)
			return stats, nil
		}
	}
}

func (e *Engine) syncSalesPrices(ctx context.Context, r *IVendReader, c *StockSlipClient, cfg Config, maxRecs int) (EntityStats, error) {
	var stats EntityStats
	if cfg.SalesPriceListKey == "" {
		// Handled via InvProduct.BasePrice inside syncProducts
		return stats, nil
	}
	afterKey, since, isBackfill := e.entityQueryParams("sales_prices")
	for {
		lim := batchLimit(cfg.BatchSize, maxRecs, stats.Sent)
		if lim == 0 {
			e.markEntityDone("sales_prices", isBackfill, true)
			return stats, nil
		}
		batch, err := r.ReadPriceListMatrix(ctx, cfg.SalesPriceListKey, "sales", lim, afterKey, since)
		if err != nil {
			return stats, err
		}
		if len(batch.Records) == 0 {
			e.markEntityDone("sales_prices", isBackfill, false)
			return stats, nil
		}
		res, err := c.SendBatch(ctx, "prices", batch.Records)
		if err != nil {
			return stats, err
		}
		stats.Sent += res.Received
		stats.Created += res.Created
		stats.Updated += res.Updated
		stats.Rejected += len(res.Rejected)
		e.recordBatchProgress("sales_prices", res, batch.LastKey, batch.MaxMod, isBackfill)
		afterKey = batch.LastKey
		if len(batch.Records) < lim {
			e.markEntityDone("sales_prices", isBackfill, false)
			return stats, nil
		}
	}
}

func (e *Engine) syncCostPrices(ctx context.Context, r *IVendReader, c *StockSlipClient, cfg Config, maxRecs int) (EntityStats, error) {
	var stats EntityStats
	afterKey, since, isBackfill := e.entityQueryParams("cost_prices")
	for {
		lim := batchLimit(cfg.BatchSize, maxRecs, stats.Sent)
		if lim == 0 {
			e.markEntityDone("cost_prices", isBackfill, true)
			return stats, nil
		}
		var batch PriceBatch
		var err error
		if cfg.CostPriceListKey != "" {
			batch, err = r.ReadPriceListMatrix(ctx, cfg.CostPriceListKey, "cost", lim, afterKey, since)
		} else {
			batch, err = r.ReadLatestProductCosts(ctx, lim, afterKey, since)
		}
		if err != nil {
			return stats, err
		}
		if len(batch.Records) == 0 {
			e.markEntityDone("cost_prices", isBackfill, false)
			return stats, nil
		}
		res, err := c.SendBatch(ctx, "prices", batch.Records)
		if err != nil {
			return stats, err
		}
		stats.Sent += res.Received
		stats.Created += res.Created
		stats.Updated += res.Updated
		stats.Rejected += len(res.Rejected)
		e.recordBatchProgress("cost_prices", res, batch.LastKey, batch.MaxMod, isBackfill)
		afterKey = batch.LastKey
		if len(batch.Records) < lim {
			e.markEntityDone("cost_prices", isBackfill, false)
			return stats, nil
		}
	}
}

func (e *Engine) syncStock(ctx context.Context, r *IVendReader, c *StockSlipClient, cfg Config, whKeys []string, maxRecs int) (EntityStats, error) {
	var stats EntityStats
	afterKey, since, isBackfill := e.entityQueryParams("stock")
	skipZero := isBackfill // skip 0-stock rows on initial backfill; send all changes (including drops to 0) on incremental sync
	for {
		lim := batchLimit(cfg.BatchSize, maxRecs, stats.Sent)
		if lim == 0 {
			e.markEntityDone("stock", isBackfill, true)
			return stats, nil
		}
		batch, err := r.ReadStock(ctx, lim, afterKey, since, whKeys, cfg.UseAvailableStock, skipZero)
		if err != nil {
			return stats, err
		}
		if len(batch.Records) == 0 {
			e.markEntityDone("stock", isBackfill, false)
			return stats, nil
		}
		res, err := c.SendBatch(ctx, "stock", batch.Records)
		if err != nil {
			return stats, err
		}
		stats.Sent += res.Received
		stats.Created += res.Created
		stats.Updated += res.Updated
		stats.Rejected += len(res.Rejected)
		e.recordBatchProgress("stock", res, batch.LastKey, batch.MaxMod, isBackfill)
		afterKey = batch.LastKey
		if len(batch.Records) < lim {
			e.markEntityDone("stock", isBackfill, false)
			return stats, nil
		}
	}
}
