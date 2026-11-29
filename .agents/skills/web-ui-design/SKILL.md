---
name: web-ui-design
description: Design system and UI craft guidelines for StockSlip web pages, landing pages, Control Panel, and mobile PWA views. Use when creating or refining HTML templates, CSS, or layout components.
---

# StockSlip Web UI Design Guidelines

## 1. Visual Identity & Color System
StockSlip is an industrial-modern inventory SaaS. Avoid generic purple-gradient "AI template" aesthetics. Use crisp contrast and functional color:

- **Primary Surfaces (Light / Marketing & Control Panel):**
  - Page canvas: `#f8fafc` (`--bg`)
  - Elevated cards: `#ffffff` (`--surface`) with `1px solid #e2e8f0` (`--border`)
  - High-contrast dark bands / topbar / PWA: `#0f172a` (deep slate), `#1e293b` (dark card), `#334155` (dark border)
- **Accents:**
  - Primary action: `#2563eb` (`--primary`), hover `#1d4ed8`
  - Live / stock / price positive: `#16a34a` (`--success`) / `#4ade80` on dark surfaces
  - Scanner reticle / active tab highlight: `#38bdf8`
  - Warnings & low stock: `#d97706` / `#dc2626`

## 2. Context Routing (Marketing vs. App vs. PWA)
- **Landing & Auth (`base.html`, `landing.html`):** Benefit-first copy, strong visual hierarchy (`clamp()` display headings with `-0.03em` tracking), real product visuals/mockups above the fold, clear primary + secondary CTAs, generous vertical breathing room.
- **Control Panel (`panel.html`):** High data clarity, tabular/monospace numbers for SKUs, barcodes, and currency, scannable tables, minimal decorative chrome.
  - Sidebar displays tenant account, currency, user role badge (`Admin` / `Standard User`), and active warehouse scope.
  - Admin-only sections (**Users**, **User Groups**, **Account Settings**) are hidden from Standard Users.
  - Multi-warehouse pages (Dashboard, Products, Documents, Counts) include a compact warehouse scope selector (`?wh=`) in the page header for Admins with multiple warehouses.
  - Prices page uses clear filter tabs (`All Price Types`, `Sales Prices`, `Cost Prices`) and tabular margin alignment.
- **Mobile PWA (`pwa.html`):** Dark-mode battery-friendly chrome, thumb-friendly tap targets (`>= 36px`), compact above-the-fold layout so scanned results stay visible without scrolling.
  - Header meta line shows live connectivity dot (`#22c55e` online, `#f59e0b` offline, `#38bdf8` syncing), active warehouse + currency, and cached offline SKU count (`#pwa-sync-meta`).
  - Header actions include a compact **Sync Status Pill** (`#pwa-sync-btn`) with a numeric pending-queue badge (`#pwa-sync-badge`) that triggers manual sync on tap.
  - Bottom navigation dynamically renders only modules enabled by `ScannerPerms`, auto-activating the first enabled tab.
  - Price Check card conditionally displays **Sales Price (`sales`)**, **Cost Price (`cost`)**, and **linked warehouse stock** according to the user group's rules — both online and from IndexedDB (`Offline Cache` chip).
  - Offline scan queueing displays an amber `.alert-warning` banner inside the active document/count lines container.

## 3. Typography & Layout Rules
- Use `letter-spacing: -0.025em` to `-0.035em` on headings `>= 28px` and `line-height: 1.1` to `1.15`.
- Use `.mono` (`ui-monospace, SFMono-Regular, Menlo, monospace`) for SKUs, barcodes, warehouse codes, document numbers, and credentials.
- Never repeat the same copy across hero and feature cards — every section must add concrete information.
- Prefer inline crisp SVGs (`stroke-width="1.75"`) over emoji for marketing icons.

## 4. Accessibility & Quality Checklist
- Verify WCAG AA contrast (`>= 4.5:1` for body text, `>= 3:1` for large text and controls).
- Ensure visible `:focus-visible` states on all buttons, links, and inputs.
- Test responsive breakpoints at `375px` (iPhone), `768px` (tablet), and `1280px` (desktop) with zero horizontal overflow.
- Keep CSS self-contained in `internal/web/static/css/app.css` and bump `?v=` query strings + Service Worker cache name when static assets change.
