package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// StockSlipClient calls only the StockSlip Connector API (/api/v1/connector/*).
type StockSlipClient struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

func NewStockSlipClient(baseURL, token string) *StockSlipClient {
	return &StockSlipClient{
		BaseURL: strings.TrimRight(baseURL, "/"),
		Token:   strings.TrimSpace(token),
		HTTP:    &http.Client{Timeout: 60 * time.Second},
	}
}

type HeartbeatResponse struct {
	Connector struct {
		ID   int64  `json:"id"`
		Type string `json:"type"`
		Name string `json:"name"`
	} `json:"connector"`
	Workspace struct {
		Slug     string `json:"slug"`
		Name     string `json:"name"`
		Currency string `json:"currency"`
	} `json:"workspace"`
	MaxRecords int `json:"max_records"`
}

type BatchRejection struct {
	Index      int    `json:"index"`
	ExternalID string `json:"external_id,omitempty"`
	Error      string `json:"error"`
}

type BatchResult struct {
	Received int              `json:"received"`
	Created  int              `json:"created"`
	Updated  int              `json:"updated"`
	Rejected []BatchRejection `json:"rejected"`
}

// Wire payload structs matching docs/CONNECTOR_DEVELOPMENT.md (DisallowUnknownFields on server!)

type WarehouseRecord struct {
	ExternalID string  `json:"external_id"`
	Code       string  `json:"code"`
	Name       string  `json:"name"`
	Address    *string `json:"address,omitempty"`
}

type SupplierRecord struct {
	ExternalID string  `json:"external_id"`
	Code       string  `json:"code"`
	Name       string  `json:"name"`
	Email      *string `json:"email,omitempty"`
	Phone      *string `json:"phone,omitempty"`
	Address    *string `json:"address,omitempty"`
}

type ProductRecord struct {
	ExternalID string   `json:"external_id"`
	SKU        string   `json:"sku"`
	Name       string   `json:"name"`
	Barcode    *string  `json:"barcode,omitempty"`
	Category   *string  `json:"category,omitempty"`
	Size       *string  `json:"size,omitempty"`
	Color      *string  `json:"color,omitempty"`
	Unit       *string  `json:"unit,omitempty"`
	MinStock   *float64 `json:"min_stock,omitempty"`
}

type BarcodeRecord struct {
	ProductExternalID string   `json:"product_external_id"`
	Barcode           string   `json:"barcode"`
	Unit              string   `json:"unit,omitempty"`
	QtyPer            *float64 `json:"qty_per,omitempty"`
}

type PriceRecord struct {
	ProductExternalID string   `json:"product_external_id"`
	PriceType         string   `json:"price_type"` // "sales" or "cost"
	Amount            *float64 `json:"amount"`
}

type StockRecord struct {
	ProductExternalID   string   `json:"product_external_id"`
	WarehouseExternalID string   `json:"warehouse_external_id"`
	Qty                 *float64 `json:"qty"`
}

func (c *StockSlipClient) Heartbeat(ctx context.Context) (*HeartbeatResponse, error) {
	body, err := json.Marshal(map[string]string{"version": ConnectorVersion})
	if err != nil {
		return nil, err
	}
	raw, err := c.postWithRetry(ctx, "/api/v1/connector/heartbeat", body)
	if err != nil {
		return nil, err
	}
	var out HeartbeatResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode heartbeat: %w", err)
	}
	return &out, nil
}

func (c *StockSlipClient) SendBatch(ctx context.Context, endpoint string, records any) (*BatchResult, error) {
	body, err := json.Marshal(map[string]any{"records": records})
	if err != nil {
		return nil, err
	}
	raw, err := c.postWithRetry(ctx, "/api/v1/connector/"+endpoint, body)
	if err != nil {
		return nil, err
	}
	var res BatchResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("decode batch response: %w", err)
	}
	return &res, nil
}

func (c *StockSlipClient) postWithRetry(ctx context.Context, path string, body []byte) ([]byte, error) {
	var lastErr error
	backoffs := []time.Duration{0, 1 * time.Second, 3 * time.Second, 7 * time.Second}
	for attempt, delay := range backoffs {
		if delay > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+path, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+c.Token)
		req.Header.Set("Content-Type", "application/json")

		resp, err := c.HTTP.Do(req)
		if err != nil {
			lastErr = fmt.Errorf("attempt %d %s: %w", attempt+1, path, err)
			continue
		}
		respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		resp.Body.Close()
		if readErr != nil {
			lastErr = fmt.Errorf("attempt %d read %s: %w", attempt+1, path, readErr)
			continue
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return respBody, nil
		}
		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
			lastErr = fmt.Errorf("%s returned HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(respBody)))
			continue
		}
		return nil, fmt.Errorf("%s returned HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	return nil, lastErr
}
