// StockSlip PWA IndexedDB Offline Store & Sync Engine
// Stores permission-filtered product catalog locally for instant offline Price Check
// and queues Purchase Order, Goods In, and Stock Take scans with UUID idempotency keys.
(() => {
  const DB_NAME = 'stockslip_pwa_v1';
  const DB_VERSION = 3;

  let dbPromise = null;
  let syncing = false;
  let ctx = {
    accountId: 0,
    userId: 0,
    slug: '',
    currency: 'USD',
    isAdmin: false,
    activeWarehouseId: 0,
    activeWarehouseName: ''
  };

  function readBootstrapContext() {
    const b = document.body;
    if (!b) return;
    ctx.accountId = parseInt(b.dataset.pwaAccountId || '0', 10) || 0;
    ctx.userId = parseInt(b.dataset.pwaUserId || '0', 10) || 0;
    ctx.slug = b.dataset.pwaSlug || '';
    ctx.currency = b.dataset.pwaCurrency || 'USD';
    ctx.isAdmin = b.dataset.pwaIsAdmin === 'true';
    ctx.activeWarehouseId = parseInt(b.dataset.pwaWarehouseId || '0', 10) || 0;
    ctx.activeWarehouseName = b.dataset.pwaWarehouseName || '';
  }

  function openDB() {
    if (dbPromise) return dbPromise;
    if (!('indexedDB' in window)) {
      return Promise.reject(new Error('IndexedDB not supported'));
    }
    dbPromise = new Promise((resolve, reject) => {
      const req = indexedDB.open(DB_NAME, DB_VERSION);
      req.onupgradeneeded = (event) => {
        const db = event.target.result;
        if (!db.objectStoreNames.contains('products')) {
          const prod = db.createObjectStore('products', { keyPath: 'key' });
          prod.createIndex('by_account', 'account_id', { unique: false });
          prod.createIndex('by_barcode', ['account_id', 'barcode_lc'], { unique: false });
          prod.createIndex('by_sku', ['account_id', 'sku_lc'], { unique: false });
          prod.createIndex('by_name', ['account_id', 'name_lc'], { unique: false });
        } else {
          const prod = event.target.transaction.objectStore('products');
          if (!prod.indexNames.contains('by_name')) {
            prod.createIndex('by_name', ['account_id', 'name_lc'], { unique: false });
          }
        }
        // Additional barcodes: one index entry per "<account>|<barcode>".
        const products = event.target.transaction.objectStore('products');
        if (!products.indexNames.contains('by_alt_barcode')) {
          products.createIndex('by_alt_barcode', 'alt_keys', { unique: false, multiEntry: true });
        }
        if (!db.objectStoreNames.contains('sync_queue')) {
          const q = db.createObjectStore('sync_queue', { keyPath: 'idempotency_key' });
          q.createIndex('by_account', 'account_id', { unique: false });
          q.createIndex('by_status', ['account_id', 'status'], { unique: false });
        }
        if (!db.objectStoreNames.contains('sync_meta')) {
          db.createObjectStore('sync_meta', { keyPath: 'key' });
        }
      };
      req.onsuccess = () => resolve(req.result);
      req.onerror = () => reject(req.error || new Error('Failed to open IndexedDB'));
    });
    return dbPromise;
  }

  function txDone(tx) {
    return new Promise((resolve, reject) => {
      tx.oncomplete = () => resolve();
      tx.onerror = () => reject(tx.error || new Error('Transaction error'));
      tx.onabort = () => reject(tx.error || new Error('Transaction aborted'));
    });
  }

  function reqVal(req) {
    return new Promise((resolve, reject) => {
      req.onsuccess = () => resolve(req.result);
      req.onerror = () => reject(req.error);
    });
  }

  function generateUUID() {
    if (window.crypto && typeof window.crypto.randomUUID === 'function') {
      return window.crypto.randomUUID();
    }
    return 'sp-' + Date.now().toString(36) + '-' + Math.random().toString(36).slice(2, 12);
  }

  function escapeHTML(str) {
    return String(str == null ? '' : str)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  function formatMoney(currency, val) {
    const num = Number(val || 0).toFixed(2);
    const cur = (currency || 'USD').toUpperCase();
    const syms = { USD: '$', EUR: '€', GBP: '£', JPY: '¥' };
    return (syms[cur] || (cur + ' ')) + num;
  }

  // Wipes cached data. The sync_queue is preserved by default so unsynced scans are
  // never destroyed; pass {includeQueue: true} only for an explicit full reset.
  async function clearAllStores(opts) {
    const includeQueue = !!(opts && opts.includeQueue);
    const db = await openDB();
    const names = includeQueue ? ['products', 'sync_queue', 'sync_meta'] : ['products', 'sync_meta'];
    const tx = db.transaction(names, 'readwrite');
    names.forEach((n) => tx.objectStore(n).clear());
    await txDone(tx);
  }

  // Enforce multi-tenant / user-switch hygiene: wipe cached data if a different user logs in.
  async function ensureSessionHygiene() {
    if (!ctx.userId || !ctx.accountId) return;
    const db = await openDB();
    const tx = db.transaction('sync_meta', 'readonly');
    const prev = await reqVal(tx.objectStore('sync_meta').get('session'));
    if (prev && prev.user_id && prev.user_id !== ctx.userId) {
      // Different user on this device: drop cached catalog, but KEEP unsynced scans
      // (they are tagged with user_id and only replayed by their owner).
      await clearAllStores();
    }
    const wtx = db.transaction('sync_meta', 'readwrite');
    wtx.objectStore('sync_meta').put({
      key: 'session',
      user_id: ctx.userId,
      account_id: ctx.accountId,
      slug: ctx.slug,
      updated_at: new Date().toISOString()
    });
    await txDone(wtx);
  }

  async function getCatalogMeta() {
    const db = await openDB();
    const tx = db.transaction('sync_meta', 'readonly');
    return reqVal(tx.objectStore('sync_meta').get('catalog:' + ctx.accountId));
  }

  async function countProductsForAccount() {
    const db = await openDB();
    const tx = db.transaction('products', 'readonly');
    const idx = tx.objectStore('products').index('by_account');
    return reqVal(idx.count(ctx.accountId));
  }

  async function getQueuedEvents(statusFilter) {
    const db = await openDB();
    const tx = db.transaction('sync_queue', 'readonly');
    const store = tx.objectStore('sync_queue');
    let list;
    if (statusFilter) {
      list = await reqVal(store.index('by_status').getAll([ctx.accountId, statusFilter]));
    } else {
      list = await reqVal(store.index('by_account').getAll(ctx.accountId));
    }
    // Only the signed-in user's events (legacy records without user_id belong to the current user).
    list = (list || []).filter((e) => !e.user_id || !ctx.userId || e.user_id === ctx.userId);
    return list.sort((a, b) => (a.created_at || '').localeCompare(b.created_at || ''));
  }

  async function getAllQueueRaw() {
    const db = await openDB();
    const tx = db.transaction('sync_queue', 'readonly');
    return (await reqVal(tx.objectStore('sync_queue').index('by_account').getAll(ctx.accountId))) || [];
  }

  function ensureWarnEl() {
    let el = document.getElementById('pwa-sync-warn');
    if (el || !document.body) return el;
    const main = document.querySelector('.pwa-container');
    if (!main) return null;
    el = document.createElement('div');
    el.id = 'pwa-sync-warn';
    el.className = 'alert alert-warning pwa-sync-warn';
    el.hidden = true;
    el.style.cursor = 'pointer';
    el.addEventListener('click', () => { window.showSyncIssues(); });
    main.prepend(el);
    return el;
  }

  // ---- Failed-scan review panel (Retry / Discard; nothing is ever auto-deleted) ----
  async function retryEvent(key) {
    const db = await openDB();
    const tx = db.transaction('sync_queue', 'readwrite');
    const store = tx.objectStore('sync_queue');
    const rec = await reqVal(store.get(key));
    if (rec) { rec.status = 'pending'; delete rec.error; store.put(rec); }
    await txDone(tx);
  }

  async function discardEvent(key) {
    const db = await openDB();
    const tx = db.transaction('sync_queue', 'readwrite');
    tx.objectStore('sync_queue').delete(key);
    await txDone(tx);
  }

  async function renderSyncIssues() {
    let overlay = document.getElementById('pwa-sync-issues');
    const errs = (await getQueuedEvents('error'));
    if (errs.length === 0) {
      if (overlay) overlay.remove();
      await updateSyncUI();
      return;
    }
    if (!overlay) {
      overlay = document.createElement('div');
      overlay.id = 'pwa-sync-issues';
      overlay.style.cssText = 'position:fixed;inset:0;z-index:1000;background:rgba(0,0,0,.7);display:flex;align-items:flex-end;justify-content:center;';
      document.body.appendChild(overlay);
    }
    const rows = errs.map((e) => {
      const what = e.type === 'count_scan' ? 'Count #' + e.count_id : (e.doc_type || 'doc') + ' #' + e.doc_id;
      return '<div style="border-bottom:1px solid #334155;padding:10px 0;">' +
        '<div><strong>' + escapeHTML(e.code) + '</strong> × ' + escapeHTML(e.qty) + ' · ' + escapeHTML(what) + '</div>' +
        '<div style="color:#f87171;font-size:13px;">' + escapeHTML(e.error || 'Sync failed') + '</div>' +
        '<div style="margin-top:6px;display:flex;gap:8px;">' +
        '<button type="button" class="pwa-btn pwa-btn-primary" data-act="retry" data-key="' + escapeHTML(e.idempotency_key) + '">Retry</button>' +
        '<button type="button" class="pwa-btn pwa-btn-ghost" data-act="discard" data-key="' + escapeHTML(e.idempotency_key) + '">Discard</button>' +
        '</div></div>';
    }).join('');
    overlay.innerHTML = '<div style="background:#0f172a;color:#fff;width:100%;max-width:560px;max-height:80vh;overflow:auto;padding:16px;border-radius:16px 16px 0 0;">' +
      '<div style="display:flex;justify-content:space-between;align-items:center;"><h3 style="margin:0;">Scans that failed to sync (' + errs.length + ')</h3>' +
      '<button type="button" class="pwa-btn pwa-btn-ghost" data-act="close">Close</button></div>' +
      '<p style="font-size:13px;color:#94a3b8;">These scans are still saved on this device. Retry after fixing the cause, or discard if no longer needed.</p>' +
      rows +
      '<div style="margin-top:12px;"><button type="button" class="pwa-btn pwa-btn-primary" data-act="retry-all">Retry all</button></div></div>';
    overlay.onclick = async (ev) => {
      const t = ev.target.closest ? ev.target.closest('[data-act]') : null;
      if (!t) { if (ev.target === overlay) overlay.remove(); return; }
      const act = t.dataset.act;
      if (act === 'close') { overlay.remove(); return; }
      if (act === 'retry') { await retryEvent(t.dataset.key); }
      else if (act === 'discard') {
        if (!window.confirm('Discard this scan? It will be permanently deleted from this device.')) return;
        await discardEvent(t.dataset.key);
      } else if (act === 'retry-all') {
        for (const e of await getQueuedEvents('error')) await retryEvent(e.idempotency_key);
      }
      await renderSyncIssues();
      if (act !== 'discard') syncNow(false);
    };
    await updateSyncUI();
  }

  window.showSyncIssues = () => { renderSyncIssues().catch(() => {}); };

  async function updateSyncUI(overrideState) {
    const pill = document.getElementById('pwa-sync-btn');
    const label = document.getElementById('pwa-sync-label');
    const badge = document.getElementById('pwa-sync-badge');
    const dot = document.getElementById('pwa-conn-dot');
    const metaText = document.getElementById('pwa-sync-meta');

    let pendingCount = 0;
    let errorCount = 0;
    let foreignCount = 0;
    try {
      const rawAll = await getAllQueueRaw();
      foreignCount = rawAll.filter((e) => e.user_id && ctx.userId && e.user_id !== ctx.userId).length;
      const all = await getQueuedEvents();
      for (const item of all) {
        if (item.status === 'pending' || item.status === 'syncing') pendingCount++;
        else if (item.status === 'error') errorCount++;
      }
    } catch (_) {}

    const online = navigator.onLine;
    if (dot) {
      dot.classList.toggle('is-offline', !online);
      dot.classList.toggle('is-syncing', syncing);
    }

    if (pill) {
      pill.classList.toggle('is-offline', !online);
      pill.classList.toggle('is-syncing', syncing);
      pill.classList.toggle('has-pending', pendingCount > 0 || errorCount > 0);
    }

    if (label) {
      if (overrideState) {
        label.textContent = overrideState;
      } else if (syncing) {
        label.textContent = 'Syncing';
      } else if (!online) {
        label.textContent = 'Offline';
      } else if (pendingCount > 0) {
        label.textContent = 'Sync';
      } else {
        label.textContent = 'Synced';
      }
    }

    if (badge) {
      const total = pendingCount + errorCount;
      if (total > 0) {
        badge.textContent = String(total);
        badge.hidden = false;
      } else {
        badge.hidden = true;
      }
    }

    const warnEl = ensureWarnEl();
    if (warnEl) {
      const msgs = [];
      if (errorCount > 0) msgs.push(errorCount + ' scan(s) failed to sync — tap to review');
      if (foreignCount > 0) msgs.push(foreignCount + ' unsynced scan(s) belong to another user on this device — sign in as that user to sync them');
      if (!online && pendingCount > 0) msgs.push(pendingCount + ' scan(s) saved offline, will sync when online');
      warnEl.textContent = msgs.join(' · ');
      warnEl.hidden = msgs.length === 0;
      warnEl.classList.toggle('has-errors', errorCount > 0);
    }

    if (metaText) {
      try {
        const meta = await getCatalogMeta();
        if (meta && typeof meta.product_count === 'number') {
          metaText.textContent = online
            ? ('Offline DB: ' + meta.product_count + ' SKUs')
            : ('Offline mode · ' + meta.product_count + ' SKUs cached');
        }
      } catch (_) {}
    }
  }

  async function syncCatalog(forceFull) {
    if (!ctx.slug || !ctx.accountId || !navigator.onLine) return false;
    const prevMeta = await getCatalogMeta();
    const needsSchemaResync = !prevMeta || prevMeta.schema_version !== DB_VERSION;
    const since = (!forceFull && !needsSchemaResync && prevMeta && prevMeta.last_synced_at) ? prevMeta.last_synced_at : '';
    const url = '/a/' + encodeURIComponent(ctx.slug) + '/pwa/api/catalog' +
      (since ? ('?since=' + encodeURIComponent(since)) : '');

    const res = await fetch(url, { credentials: 'same-origin', cache: 'no-store' });
    if (!res.ok) return false;
    const data = await res.json();

    const db = await openDB();
    const tx = db.transaction(['products', 'sync_meta'], 'readwrite');
    const prodStore = tx.objectStore('products');

    if (data.full_sync) {
      // Remove stale records for this account before inserting fresh snapshot
      const idx = prodStore.index('by_account');
      const keys = await reqVal(idx.getAllKeys(ctx.accountId));
      for (const k of keys) prodStore.delete(k);
    }

    for (const p of (data.products || [])) {
      prodStore.put({
        key: ctx.accountId + ':' + p.id,
        account_id: ctx.accountId,
        id: p.id,
        product_id: p.product_id || '',
        sku_lc: (p.product_id || '').trim().toLowerCase(),
        barcode: p.barcode || '',
        barcode_lc: (p.barcode || '').trim().toLowerCase(),
        name: p.name || '',
        name_lc: (p.name || '').trim().toLowerCase(),
        category: p.category || '',
        size: p.size || '',
        color: p.color || '',
        unit: p.unit || 'pcs',
        cost_price: p.cost_price,
        sell_price: p.sell_price,
        stock_qty: p.stock_qty,
        min_stock: p.min_stock || 0,
        warehouse_stocks: p.warehouse_stocks || {},
        alt_keys: (p.barcodes || []).map((b) => ctx.accountId + '|' + (b.barcode || '').trim().toLowerCase()),
        updated_at: p.updated_at || ''
      });
    }
    await txDone(tx);

    const totalCount = await countProductsForAccount();
    const mtx = db.transaction('sync_meta', 'readwrite');
    mtx.objectStore('sync_meta').put({
      key: 'catalog:' + ctx.accountId,
      account_id: ctx.accountId,
      schema_version: DB_VERSION,
      last_synced_at: data.synced_at || new Date().toISOString(),
      product_count: totalCount,
      currency: data.currency || ctx.currency,
      is_admin: !!data.is_admin,
      perms: data.perms || {},
      warehouses: data.warehouses || []
    });
    await txDone(mtx);
    return true;
  }

  // Quantities allow three decimals, matching the server. Anything else is 1.
  function scanQty(raw) {
    const n = Math.round(Number(String(raw || '1').replace(',', '.')) * 1000) / 1000;
    return Number.isFinite(n) && n > 0 ? n : 1;
  }

  async function lookupProductOffline(code) {
    const clean = (code || '').trim().toLowerCase();
    if (!clean || !ctx.accountId) return null;
    const db = await openDB();
    const tx = db.transaction('products', 'readonly');
    const store = tx.objectStore('products');
    let prod = await reqVal(store.index('by_barcode').get([ctx.accountId, clean]));
    if (!prod) {
      prod = await reqVal(store.index('by_sku').get([ctx.accountId, clean]));
    }
    if (!prod) {
      prod = await reqVal(store.index('by_alt_barcode').get(ctx.accountId + '|' + clean));
    }
    return prod || null;
  }

  async function lookupVariantsOffline(name) {
    const clean = (name || '').trim().toLowerCase();
    if (!clean || !ctx.accountId) return [];
    const db = await openDB();
    const tx = db.transaction('products', 'readonly');
    const store = tx.objectStore('products');
    const list = (await reqVal(store.index('by_name').getAll([ctx.accountId, clean]))) || [];
    return list.sort((a, b) => {
      const c = (a.color || '').toLowerCase().localeCompare((b.color || '').toLowerCase());
      if (c !== 0) return c;
      const s = (a.size || '').toLowerCase().localeCompare((b.size || '').toLowerCase());
      if (s !== 0) return s;
      return (a.product_id || '').localeCompare(b.product_id || '');
    });
  }

  function getWhStockFromCached(prod, whId) {
    if (!prod || !prod.warehouse_stocks || !whId) return 0;
    if (prod.warehouse_stocks[String(whId)] != null) return Number(prod.warehouse_stocks[String(whId)]);
    if (prod.warehouse_stocks[whId] != null) return Number(prod.warehouse_stocks[whId]);
    return 0;
  }

  async function renderOfflinePriceCheck(code, warehouseId) {
    const target = document.getElementById('price-result');
    if (!target) return;

    const prod = await lookupProductOffline(code);
    const meta = (await getCatalogMeta()) || {};
    const perms = meta.perms || {
      show_sales_price: true,
      show_cost_price: true,
      show_warehouse_stock: true
    };
    const currency = meta.currency || ctx.currency;
    const isAdmin = typeof meta.is_admin === 'boolean' ? meta.is_admin : ctx.isAdmin;

    let whId = parseInt(warehouseId || '0', 10) || ctx.activeWarehouseId;
    let whName = ctx.activeWarehouseName;
    if (Array.isArray(meta.warehouses) && whId) {
      const found = meta.warehouses.find((w) => Number(w.id) === whId);
      if (found) whName = found.name;
    }

    if (!prod) {
      target.innerHTML =
        '<div class="pwa-card" style="border-color:rgba(248,113,113,0.45); text-align:center;">' +
        '<div style="color:#f87171; font-weight:700; font-size:16px;">Product Not Found (Offline Cache)</div>' +
        '<div class="mono" style="color:#94a3b8; margin-top:4px;">Scanned: ' + escapeHTML(code) + '</div>' +
        '</div>';
      return;
    }

    const whStock = getWhStockFromCached(prod, whId);

    let stockHTML = '';
    if (perms.show_warehouse_stock) {
      const badgeClass = whStock <= (prod.min_stock || 0) ? 'badge-low' : 'badge-ok';
      const stockLabel = whName ? (escapeHTML(whName) + ': ' + whStock) : ('Stock: ' + (prod.stock_qty != null ? prod.stock_qty : whStock));
      stockHTML =
        '<div style="text-align:right;">' +
        '<span class="badge ' + badgeClass + '">' + stockLabel + '</span>' +
        (whName && isAdmin && prod.stock_qty != null
          ? '<div style="font-size:11px; color:#94a3b8; margin-top:4px;">Total All WH: ' + escapeHTML(prod.stock_qty) + '</div>'
          : '') +
        '</div>';
    }

    let variantChipsHTML = '';
    if (prod.color || prod.size) {
      variantChipsHTML = '<div class="pwa-variant-chips">' +
        (prod.color ? '<span class="pwa-variant-chip">Color: <strong>' + escapeHTML(prod.color) + '</strong></span>' : '') +
        (prod.size ? '<span class="pwa-variant-chip">Size: <strong>' + escapeHTML(prod.size) + '</strong></span>' : '') +
        '</div>';
    }

    let pricesHTML = '';
    if (perms.show_sales_price || perms.show_cost_price) {
      pricesHTML = '<div style="display:flex; justify-content:space-between; align-items:flex-end; gap:12px; margin-top:14px; padding-top:14px; border-top:1px solid #334155;">';
      if (perms.show_sales_price && prod.sell_price != null) {
        pricesHTML +=
          '<div>' +
          '<div style="font-size:11px; font-weight:600; text-transform:uppercase; letter-spacing:0.04em; color:#94a3b8;">Sales Price <span class="mono">(sales)</span></div>' +
          '<div class="pwa-price-big">' + escapeHTML(formatMoney(currency, prod.sell_price)) + '</div>' +
          '</div>';
      }
      if (perms.show_cost_price && prod.cost_price != null) {
        pricesHTML +=
          '<div style="' + (perms.show_sales_price ? 'text-align:right;' : '') + '">' +
          '<div style="font-size:11px; font-weight:600; text-transform:uppercase; letter-spacing:0.04em; color:#94a3b8;">Cost Price <span class="mono">(cost)</span></div>' +
          '<div class="pwa-price-cost">' + escapeHTML(formatMoney(currency, prod.cost_price)) + '</div>' +
          '</div>';
      }
      pricesHTML += '</div>';
    }

    let variantsHTML = '';
    const variants = await lookupVariantsOffline(prod.name);
    if (variants.length > 1) {
      const items = variants.map((v) => {
        const vStock = getWhStockFromCached(v, whId);
        const isCurrent = v.id === prod.id;
        const isOOS = perms.show_warehouse_stock && vStock <= 0;
        const label = (v.color && v.size)
          ? (escapeHTML(v.color) + ' &middot; ' + escapeHTML(v.size))
          : (v.color ? escapeHTML(v.color) : (v.size ? ('Size ' + escapeHTML(v.size)) : escapeHTML(v.product_id)));
        let metaHTML = '';
        if (perms.show_warehouse_stock) {
          const sCls = vStock <= 0 ? 'is-zero' : (vStock <= (v.min_stock || 0) ? 'is-low' : 'is-ok');
          const sTxt = vStock <= 0 ? 'Out' : (vStock + ' in stock');
          metaHTML += '<span class="pwa-variant-stock ' + sCls + '">' + sTxt + '</span>';
        }
        if (perms.show_sales_price && v.sell_price != null) {
          metaHTML += '<span class="mono pwa-variant-price">' + escapeHTML(formatMoney(currency, v.sell_price)) + '</span>';
        }
        return '<button type="button" class="pwa-variant-btn' + (isCurrent ? ' is-current' : '') + (isOOS ? ' is-oos' : '') + '"' +
          ' data-variant-code="' + escapeHTML(v.product_id) + '"' +
          ' data-variant-wh="' + escapeHTML(whId) + '">' +
          '<span class="pwa-variant-label">' + label + '</span>' +
          '<span class="pwa-variant-meta">' + metaHTML + '</span>' +
          '</button>';
      }).join('');
      variantsHTML =
        '<div class="pwa-variants-box">' +
        '<div class="pwa-variants-title">Other Sizes &amp; Colors (' + variants.length + ')</div>' +
        '<div class="pwa-variants-grid">' + items + '</div>' +
        '</div>';
    }

    target.innerHTML =
      '<div class="pwa-card pwa-price-card">' +
      '<div style="display:flex; justify-content:space-between; align-items:flex-start; gap:10px;">' +
      '<div style="min-width:0; flex:1;">' +
      '<div class="mono" style="color:#38bdf8; font-size:12px;">' + escapeHTML(prod.product_id) + ' &middot; ' + escapeHTML(prod.barcode) + ' <span class="pwa-offline-chip">Offline Cache</span></div>' +
      '<h3 style="margin:4px 0 4px; font-size:19px; line-height:1.25; color:#fff; word-break:break-word;">' + escapeHTML(prod.name) + '</h3>' +
      '<div style="font-size:12px; color:#94a3b8;">' + escapeHTML(prod.category) + ' &middot; Unit: ' + escapeHTML(prod.unit) + '</div>' +
      variantChipsHTML +
      '</div>' +
      stockHTML +
      '</div>' +
      pricesHTML +
      variantsHTML +
      '</div>';
  }

  async function enqueueScanEvent(ev, targetSelector) {
    const db = await openDB();
    const record = {
      idempotency_key: generateUUID(),
      account_id: ctx.accountId,
      user_id: ctx.userId,
      type: ev.type,
      doc_type: ev.doc_type || '',
      doc_id: ev.doc_id || 0,
      count_id: ev.count_id || 0,
      code: ev.code,
      qty: ev.qty || 1,
      status: 'pending',
      created_at: new Date().toISOString()
    };
    const tx = db.transaction('sync_queue', 'readwrite');
    tx.objectStore('sync_queue').put(record);
    await txDone(tx);

    const cached = await lookupProductOffline(ev.code);
    const displayName = cached ? (cached.name + ' (' + cached.product_id + ')') : ev.code;

    if (targetSelector) {
      const container = document.querySelector(targetSelector);
      if (container) {
        const prevBanner = container.querySelector('.pwa-offline-queue-banner');
        if (prevBanner) prevBanner.remove();
        const banner = document.createElement('div');
        banner.className = 'alert alert-warning pwa-offline-queue-banner';
        banner.textContent = 'Queued offline (+' + record.qty + '): ' + displayName + ' — will sync automatically when online.';
        container.prepend(banner);
      }
    }

    await updateSyncUI();
    return record;
  }

  function refreshActiveTabIfNeeded() {
    const activeTab = document.querySelector('.pwa-tab.active');
    if (!activeTab || !window.htmx || !ctx.slug) return;
    const tab = activeTab.dataset.tab;
    if (tab === 'po') {
      window.htmx.ajax('GET', '/a/' + ctx.slug + '/pwa/doc/purchase_order', { target: '#pane-po', swap: 'innerHTML' });
    } else if (tab === 'gi') {
      window.htmx.ajax('GET', '/a/' + ctx.slug + '/pwa/doc/goods_in', { target: '#pane-gi', swap: 'innerHTML' });
    } else if (tab === 'count') {
      window.htmx.ajax('GET', '/a/' + ctx.slug + '/pwa/count', { target: '#pane-count', swap: 'innerHTML' });
    }
  }

  async function flushSyncQueue() {
    if (!ctx.slug || !ctx.accountId || !navigator.onLine) return 0;
    const pending = await getQueuedEvents('pending');
    if (pending.length === 0) return 0;

    const payload = {
      events: pending.map((e) => ({
        idempotency_key: e.idempotency_key,
        type: e.type,
        doc_type: e.doc_type,
        doc_id: e.doc_id,
        count_id: e.count_id,
        code: e.code,
        qty: e.qty
      }))
    };

    const res = await fetch('/a/' + encodeURIComponent(ctx.slug) + '/pwa/api/sync', {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload)
    });
    if (!res.ok) return 0;
    const data = await res.json();

    const db = await openDB();
    const tx = db.transaction('sync_queue', 'readwrite');
    const store = tx.objectStore('sync_queue');
    let syncedCount = 0;

    for (const r of (data.results || [])) {
      if (r.status === 'synced' || r.status === 'duplicate') {
        store.delete(r.idempotency_key);
        if (r.status === 'synced') syncedCount++;
      } else {
        const existing = pending.find((p) => p.idempotency_key === r.idempotency_key);
        if (existing) {
          existing.status = 'error';
          existing.error = r.error || 'Sync failed';
          store.put(existing);
        }
      }
    }
    await txDone(tx);
    return syncedCount;
  }

  async function syncNow(forceFull) {
    if (syncing || !navigator.onLine) {
      await updateSyncUI();
      return;
    }
    syncing = true;
    await updateSyncUI('Syncing');
    try {
      const syncedScans = await flushSyncQueue();
      await syncCatalog(!!forceFull);
      if (syncedScans > 0) {
        refreshActiveTabIfNeeded();
      }
    } catch (_) {
      // Network unreachable even though navigator.onLine was true
    } finally {
      syncing = false;
      await updateSyncUI();
    }
  }

  function parseScanForm(form) {
    if (!form) return null;
    const action = form.getAttribute('hx-post') || form.getAttribute('action') || '';
    const codeInput = form.querySelector('input[name="code"]');
    const code = codeInput ? codeInput.value.trim() : '';
    if (!code) return null;

    if (action.endsWith('/pwa/price-check')) {
      const whEl = form.querySelector('[name="warehouse_id"]');
      return { kind: 'price_check', code, warehouseId: whEl ? whEl.value : '' };
    }

    const docMatch = action.match(/\/pwa\/doc\/(purchase_order|goods_in)\/(\d+)\/scan$/);
    if (docMatch) {
      const qtyInput = form.querySelector('input[name="qty"]');
      const qty = qtyInput ? scanQty(qtyInput.value) : 1;
      return {
        kind: 'doc_scan',
        docType: docMatch[1],
        docId: parseInt(docMatch[2], 10),
        code,
        qty,
        target: form.getAttribute('hx-target') || ('#doc-lines-' + docMatch[1])
      };
    }

    const cntMatch = action.match(/\/pwa\/count\/(\d+)\/scan$/);
    if (cntMatch) {
      const qtyInput = form.querySelector('input[name="qty"]');
      const qty = qtyInput ? scanQty(qtyInput.value) : 1;
      return {
        kind: 'count_scan',
        countId: parseInt(cntMatch[1], 10),
        code,
        qty,
        target: form.getAttribute('hx-target') || '#count-lines-box'
      };
    }

    return null;
  }

  async function handleOfflineForm(parsed, form) {
    if (!parsed) return false;
    if (parsed.kind === 'price_check') {
      await renderOfflinePriceCheck(parsed.code, parsed.warehouseId);
    } else if (parsed.kind === 'doc_scan') {
      await enqueueScanEvent({
        type: 'doc_scan',
        doc_type: parsed.docType,
        doc_id: parsed.docId,
        code: parsed.code,
        qty: parsed.qty
      }, parsed.target);
    } else if (parsed.kind === 'count_scan') {
      await enqueueScanEvent({
        type: 'count_scan',
        count_id: parsed.countId,
        code: parsed.code,
        qty: parsed.qty
      }, parsed.target);
    } else {
      return false;
    }

    const codeInput = form.querySelector('input[name="code"]');
    if (codeInput) {
      codeInput.value = '';
      if (!window.isCameraOpen || !window.isCameraOpen()) codeInput.focus();
    }
    return true;
  }

  function setupOfflineInterceptors() {
    // 1. Short-circuit immediately when browser reports offline
    document.addEventListener('submit', (e) => {
      if (navigator.onLine) return;
      const form = e.target;
      const parsed = parseScanForm(form);
      if (!parsed) return;
      e.preventDefault();
      e.stopImmediatePropagation();
      handleOfflineForm(parsed, form).catch(() => {});
    }, true);

    // 2. Fallback when navigator.onLine is true but request fails (dead warehouse Wi-Fi)
    document.body.addEventListener('htmx:sendError', (e) => {
      const elt = e.detail && e.detail.elt;
      if (elt && elt.dataset && elt.dataset.variantCode) {
        renderOfflinePriceCheck(elt.dataset.variantCode, elt.dataset.variantWh || '').catch(() => {});
        return;
      }
      const form = elt && elt.tagName === 'FORM' ? elt : (elt && elt.closest ? elt.closest('form') : null);
      const parsed = parseScanForm(form);
      if (!parsed) return;
      handleOfflineForm(parsed, form).catch(() => {});
    });

    // 3. Variant quick-switch button click when offline (or rendered from offline cache)
    document.addEventListener('click', (e) => {
      const btn = e.target && e.target.closest ? e.target.closest('[data-variant-code]') : null;
      if (!btn) return;
      if (!navigator.onLine || !btn.hasAttribute('hx-post')) {
        e.preventDefault();
        e.stopImmediatePropagation();
        renderOfflinePriceCheck(btn.dataset.variantCode, btn.dataset.variantWh || '').catch(() => {});
      }
    }, true);
  }

  async function init() {
    readBootstrapContext();
    if (!ctx.accountId || !ctx.slug) return;

    if (navigator.storage && typeof navigator.storage.persist === 'function') {
      navigator.storage.persist().catch(() => {});
    }

    try {
      await ensureSessionHygiene();
    } catch (_) {}

    setupOfflineInterceptors();
    await updateSyncUI();

    window.addEventListener('online', () => { syncNow(false); });
    window.addEventListener('offline', () => { updateSyncUI(); });
    document.addEventListener('visibilitychange', () => {
      if (!document.hidden && navigator.onLine) {
        syncNow(false);
      }
    });

    // Periodic safety-net sync while the app is open (flushes queue, pulls catalog deltas)
    setInterval(() => { if (navigator.onLine && !document.hidden) syncNow(false); }, 60000);

    if (navigator.onLine) {
      syncNow(false);
    }
  }

  window.triggerPWASync = () => {
    getQueuedEvents('error').then((errs) => {
      if (errs.length > 0) window.showSyncIssues();
      syncNow(false);
    }).catch(() => syncNow(false));
  };
  window.StockSlipDB = {
    syncNow,
    syncCatalog,
    lookupProductOffline,
    getQueuedEvents,
    clearAll: clearAllStores
  };

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }
})();
