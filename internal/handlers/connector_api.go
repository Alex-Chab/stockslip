package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"

	"inventory-saas/internal/db"
	"inventory-saas/internal/models"
)

const (
	connectorTokenPrefix = "ssc_"
	connectorMaxRecords  = 500
	connectorMaxBody     = 4 << 20
)

type connectorHandler func(http.ResponseWriter, *http.Request, models.Connector)

// withConnector authenticates a connector by its own token. API keys and user
// sessions are not accepted here, and connector tokens work nowhere else.
func (s *Server) withConnector(next connectorHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, ok := extractBearerToken(r.Header.Get("Authorization"))
		if !ok || !strings.HasPrefix(token, connectorTokenPrefix) || s.Store == nil {
			writeAPIError(w, http.StatusUnauthorized, "unauthorized: connector token required")
			return
		}
		c, err := s.Store.AuthenticateConnector(r.Context(), sha256Hex(token))
		if err != nil {
			log.Printf("connector auth: %v", err)
			writeAPIError(w, http.StatusInternalServerError, "internal error, retry later")
			return
		}
		if c == nil {
			writeAPIError(w, http.StatusUnauthorized, "unauthorized: unknown connector token")
			return
		}
		next(w, r, *c)
	}
}

func (s *Server) registerConnectorAPIRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/connector/heartbeat", s.withConnector(s.handleConnectorHeartbeat))
	mux.HandleFunc("POST /api/v1/connector/warehouses", s.withConnector(connectorBatch(func(ctx context.Context, c models.Connector, r models.ConnectorWarehouse) (bool, error) {
		return s.Store.UpsertConnectorWarehouse(ctx, c, r)
	})))
	mux.HandleFunc("POST /api/v1/connector/suppliers", s.withConnector(connectorBatch(func(ctx context.Context, c models.Connector, r models.ConnectorSupplier) (bool, error) {
		return s.Store.UpsertConnectorSupplier(ctx, c, r)
	})))
	mux.HandleFunc("POST /api/v1/connector/products", s.withConnector(connectorBatch(func(ctx context.Context, c models.Connector, r models.ConnectorProduct) (bool, error) {
		return s.Store.UpsertConnectorProduct(ctx, c, r)
	})))
	mux.HandleFunc("POST /api/v1/connector/barcodes", s.withConnector(connectorBatch(func(ctx context.Context, c models.Connector, r models.ConnectorBarcode) (bool, error) {
		return s.Store.UpsertConnectorBarcode(ctx, c, r)
	})))
	mux.HandleFunc("POST /api/v1/connector/prices", s.withConnector(connectorBatch(func(ctx context.Context, c models.Connector, r models.ConnectorPrice) (bool, error) {
		return s.Store.UpsertConnectorPrice(ctx, c, r)
	})))
	mux.HandleFunc("POST /api/v1/connector/stock", s.withConnector(connectorBatch(func(ctx context.Context, c models.Connector, r models.ConnectorStock) (bool, error) {
		return s.Store.UpsertConnectorStock(ctx, c, r)
	})))
}

func (s *Server) handleConnectorHeartbeat(w http.ResponseWriter, r *http.Request, c models.Connector) {
	var req struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if v := strings.TrimSpace(req.Version); v != "" && len(v) <= 50 {
		if err := s.Store.SetConnectorVersion(r.Context(), c.ID, v); err != nil {
			log.Printf("connector %d version: %v", c.ID, err)
		}
	}
	acc, err := s.Store.ConnectorWorkspace(r.Context(), c.AccountID)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "internal error, retry later")
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{
		"connector":   map[string]any{"id": c.ID, "type": c.Type, "name": c.Name},
		"workspace":   map[string]any{"slug": acc.Slug, "name": acc.Name, "currency": acc.Currency},
		"max_records": connectorMaxRecords,
	})
}

type connectorRejection struct {
	Index      int    `json:"index"`
	ExternalID string `json:"external_id,omitempty"`
	Error      string `json:"error"`
}

type connectorBatchResult struct {
	Received int                  `json:"received"`
	Created  int                  `json:"created"`
	Updated  int                  `json:"updated"`
	Rejected []connectorRejection `json:"rejected"`
}

// applyConnectorRecords upserts records one at a time, so a bad record never
// blocks the rest. A server fault stops the batch; resending it is harmless.
func applyConnectorRecords[T any](ctx context.Context, c models.Connector, records []json.RawMessage,
	upsert func(context.Context, models.Connector, T) (bool, error)) (connectorBatchResult, error) {
	res := connectorBatchResult{Received: len(records), Rejected: []connectorRejection{}}
	for i, raw := range records {
		var rec T
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields() // a misspelled field must not be ignored
		err := dec.Decode(&rec)
		if err != nil {
			err = db.RecordError(fmt.Sprintf("invalid record: %v", err))
		}
		var created bool
		if err == nil {
			created, err = upsert(ctx, c, rec)
		}
		var bad db.RecordError
		switch {
		case errors.As(err, &bad):
			res.Rejected = append(res.Rejected, connectorRejection{Index: i, ExternalID: recordExternalID(raw), Error: bad.Error()})
		case err != nil:
			return res, fmt.Errorf("record %d: %w", i, err)
		case created:
			res.Created++
		default:
			res.Updated++
		}
	}
	return res, nil
}

// recordExternalID names a rejected record for the sender.
func recordExternalID(raw json.RawMessage) string {
	var id struct {
		ExternalID string `json:"external_id"`
		Product    string `json:"product_external_id"`
	}
	_ = json.Unmarshal(raw, &id)
	if id.ExternalID != "" {
		return id.ExternalID
	}
	return id.Product
}

func connectorBatch[T any](upsert func(context.Context, models.Connector, T) (bool, error)) connectorHandler {
	return func(w http.ResponseWriter, r *http.Request, c models.Connector) {
		var req struct {
			Records []json.RawMessage `json:"records"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, connectorMaxBody)).Decode(&req); err != nil {
			writeAPIError(w, http.StatusBadRequest, `invalid body: send {"records": [...]} of at most 4 MB`)
			return
		}
		if len(req.Records) == 0 || len(req.Records) > connectorMaxRecords {
			writeAPIError(w, http.StatusBadRequest, fmt.Sprintf("send between 1 and %d records", connectorMaxRecords))
			return
		}
		res, err := applyConnectorRecords(r.Context(), c, req.Records, upsert)
		if err != nil {
			log.Printf("connector %d %s: %v", c.ID, r.URL.Path, err)
			writeAPIError(w, http.StatusInternalServerError, "internal error, resend the batch later")
			return
		}
		writeAPIJSON(w, http.StatusOK, res)
	}
}
