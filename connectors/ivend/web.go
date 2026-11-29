package main

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// WebUI serves a loopback-only local setup & monitoring page (127.0.0.1:8787).
// It never exposes SQL credentials to StockSlip or the public internet.
type WebUI struct {
	cfgPath string
	state   *SyncState
	engine  *Engine
}

func NewWebUI(cfgPath string, state *SyncState, engine *Engine) *WebUI {
	return &WebUI{cfgPath: cfgPath, state: state, engine: engine}
}

func (u *WebUI) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", u.handleIndex)
	mux.HandleFunc("GET /status", u.handleStatus)
	mux.HandleFunc("POST /save", u.handleSave)
	mux.HandleFunc("POST /check", u.handleCheck)
	mux.HandleFunc("POST /sync", u.handleSyncNow)
	return mux
}

func (u *WebUI) handleStatus(w http.ResponseWriter, r *http.Request) {
	lastAt := "Never"
	if !u.state.LastSyncAt.IsZero() {
		lastAt = u.state.LastSyncAt.Format("2006-01-02 15:04:05 UTC")
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"progress":     u.engine.Progress(),
		"last_sync_at": lastAt,
		"last_status":  u.state.LastSyncStatus,
		"entities":     u.state.Snapshot(),
	})
}

type uiPageData struct {
	Config      Config
	State       map[string]EntityState
	Entities    []string
	Running     bool
	LastSyncAt  string
	LastStatus  string
	PriceLists  []IVendPriceList
	Warehouses  []IVendWarehouseInfo
	SelectedWHs map[string]bool
	Flash       string
	Error       string
}

