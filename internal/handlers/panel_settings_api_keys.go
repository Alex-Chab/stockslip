package handlers

import (
	"bytes"
	"html/template"
	"log"
	"net/http"
	"strings"
	"time"

	"inventory-saas/internal/auth"
	"inventory-saas/internal/models"
)

func (s *Server) registerAPIKeyPanelRoutes(mux *http.ServeMux, reqAdmin func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /a/{slug}/panel/settings/api-keys", reqAdmin(s.handlePanelAPIKeysList))
	mux.HandleFunc("POST /a/{slug}/panel/settings/api-keys", reqAdmin(s.handlePanelAPIKeyCreate))
	mux.HandleFunc("POST /a/{slug}/panel/settings/api-keys/{id}/revoke", reqAdmin(s.handlePanelAPIKeyRevoke))
}

type apiKeysCardData struct {
	Account  *models.Account
	Keys     []models.APIKey
	NewKey   string
	Flash    string
	ErrorMsg string
}

var apiKeysCardTmpl = template.Must(template.New("api_keys_card").Funcs(template.FuncMap{
	"formatDatePtr": func(t *time.Time) string {
		if t == nil {
			return "Never"
		}
		return t.Format("2006-01-02 15:04")
	},
	"formatDate": func(t time.Time) string {
		return t.Format("2006-01-02 15:04")
	},
}).Parse(`
<div id="api-keys-card" class="card" style="margin-top:20px;">
  <div style="display:flex; justify-content:space-between; align-items:flex-start; gap:16px; flex-wrap:wrap; margin-bottom:14px;">
    <div>
      <h3 style="margin:0 0 4px 0;">API Keys &amp; Third-Party Integrations</h3>
      <p class="text-muted" style="font-size:13px; margin:0;">
        Generate Bearer API keys (<code class="mono">ss_live_...</code>) for ERP integrations, automation scripts, or REST API clients.
        <a href="/docs" target="_blank">View API &amp; MCP Docs &rarr;</a>
      </p>
    </div>
  </div>

  {{if .NewKey}}
  <div class="alert alert-success" style="margin-bottom:14px;">
    <div style="font-weight:600; margin-bottom:6px;">API Key Created — Copy It Now</div>
    <div style="font-size:12px; margin-bottom:8px;">For security, this secret key will only be shown once. Store it safely in your integration or secrets manager.</div>
    <div style="display:flex; gap:8px; align-items:center; flex-wrap:wrap;">
      <code id="newly-created-api-key" class="mono" style="background:#0f172a; color:#f8fafc; padding:8px 12px; border-radius:6px; word-break:break-all; flex:1; min-width:220px;">{{.NewKey}}</code>
      <button type="button" class="btn btn-sm btn-secondary" onclick="navigator.clipboard &amp;&amp; navigator.clipboard.writeText(document.getElementById('newly-created-api-key').textContent); this.textContent='Copied!';">Copy Key</button>
    </div>
  </div>
  {{end}}

  {{if .Flash}}
  <div class="alert alert-success" style="margin-bottom:12px;">{{.Flash}}</div>
  {{end}}
  {{if .ErrorMsg}}
  <div class="alert alert-error" style="margin-bottom:12px;">{{.ErrorMsg}}</div>
  {{end}}

  <form hx-post="/a/{{.Account.Slug}}/panel/settings/api-keys"
        hx-target="#api-keys-card"
        hx-swap="outerHTML"
        style="display:flex; gap:10px; align-items:flex-end; flex-wrap:wrap; margin-bottom:18px; padding-bottom:16px; border-bottom:1px solid #e2e8f0;">
    <div class="form-group" style="margin:0; flex:1; min-width:200px;">
      <label>Key Name</label>
      <input type="text" name="name" placeholder="e.g. ERP Sync Worker, Warehouse Automation" required="required" />
    </div>
    <div class="form-group" style="margin:0; min-width:170px;">
      <label>Scopes</label>
      <select name="scopes">
        <option value="read write" selected="selected">Read &amp; Write</option>
        <option value="read">Read Only</option>
      </select>
    </div>
    <button type="submit" class="btn btn-primary">Create API Key</button>
  </form>

  {{if .Keys}}
  <div style="overflow-x:auto;">
    <table class="table">
      <thead>
        <tr>
          <th>Name</th>
          <th>Prefix</th>
          <th>Scopes</th>
          <th>Last Used</th>
          <th>Status</th>
          <th style="text-align:right;">Action</th>
        </tr>
      </thead>
      <tbody>
        {{range .Keys}}
        <tr>
          <td>
            <div style="font-weight:600;">{{.Name}}</div>
            {{if .UserEmail}}<div class="text-muted" style="font-size:12px;">Owner: {{.UserEmail}}</div>{{end}}
          </td>
          <td><code class="mono">{{.KeyPrefix}}&hellip;</code></td>
          <td><span class="badge badge-draft">{{.Scopes}}</span></td>
          <td style="font-size:13px;">{{formatDatePtr .LastUsedAt}}</td>
          <td>
            {{if .RevokedAt}}
            <span class="badge badge-cancelled">Revoked</span>
            {{else}}
            <span class="badge badge-posted">Active</span>
            {{end}}
          </td>
          <td style="text-align:right;">
            {{if not .RevokedAt}}
            <form hx-post="/a/{{$.Account.Slug}}/panel/settings/api-keys/{{.ID}}/revoke"
                  hx-target="#api-keys-card"
                  hx-swap="outerHTML"
                  hx-confirm="Revoke API key '{{.Name}}'? Any client using it will immediately receive 401 Unauthorized."
                  style="margin:0; display:inline;">
              <button type="submit" class="btn btn-sm btn-danger">Revoke</button>
            </form>
            {{else}}
            <span class="text-muted" style="font-size:12px;">{{formatDatePtr .RevokedAt}}</span>
            {{end}}
          </td>
        </tr>
        {{end}}
      </tbody>
    </table>
  </div>
  {{else}}
  <p class="text-muted" style="font-size:13px; margin:0;">No API keys created yet. Create one above to authenticate <code class="mono">/api/v1/*</code> requests.</p>
  {{end}}
</div>
`))

