package handlers

import (
	"net/http"
	"slices"
	"strings"

	"inventory-saas/internal/auth"
	"inventory-saas/internal/connectors"
)

func (s *Server) registerConnectorRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /connectors", s.handleConnectorList)
	mux.HandleFunc("GET /connectors/{slug}", s.handleConnectorDetail)
	mux.HandleFunc("GET /docs/connectors", s.handleConnectorDocs)
}

func (s *Server) handleConnectorList(w http.ResponseWriter, r *http.Request) {
	s.renderPage(w, "base.html", "connectors/list.html", PageData{
		Title: "Connectors · StockSlip",
		User:  auth.CurrentUser(r.Context()),
		Data:  map[string]any{"Connectors": connectors.Catalog},
	})
}

func (s *Server) handleConnectorDetail(w http.ResponseWriter, r *http.Request) {
	c, ok := connectors.Find(r.PathValue("slug"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	baseURL, _ := docsBaseURL(r)
	c.Steps = slices.Clone(c.Steps) // never modify the shared catalog
	for i := range c.Steps {
		c.Steps[i].Code = strings.ReplaceAll(c.Steps[i].Code, "{base}", baseURL)
	}
	s.renderPage(w, "base.html", "connectors/detail.html", PageData{
		Title: c.Name + " connector · StockSlip",
		User:  auth.CurrentUser(r.Context()),
		Data:  map[string]any{"Connector": c},
	})
}

func (s *Server) handleConnectorDocs(w http.ResponseWriter, r *http.Request) {
	baseURL, _ := docsBaseURL(r)
	s.renderPage(w, "base.html", "docs/connectors.html", PageData{
		Title: "Build a Connector · StockSlip",
		User:  auth.CurrentUser(r.Context()),
		Data:  map[string]any{"BaseURL": baseURL},
	})
}
