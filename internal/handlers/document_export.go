package handlers

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"inventory-saas/internal/auth"
	"inventory-saas/internal/models"
)

// documentImportCSV builds the two-column file that iVend's receiving screens
// import: item code (or barcode) and quantity, without a header row.
func documentImportCSV(lines []models.DocumentLine, byBarcode bool) ([]byte, error) {
	if len(lines) == 0 {
		return nil, fmt.Errorf("the document has no lines")
	}
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	w.UseCRLF = true // the file is imported by a Windows application
	for _, l := range lines {
		code := l.ProductID
		if byBarcode {
			code = l.Barcode
		}
		if strings.TrimSpace(code) == "" {
			return nil, fmt.Errorf("%q has no code of the requested kind", l.Name)
		}
		if err := w.Write([]string{code, strconv.Itoa(l.Qty)}); err != nil {
			return nil, err
		}
	}
	w.Flush()
	return buf.Bytes(), w.Error()
}

// safeFilenamePart keeps letters, digits, dash and underscore.
func safeFilenamePart(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || r == '_' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			return r
		}
		return '-'
	}, s)
}

// GET /a/{slug}/panel/documents/view/{id}/csv?code=item|barcode
func (s *Server) handleDocumentCSV(w http.ResponseWriter, r *http.Request) {
	acc := auth.CurrentAccount(r.Context())
	doc, err := s.Store.GetDocumentWithLines(r.Context(), acc.ID, parseInt64(r.PathValue("id")))
	if err != nil || doc == nil {
		http.NotFound(w, r)
		return
	}
	if doc.WarehouseID > 0 && !auth.CanAccessWarehouse(r.Context(), doc.WarehouseID) {
		http.Error(w, "Warehouse access denied", http.StatusForbidden)
		return
	}
	if doc.DocType != "goods_in" || doc.Status != "posted" {
		http.Error(w, "Only posted Goods In documents can be downloaded", http.StatusConflict)
		return
	}
	// Line prices are not part of the file, so price permissions do not apply.
	data, err := documentImportCSV(doc.Lines, r.URL.Query().Get("code") == "barcode")
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	warehouse := "WH"
	for _, wh := range auth.AllowedWarehouses(r.Context()) {
		if wh.ID == doc.WarehouseID {
			warehouse = wh.Code
		}
	}
	name := fmt.Sprintf("goods_in_%s_%s.csv", safeFilenamePart(warehouse), safeFilenamePart(doc.DocNumber))
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}
