package handlers

import (
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"inventory-saas/internal/auth"
	"inventory-saas/internal/connectors"
	"inventory-saas/internal/models"
)

// connectorTypeCustom is for a program that is not in the public catalog.
const connectorTypeCustom = "custom"

type connectorType struct {
	Value    string
	Label    string
	Disabled bool
}

func connectorTypes() []connectorType {
	var out []connectorType
	for _, c := range connectors.Catalog {
		if c.Slug != "rest-api" {
			label := c.Name
			disabled := c.Status == connectors.ComingSoon
			if disabled {
				label += " — Coming soon"
			}
			out = append(out, connectorType{Value: c.Slug, Label: label, Disabled: disabled})
		}
	}
	return append(out, connectorType{Value: connectorTypeCustom, Label: "Custom connector"})
}

// connectorTypeLabels maps a stored type to the name shown to users.
func connectorTypeLabels() map[string]string {
	labels := map[string]string{}
	for _, t := range connectorTypes() {
		labels[t.Value] = t.Label
	}
	return labels
}

func (s *Server) registerConnectorPanelRoutes(mux *http.ServeMux, reqAdmin func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /a/{slug}/panel/connectors", reqAdmin(s.handlePanelConnectors))
	mux.HandleFunc("POST /a/{slug}/panel/connectors", reqAdmin(s.handlePanelConnectorCreate))
	mux.HandleFunc("POST /a/{slug}/panel/connectors/{id}/token", reqAdmin(s.handlePanelConnectorToken))
	mux.HandleFunc("POST /a/{slug}/panel/connectors/{id}/delete", reqAdmin(s.handlePanelConnectorDelete))
}

// renderConnectors shows the page. newToken is displayed this once only.
func (s *Server) renderConnectors(w http.ResponseWriter, r *http.Request, newToken, errMsg string) {
	acc := auth.CurrentAccount(r.Context())
	list, err := s.Store.ListConnectors(r.Context(), acc.ID)
	if err != nil {
		log.Printf("list connectors: %v", err)
		errMsg = "Failed to load connectors."
	}
	baseURL, _ := docsBaseURL(r)
	data := s.panelData(r, "Connector", "connectors", map[string]any{
		"Connectors": list,
		"Types":      connectorTypes(),
		"TypeLabels": connectorTypeLabels(),
		"NewToken":   newToken,
		"BaseURL":    baseURL,
	})
	data.Error = errMsg
	if errMsg == "" {
		data.Flash = r.URL.Query().Get("flash")
	}
	if newToken != "" {
		w.Header().Set("Cache-Control", "no-store")
	}
	s.renderPage(w, "panel.html", "panel/connectors.html", data)
}

func (s *Server) handlePanelConnectors(w http.ResponseWriter, r *http.Request) {
	s.renderConnectors(w, r, "", "")
}

func newConnectorToken() (string, error) {
	t, err := randomHexToken(32)
	return connectorTokenPrefix + t, err
}

func (s *Server) handlePanelConnectorCreate(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	name := strings.TrimSpace(r.FormValue("name"))
	kind := r.FormValue("type")
	if name == "" || len(name) > 100 || !slices.ContainsFunc(connectorTypes(), func(t connectorType) bool { return t.Value == kind && !t.Disabled }) {
		s.renderConnectors(w, r, "", "Enter a name (up to 100 characters) and choose a type.")
		return
	}
	token, err := newConnectorToken()
	var created *models.Connector
	if err == nil {
		created, err = s.Store.CreateConnector(r.Context(), acc.ID, kind, name, sha256Hex(token))
	}
	if err != nil {
		log.Printf("create connector: %v", err)
		s.renderConnectors(w, r, "", "Failed to create the connector.")
		return
	}
	if created == nil {
		s.renderConnectors(w, r, "", "This workspace already has a connector. Disconnect it before connecting another.")
		return
	}
	s.renderConnectors(w, r, token, "")
}

func (s *Server) handlePanelConnectorToken(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	token, err := newConnectorToken()
	var found bool
	if err == nil {
		found, err = s.Store.RotateConnectorToken(r.Context(), acc.ID, parseInt64(r.PathValue("id")), sha256Hex(token))
	}
	if err != nil || !found {
		s.renderConnectors(w, r, "", "Failed to replace the token.")
		return
	}
	s.renderConnectors(w, r, token, "")
}

func (s *Server) handlePanelConnectorDelete(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	base := "/a/" + acc.Slug + "/panel/connectors"
	if err := s.Store.DeleteConnector(r.Context(), acc.ID, parseInt64(r.PathValue("id"))); err != nil {
		log.Printf("delete connector: %v", err)
		s.renderConnectors(w, r, "", "Failed to disconnect.")
		return
	}
	http.Redirect(w, r, base+"?flash="+url.QueryEscape("Connector disconnected"), http.StatusSeeOther)
}