func (s *Server) renderAPIKeysCard(w http.ResponseWriter, data apiKeysCardData) {
	var buf bytes.Buffer
	if err := apiKeysCardTmpl.Execute(&buf, data); err != nil {
		log.Printf("api keys card render error: %v", err)
		http.Error(w, "Render error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = buf.WriteTo(w)
}

func (s *Server) handlePanelAPIKeysList(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	keys, err := s.Store.ListAPIKeys(r.Context(), acc.ID)
	data := apiKeysCardData{
		Account: acc,
		Keys:    keys,
	}
	if err != nil {
		data.ErrorMsg = "Failed to load API keys."
	}
	s.renderAPIKeysCard(w, data)
}

func (s *Server) handlePanelAPIKeyCreate(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	user := auth.CurrentUser(r.Context())
	if err := r.ParseForm(); err != nil {
		keys, _ := s.Store.ListAPIKeys(r.Context(), acc.ID)
		s.renderAPIKeysCard(w, apiKeysCardData{Account: acc, Keys: keys, ErrorMsg: "Invalid form submission."})
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	scopes := strings.TrimSpace(r.FormValue("scopes"))
	if scopes != "read" && scopes != "read write" {
		scopes = "read write"
	}

	_, rawKey, err := s.Store.CreateAPIKey(r.Context(), acc.ID, user.ID, name, scopes)
	keys, _ := s.Store.ListAPIKeys(r.Context(), acc.ID)
	if err != nil {
		s.renderAPIKeysCard(w, apiKeysCardData{Account: acc, Keys: keys, ErrorMsg: err.Error()})
		return
	}
	s.renderAPIKeysCard(w, apiKeysCardData{
		Account: acc,
		Keys:    keys,
		NewKey:  rawKey,
	})
}

func (s *Server) handlePanelAPIKeyRevoke(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	keyID := parseInt64(r.PathValue("id"))
	err := s.Store.RevokeAPIKey(r.Context(), acc.ID, keyID)
	keys, _ := s.Store.ListAPIKeys(r.Context(), acc.ID)
	data := apiKeysCardData{
		Account: acc,
		Keys:    keys,
	}
	if err != nil {
		data.ErrorMsg = "Failed to revoke API key."
	} else {
		data.Flash = "API key revoked."
	}
	s.renderAPIKeysCard(w, data)
}
