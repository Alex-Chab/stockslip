package models

import "time"

// Connector is an external system integration registered in a workspace.
type Connector struct {
	ID         int64
	AccountID  int64
	Type       string
	Name       string
	Version    string
	LastSeenAt *time.Time
	CreatedAt  time.Time
	// Linked counts the records this connector has sent, by entity type.
	Linked map[string]int
}

// The records a connector sends. Optional fields are pointers: absent keeps the
// current value, present replaces it.

type ConnectorWarehouse struct {
	ExternalID string  `json:"external_id"`
	Code       string  `json:"code"`
	Name       string  `json:"name"`
	Address    *string `json:"address"`
}

type ConnectorSupplier struct {
	ExternalID string  `json:"external_id"`
	Code       string  `json:"code"`
	Name       string  `json:"name"`
	Email      *string `json:"email"`
	Phone      *string `json:"phone"`
	Address    *string `json:"address"`
}

type ConnectorProduct struct {
	ExternalID string  `json:"external_id"`
	SKU        string  `json:"sku"`
	Name       string  `json:"name"`
	Barcode    *string `json:"barcode"`
	Category   *string `json:"category"`
	Size       *string `json:"size"`
	Color      *string `json:"color"`
	Unit       *string `json:"unit"`
	MinStock   *Qty    `json:"min_stock"`
}

type ConnectorBarcode struct {
	ProductExternalID string `json:"product_external_id"`
	Barcode           string `json:"barcode"`
	Unit              string `json:"unit"`
	QtyPer            *Qty   `json:"qty_per"`
}

type ConnectorPrice struct {
	ProductExternalID string   `json:"product_external_id"`
	PriceType         string   `json:"price_type"`
	Amount            *float64 `json:"amount"`
}

type ConnectorStock struct {
	ProductExternalID   string `json:"product_external_id"`
	WarehouseExternalID string `json:"warehouse_external_id"`
	Qty                 *Qty   `json:"qty"`
}