func (u *WebUI) handleIndex(w http.ResponseWriter, r *http.Request) {
	cfg, _ := LoadConfig(u.cfgPath)
	selWH := map[string]bool{}
	for _, k := range cfg.WarehouseKeys {
		selWH[k] = true
	}

	var priceLists []IVendPriceList
	var warehouses []IVendWarehouseInfo
	if cfg.SQLHost != "" && cfg.SQLDatabase != "" && cfg.SQLUser != "" {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		if reader, err := OpenIVend(ctx, cfg); err == nil {
			priceLists, _ = reader.ListPriceLists(ctx)
			warehouses, _ = reader.ListActiveWarehouses(ctx)
			reader.Close()
		}
		cancel()
	}

	lastAt := "Never"
	if !u.state.LastSyncAt.IsZero() {
		lastAt = u.state.LastSyncAt.Format("2006-01-02 15:04:05 UTC")
	}

	data := uiPageData{
		Config:      cfg,
		State:       u.state.Snapshot(),
		Entities:    []string{"warehouses", "suppliers", "products", "barcodes", "sales_prices", "cost_prices", "stock"},
		Running:     u.engine.IsRunning(),
		LastSyncAt:  lastAt,
		LastStatus:  u.state.LastSyncStatus,
		PriceLists:  priceLists,
		Warehouses:  warehouses,
		SelectedWHs: selWH,
		Flash:       r.URL.Query().Get("flash"),
		Error:       r.URL.Query().Get("error"),
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := setupPageTmpl.Execute(w, data); err != nil {
		log.Printf("ui render error: %v", err)
	}
}

func (u *WebUI) handleSave(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	cfg, _ := LoadConfig(u.cfgPath)

	cfg.StockSlipURL = strings.TrimSpace(r.FormValue("stockslip_url"))
	if tok := strings.TrimSpace(r.FormValue("connector_token")); tok != "" {
		cfg.ConnectorToken = tok
	}
	cfg.SQLHost = strings.TrimSpace(r.FormValue("sql_host"))
	if p, err := strconv.Atoi(strings.TrimSpace(r.FormValue("sql_port"))); err == nil && p > 0 {
		cfg.SQLPort = p
	}
	cfg.SQLDatabase = strings.TrimSpace(r.FormValue("sql_database"))
	cfg.SQLUser = strings.TrimSpace(r.FormValue("sql_user"))
	if pw := r.FormValue("sql_password"); pw != "" {
		cfg.SQLPassword = pw
	}
	cfg.SQLEncrypt = strings.TrimSpace(r.FormValue("sql_encrypt"))
	cfg.SalesPriceListKey = strings.TrimSpace(r.FormValue("sales_price_list_key"))
	cfg.CostPriceListKey = strings.TrimSpace(r.FormValue("cost_price_list_key"))
	cfg.UseAvailableStock = r.FormValue("use_available_stock") == "1"
	cfg.WarehouseKeys = r.Form["warehouse_keys"]

	if v, err := strconv.Atoi(strings.TrimSpace(r.FormValue("stock_interval_minutes"))); err == nil && v > 0 {
		cfg.StockIntervalMinutes = v
	}
	if v, err := strconv.Atoi(strings.TrimSpace(r.FormValue("master_data_interval_minutes"))); err == nil && v > 0 {
		cfg.MasterDataIntervalMinutes = v
	}

	if err := SaveConfig(u.cfgPath, cfg); err != nil {
		http.Redirect(w, r, "/?error="+url.QueryEscape("Save failed: "+err.Error()), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/?flash="+url.QueryEscape("Configuration saved."), http.StatusSeeOther)
}

func (u *WebUI) handleCheck(w http.ResponseWriter, r *http.Request) {
	cfg, _ := LoadConfig(u.cfgPath)
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	client := NewStockSlipClient(cfg.StockSlipURL, cfg.ConnectorToken)
	hb, err := client.Heartbeat(ctx)
	if err != nil {
		http.Redirect(w, r, "/?error="+url.QueryEscape("StockSlip check failed: "+err.Error()), http.StatusSeeOther)
		return
	}
	reader, err := OpenIVend(ctx, cfg)
	if err != nil {
		http.Redirect(w, r, "/?error="+url.QueryEscape("iVend SQL check failed: "+err.Error()), http.StatusSeeOther)
		return
	}
	defer reader.Close()

	info, err := reader.Check(ctx)
	if err != nil {
		http.Redirect(w, r, "/?error="+url.QueryEscape("iVend version check failed: "+err.Error()), http.StatusSeeOther)
		return
	}

	msg := fmt.Sprintf("Connected! StockSlip /%s (%s) <-> iVend %s (%d products, %d warehouses, %d vendors, %d price lists)",
		hb.Workspace.Slug, hb.Workspace.Currency, info.DBVersion, info.Products, info.Warehouses, info.Vendors, info.PriceLists)
	http.Redirect(w, r, "/?flash="+url.QueryEscape(msg), http.StatusSeeOther)
}

func (u *WebUI) handleSyncNow(w http.ResponseWriter, r *http.Request) {
	cfg, _ := LoadConfig(u.cfgPath)
	full := r.FormValue("full") == "1"
	stockOnly := r.FormValue("stock_only") == "1"

	if u.engine.IsRunning() {
		http.Redirect(w, r, "/?error="+url.QueryEscape("A sync is already running."), http.StatusSeeOther)
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		if _, err := u.engine.Run(ctx, cfg, SyncOptions{FullResync: full, StockOnly: stockOnly}); err != nil {
			log.Printf("[ui-sync] failed: %v", err)
		}
	}()
	label := "Incremental sync started in background."
	if full {
		label = "Full resync started in background."
	} else if stockOnly {
		label = "Stock & price sync started in background."
	}
	http.Redirect(w, r, "/?flash="+url.QueryEscape(label), http.StatusSeeOther)
}

var setupPageTmpl = template.Must(template.New("setup").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<title>StockSlip — iVend 6.6 Connector Setup</title>
<style>
  body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif; background:#f8fafc; color:#0f172a; margin:0; padding:24px; }
  .wrap { max-width:920px; margin:0 auto; }
  .card { background:#fff; border:1px solid #e2e8f0; border-radius:10px; padding:20px; margin-bottom:16px; }
  h1 { margin:0 0 4px; font-size:22px; letter-spacing:-0.02em; }
  h2 { margin:0 0 12px; font-size:16px; }
  .muted { color:#64748b; font-size:13px; }
  .grid { display:grid; grid-template-columns:repeat(auto-fit,minmax(240px,1fr)); gap:12px; }
  label { display:block; font-size:12px; font-weight:600; margin-bottom:4px; color:#334155; }
  input[type=text], input[type=password], input[type=number], select { width:100%; box-sizing:border-box; padding:8px 10px; border:1px solid #cbd5e1; border-radius:6px; font-size:13px; }
  .btn { display:inline-block; padding:8px 14px; border-radius:6px; border:1px solid #cbd5e1; background:#fff; color:#0f172a; font-size:13px; font-weight:600; cursor:pointer; }
  .btn-primary { background:#2563eb; border-color:#2563eb; color:#fff; }
  .alert { padding:10px 14px; border-radius:8px; margin-bottom:14px; font-size:13px; }
  .alert-ok { background:#f0fdf4; border:1px solid #86efac; color:#166534; }
  .alert-err { background:#fef2f2; border:1px solid #fca5a5; color:#991b1b; }
  table { width:100%; border-collapse:collapse; font-size:13px; }
  th, td { text-align:left; padding:8px 10px; border-bottom:1px solid #e2e8f0; }
  th { font-size:11px; text-transform:uppercase; color:#64748b; }
  .mono { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; }
  .badge { display:inline-block; padding:2px 8px; border-radius:99px; font-size:11px; font-weight:600; background:#e2e8f0; color:#334155; }
  .badge-ok { background:#dcfce7; color:#166534; }
</style>
</head>
<body>
<div class="wrap">
  <div style="display:flex; justify-content:space-between; align-items:center; margin-bottom:16px;">
    <div>
      <h1>StockSlip &mdash; iVend Retail 6.6 Connector</h1>
      <div class="muted">Local setup page (loopback only) &middot; Batch size {{.Config.BatchSize}} &middot; Last sync: <span id="last-sync-at">{{.LastSyncAt}}</span> <span id="last-sync-status">{{if .LastStatus}}({{.LastStatus}}){{end}}</span></div>
    </div>
    <span id="sync-badge" class="badge badge-ok" {{if not .Running}}style="display:none;"{{end}}>Syncing...</span>
  </div>

  <div id="live-progress-card" class="card" style="border-color:#2563eb; background:#eff6ff;{{if not .Running}} display:none;{{end}}">
    <div style="display:flex; justify-content:space-between; align-items:center; margin-bottom:8px;">
      <strong id="progress-label" style="color:#1e40af; font-size:14px;">Syncing...</strong>
      <span id="progress-numbers" class="mono" style="font-size:12px; color:#1e40af;"></span>
    </div>
    <div style="height:10px; background:#dbeafe; border-radius:99px; overflow:hidden;">
      <div id="progress-bar" style="height:100%; width:5%; background:#2563eb; transition:width 0.3s ease;"></div>
    </div>
  </div>

  {{if .Flash}}<div class="alert alert-ok">{{.Flash}}</div>{{end}}
  {{if .Error}}<div class="alert alert-err">{{.Error}}</div>{{end}}

  <form method="post" action="/save" class="card">
    <h2>1. StockSlip Connection</h2>
    <div class="grid">
      <div>
        <label>StockSlip URL</label>
        <input type="text" name="stockslip_url" value="{{.Config.StockSlipURL}}" placeholder="https://stockslip.app" required />
      </div>
      <div>
        <label>Connector Token (ssc_...)</label>
        <input type="password" name="connector_token" placeholder="{{if .Config.ConnectorToken}}(saved — leave blank to keep){{else}}ssc_...{{end}}" />
      </div>
    </div>

    <h2 style="margin-top:20px;">2. iVend 6.6 SQL Server (Read-Only)</h2>
    <div class="grid">
      <div>
        <label>SQL Host</label>
        <input type="text" name="sql_host" value="{{.Config.SQLHost}}" placeholder="localhost or devserver" required />
      </div>
      <div>
        <label>Port</label>
        <input type="number" name="sql_port" value="{{.Config.SQLPort}}" />
      </div>
      <div>
        <label>Database Name</label>
        <input type="text" name="sql_database" value="{{.Config.SQLDatabase}}" placeholder="CXSRetail_66" required />
      </div>
      <div>
        <label>SQL Read-Only User</label>
        <input type="text" name="sql_user" value="{{.Config.SQLUser}}" placeholder="stockslip_ro" required />
      </div>
      <div>
        <label>SQL Password</label>
        <input type="password" name="sql_password" placeholder="{{if .Config.SQLPassword}}(saved — leave blank to keep){{else}}Password{{end}}" />
      </div>
      <div>
        <label>TLS Encrypt</label>
        <select name="sql_encrypt">
          <option value="disable" {{if eq .Config.SQLEncrypt "disable"}}selected{{end}}>disable (LAN)</option>
          <option value="false" {{if eq .Config.SQLEncrypt "false"}}selected{{end}}>false (self-signed)</option>
          <option value="true" {{if eq .Config.SQLEncrypt "true"}}selected{{end}}>true (strict TLS)</option>
        </select>
      </div>
    </div>

    <h2 style="margin-top:20px;">3. Price Lists, Stock &amp; Schedule</h2>
    <div class="grid">
      <div>
        <label>Sales Price List</label>
        <select name="sales_price_list_key">
          <option value="">(Fallback: InvProduct.BasePrice)</option>
          {{range .PriceLists}}
          <option value="{{.Key}}" {{if eq $.Config.SalesPriceListKey .Key}}selected{{end}}>{{.ID}} — {{.Name}}</option>
          {{end}}
        </select>
      </div>
      <div>
        <label>Cost Price List</label>
        <select name="cost_price_list_key">
          <option value="">(Default: Latest InvProductCost)</option>
          {{range .PriceLists}}
          <option value="{{.Key}}" {{if eq $.Config.CostPriceListKey .Key}}selected{{end}}>{{.ID}} — {{.Name}}</option>
          {{end}}
        </select>
      </div>
      <div>
        <label>Stock &amp; Price Poll (min)</label>
        <input type="number" name="stock_interval_minutes" value="{{.Config.StockIntervalMinutes}}" min="1" />
      </div>
      <div>
        <label>Master Data Poll (min)</label>
        <input type="number" name="master_data_interval_minutes" value="{{.Config.MasterDataIntervalMinutes}}" min="5" />
      </div>
    </div>

    {{if .Warehouses}}
    <div style="margin-top:14px;">
      <label>Warehouses to Sync (leave all unchecked to sync all active warehouses)</label>
      <div style="display:flex; flex-wrap:wrap; gap:12px; padding:8px 10px; background:#f8fafc; border:1px solid #e2e8f0; border-radius:6px;">
        {{range .Warehouses}}
        <label style="display:inline-flex; align-items:center; gap:6px; margin:0; font-weight:500;">
          <input type="checkbox" name="warehouse_keys" value="{{.Key}}" {{if index $.SelectedWHs .Key}}checked{{end}} />
          <span class="mono">{{.ID}}</span> {{.Name}}
        </label>
        {{end}}
      </div>
    </div>
    {{end}}

    <div style="margin-top:16px; display:flex; gap:8px; flex-wrap:wrap;">
      <button type="submit" class="btn btn-primary">Save Settings</button>
    </div>
  </form>

  <div class="card" style="display:flex; gap:10px; flex-wrap:wrap; align-items:center;">
    <form method="post" action="/check" style="margin:0;"><button type="submit" class="btn">Check Connections</button></form>
    <form method="post" action="/sync" style="margin:0;"><button type="submit" class="btn btn-primary">Sync Now (Incremental)</button></form>
    <form method="post" action="/sync" style="margin:0;"><input type="hidden" name="stock_only" value="1" /><button type="submit" class="btn">Sync Stock &amp; Prices Only</button></form>
    <form method="post" action="/sync" style="margin:0;" onsubmit="return confirm('Reset watermarks and run a full resync?');"><input type="hidden" name="full" value="1" /><button type="submit" class="btn">Full Resync</button></form>
  </div>

  <div class="card">
    <h2>Sync State (Independent Watermarks)</h2>
    <table>
      <thead>
        <tr>
          <th>Entity</th>
          <th>Backfill</th>
          <th>Watermark (Modified)</th>
          <th>Sent / Created / Updated / Rejected</th>
          <th>Last Error</th>
        </tr>
      </thead>
      <tbody>
        {{range $name := .Entities}}
        {{$es := index $.State $name}}
        <tr id="row-{{$name}}">
          <td class="mono">{{$name}}</td>
          <td data-col="backfill">{{if $es.BackfillDone}}<span class="badge badge-ok">Done</span>{{else}}<span class="badge">Pending</span>{{end}}</td>
          <td data-col="watermark" class="mono">{{if not $es.Watermark.IsZero}}{{$es.Watermark.Format "2006-01-02 15:04:05"}}{{else}}&mdash;{{end}}</td>
          <td data-col="counts" class="mono">{{$es.TotalSent}} / {{$es.TotalCreated}} / {{$es.TotalUpdated}} / {{$es.TotalReject}}</td>
          <td data-col="error" style="color:#991b1b; font-size:12px;">{{if $es.LastError}}{{$es.LastError}}{{else if $es.SampleRejection}}Sample reject: {{$es.SampleRejection}}{{end}}</td>
        </tr>
        {{end}}
      </tbody>
    </table>
  </div>
</div>
<script>
(function () {
  var entities = ["warehouses", "suppliers", "products", "barcodes", "sales_prices", "cost_prices", "stock"];
  async function poll() {
    try {
      var res = await fetch('/status', { cache: 'no-store' });
      if (!res.ok) return;
      var d = await res.json();
      var p = d.progress || {};
      var badge = document.getElementById('sync-badge');
      var card = document.getElementById('live-progress-card');
      var label = document.getElementById('progress-label');
      var nums = document.getElementById('progress-numbers');
      var bar = document.getElementById('progress-bar');

      document.getElementById('last-sync-at').textContent = d.last_sync_at || 'Never';
      document.getElementById('last-sync-status').textContent = d.last_status ? '(' + d.last_status + ')' : '';

      if (p.running) {
        badge.style.display = 'inline-block';
        card.style.display = 'block';
        var stepTxt = p.step_total > 0 ? ('Step ' + p.step_index + '/' + p.step_total + ': ' + p.step) : (p.message || 'Syncing...');
        label.textContent = stepTxt;
        if (p.target_in_step > 0) {
          var pct = Math.min(100, Math.round((p.sent_in_step / p.target_in_step) * 100));
          nums.textContent = p.sent_in_step.toLocaleString() + ' / ' + p.target_in_step.toLocaleString() + ' (' + pct + '%)';
          bar.style.width = Math.max(4, pct) + '%';
        } else {
          nums.textContent = p.sent_in_step.toLocaleString() + ' records sent';
          bar.style.width = p.step_total > 0 ? Math.max(8, Math.round((p.step_index / p.step_total) * 100)) + '%' : '20%';
        }
      } else {
        badge.style.display = 'none';
        card.style.display = 'none';
      }

      var entMap = d.entities || {};
      entities.forEach(function (name) {
        var row = document.getElementById('row-' + name);
        if (!row) return;
        var es = entMap[name] || {};
        row.querySelector('[data-col="backfill"]').innerHTML = es.backfill_done
          ? '<span class="badge badge-ok">Done</span>'
          : '<span class="badge">Pending</span>';
        row.querySelector('[data-col="watermark"]').textContent = es.watermark && !es.watermark.startsWith('0001-')
          ? es.watermark.replace('T', ' ').slice(0, 19)
          : '—';
        row.querySelector('[data-col="counts"]').textContent =
          (es.total_sent || 0) + ' / ' + (es.total_created || 0) + ' / ' + (es.total_updated || 0) + ' / ' + (es.total_rejected || 0);
        row.querySelector('[data-col="error"]').textContent = es.last_error
          ? es.last_error
          : (es.sample_rejection ? 'Sample reject: ' + es.sample_rejection : '');
      });
    } catch (e) {}
  }
  poll();
  setInterval(poll, 1500);
})();
</script>
</body>
</html>`))
