package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"inventory-saas/internal/config"
	"inventory-saas/internal/db"
	"inventory-saas/internal/models"
)

func rawRecords(records ...string) []json.RawMessage {
	out := make([]json.RawMessage, len(records))
	for i, r := range records {
		out[i] = json.RawMessage(r)
	}
	return out
}

func TestConnectorBatchRejectsOnlyBadRecords(t *testing.T) {
	var seen []string
	upsert := func(_ context.Context, _ models.Connector, r models.ConnectorStock) (bool, error) {
		seen = append(seen, r.ProductExternalID)
		if r.ProductExternalID == "unknown" {
			return false, db.RecordError("unknown product")
		}
		return r.ProductExternalID == "new", nil
	}
	res, err := applyConnectorRecords(context.Background(), models.Connector{}, rawRecords(
		`{"product_external_id":"new","qty":1.5}`,
		`{"product_external_id":"old","qty":0}`,
		`{"product_external_id":"unknown","qty":1}`,
		`{"product_external_id":"typo","quantity":1}`,
		`{"product_external_id":"precise","qty":1.23456}`,
	), upsert)
	if err != nil {
		t.Fatal(err)
	}
	if res.Received != 5 || res.Created != 1 || res.Updated != 1 || len(res.Rejected) != 3 {
		t.Fatalf("result = %+v", res)
	}
	for i, want := range []string{"unknown", "typo", "precise"} {
		if res.Rejected[i].Index != i+2 || res.Rejected[i].ExternalID != want {
			t.Errorf("rejection %d = %+v", i, res.Rejected[i])
		}
	}
	// Records that fail to decode never reach the database.
	if strings.Join(seen, ",") != "new,old,unknown" {
		t.Errorf("upserted %v", seen)
	}
}

func TestConnectorBatchStopsOnServerFault(t *testing.T) {
	calls := 0
	_, err := applyConnectorRecords(context.Background(), models.Connector{}, rawRecords(`{}`, `{}`),
		func(context.Context, models.Connector, models.ConnectorStock) (bool, error) {
			calls++
			return false, errors.New("connection lost")
		})
	if err == nil || calls != 1 {
		t.Fatalf("err = %v, calls = %d", err, calls)
	}
}

func TestConnectorAPIRequiresConnectorToken(t *testing.T) {
	mux := http.NewServeMux()
	NewServer(nil, config.Config{}).registerConnectorAPIRoutes(mux)
	for _, auth := range []string{"", "Bearer ss_live_abc", "Bearer ssc_abc"} {
		for _, path := range []string{"heartbeat", "warehouses", "suppliers", "products", "barcodes", "prices", "stock"} {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/connector/"+path, strings.NewReader(`{"records":[{}]}`))
			req.Header.Set("Authorization", auth)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("%s with %q: status %d", path, auth, rec.Code)
			}
		}
	}
}

func TestConnectorBatchLimits(t *testing.T) {
	handler := connectorBatch(func(context.Context, models.Connector, models.ConnectorStock) (bool, error) { return false, nil })
	for body, want := range map[string]int{
		`{"records":[]}`: http.StatusBadRequest,
		`not json`:       http.StatusBadRequest,
		`{"records":[` + strings.TrimSuffix(strings.Repeat(`{},`, 501), ",") + `]}`: http.StatusBadRequest,
		`{"records":[` + strings.TrimSuffix(strings.Repeat(`{},`, 500), ",") + `]}`: http.StatusOK,
	} {
		rec := httptest.NewRecorder()
		handler(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)), models.Connector{})
		if rec.Code != want {
			t.Errorf("body of %d bytes: status %d, want %d", len(body), rec.Code, want)
		}
	}
}

// The connect form is offered only while the workspace has no connector.
func TestConnectorPanelStates(t *testing.T) {
	srv := NewServer(nil, config.Config{})
	one := models.Connector{ID: 7, Name: "Head office", Type: "ivend-retail", Linked: map[string]int{"product": 12}}
	for _, tc := range []struct {
		list                     []models.Connector
		form, warning, connected bool
	}{
		{nil, true, false, false},
		{[]models.Connector{one}, false, false, true},
		{[]models.Connector{one, one}, false, true, true},
	} {
		rec := httptest.NewRecorder()
		srv.renderPage(rec, "panel.html", "panel/connectors.html", PageData{
			User:    &models.User{},
			Account: &models.Account{Slug: "s", Role: models.RoleAdmin},
			Data:    map[string]any{"Connectors": tc.list, "Types": connectorTypes(), "TypeLabels": connectorTypeLabels()},
		})
		body := rec.Body.String()
		if rec.Code != http.StatusOK || !strings.Contains(body, "</html>") {
			t.Fatalf("%d connectors: status %d", len(tc.list), rec.Code)
		}
		if got := strings.Contains(body, `id="connector-name"`); got != tc.form {
			t.Errorf("%d connectors: connect form shown = %v", len(tc.list), got)
		}
		if got := strings.Contains(body, "Disconnect the extra ones"); got != tc.warning {
			t.Errorf("%d connectors: warning shown = %v", len(tc.list), got)
		}
		if got := strings.Contains(body, "iVend Retail 6.6</strong>"); got != tc.connected {
			t.Errorf("%d connectors: connected card shown = %v", len(tc.list), got)
		}
	}
}
