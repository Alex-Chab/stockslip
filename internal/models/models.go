package models

import "time"

const (
	RoleAdmin    = "admin"
	RoleStandard = "standard"

	PriceTypeSales = "sales"
	PriceTypeCost  = "cost"
)

type User struct {
	ID           int64
	Email        string
	FullName     string
	PasswordHash string
	CreatedAt    time.Time
}

func (u *User) HasPassword() bool {
	return u != nil && u.PasswordHash != ""
}

type SessionInfo struct {
	Token         string
	UserID        int64
	AuthMethod    string
	MFAVerifiedAt *time.Time
	ExpiresAt     time.Time
}

func (s *SessionInfo) IsMFAVerified() bool {
	return s != nil && s.MFAVerifiedAt != nil
}

type UserIdentity struct {
	ID             int64
	UserID         int64
	Provider       string
	ProviderUserID string
	Email          string
	HostedDomain   string
	CreatedAt      time.Time
}

type UserPasskey struct {
	ID              int64
	UserID          int64
	CredentialID    []byte
	PublicKey       []byte
	AttestationType string
	AAGUID          []byte
	SignCount       uint32
	Transports      []string
	BackupEligible  bool
	BackupState     bool
	Name            string
	CreatedAt       time.Time
	LastUsedAt      *time.Time
}

type UserTOTP struct {
	UserID          int64
	SecretEncrypted string
	Enabled         bool
	VerifiedAt      *time.Time
	LastUsedStep    int64
	CreatedAt       time.Time
}

type MFAChallenge struct {
	Token      string
	UserID     int64
	AuthMethod string
	NextURL    string
	ExpiresAt  time.Time
}

type Account struct {
	ID                  int64
	Slug                string
	Name                string
	Currency            string
	Plan                string
	Role                string // "admin" or "standard"
	AllWarehouses       bool   // true for admins with access to all tenant warehouses
	WarehouseID         int64  // single linked warehouse ID for standard users
	UserGroupID         int64  // single linked user group ID for standard users
	AllowGoogleAuth     bool
	GoogleAllowedDomain string
	RequireMFAAdmins    bool
	CreatedAt           time.Time
}

func (a *Account) IsAdmin() bool {
	return a != nil && (a.Role == RoleAdmin || a.Role == "owner")
}

type UserGroup struct {
	ID                 int64
	AccountID          int64
	Name               string
	IsDefault          bool
	CanPriceCheck      bool
	CanPurchaseOrder   bool
	CanGoodsIn         bool
	CanStockTake       bool
	ShowSalesPrice     bool
	ShowCostPrice      bool
	ShowWarehouseStock bool
	UserCount          int
	CreatedAt          time.Time
}

type ScannerPermissions struct {
	GroupName          string
	CanPriceCheck      bool
	CanPurchaseOrder   bool
	CanGoodsIn         bool
	CanStockTake       bool
	ShowSalesPrice     bool
	ShowCostPrice      bool
	ShowWarehouseStock bool
}

func FullScannerPermissions() ScannerPermissions {
	return ScannerPermissions{
		GroupName:          "Admin (Full Access)",
		CanPriceCheck:      true,
		CanPurchaseOrder:   true,
		CanGoodsIn:         true,
		CanStockTake:       true,
		ShowSalesPrice:     true,
		ShowCostPrice:      true,
		ShowWarehouseStock: true,
	}
}

func (p ScannerPermissions) FirstEnabledTab() string {
	if p.CanPriceCheck {
		return "price"
	}
	if p.CanPurchaseOrder {
		return "po"
	}
	if p.CanGoodsIn {
		return "gi"
	}
	if p.CanStockTake {
		return "count"
	}
	return ""
}

func (p ScannerPermissions) HasAnyModule() bool {
	return p.CanPriceCheck || p.CanPurchaseOrder || p.CanGoodsIn || p.CanStockTake
}

type Warehouse struct {
	ID           int64
	AccountID    int64
	Code         string
	Name         string
	Address      string
	IsDefault    bool
	ProductCount int
	TotalStock   Qty
	UserCount    int
	CreatedAt    time.Time
}

type AccountMember struct {
	UserID        int64
	Email         string
	FullName      string
	Role          string // "admin" or "standard"
	AllWarehouses bool
	WarehouseID   int64
	WarehouseName string
	WarehouseIDs  []int64
	Warehouses    []Warehouse
	HasGoogle     bool
	PasskeyCount  int
	TOTPEnabled   bool
	UserGroupID   int64
	UserGroupName string
}

func (m AccountMember) HasWarehouse(whID int64) bool {
	if m.Role == RoleStandard {
		return m.WarehouseID == whID
	}
	if m.AllWarehouses {
		return true
	}
	for _, id := range m.WarehouseIDs {
		if id == whID {
			return true
		}
	}
	return false
}

type ProductPrice struct {
	ID        int64
	AccountID int64
	ProductPK int64
	ProductID string // SKU
	Barcode   string
	Name      string
	Category  string
	Unit      string
	PriceType string // "sales" or "cost"
	Amount    float64
	CostPrice float64
	SellPrice float64
	MarginAmt float64
	MarginPct float64
	UpdatedAt time.Time
}

type Product struct {
	ID             int64
	AccountID      int64
	ProductID      string // SKU / internal product ID
	Barcode        string
	Name           string
	Category       string
	Size           string
	Color          string
	Unit           string
	CostPrice      float64
	SellPrice      float64
	StockQty       Qty // total stock (or active warehouse stock when scoped)
	WarehouseStock Qty // stock in the currently selected warehouse
	MinStock       Qty
	UpdatedAt      time.Time
	CreatedAt      time.Time
	// PackQty and PackUnit are set when the product was found by an additional
	// barcode: one scan of it stands for PackQty units.
	PackQty  Qty
	PackUnit string
}

// ProductBarcode is an additional barcode of a product.
type ProductBarcode struct {
	Barcode string `json:"barcode"`
	Unit    string `json:"unit"`
	QtyPer  Qty    `json:"qty_per"`
}

type Document struct {
	ID            int64
	AccountID     int64
	WarehouseID   int64
	WarehouseName string
	DocType       string // "purchase_order" or "goods_in"
	PriceType     string // "cost" or "sales"
	DocNumber     string
	Status        string // "draft", "submitted", "posted", "cancelled"
	Supplier      string
	Reference     string
	Notes         string
	LineCount     int
	TotalQty      Qty
	TotalAmt      float64
	CreatedAt     time.Time
	UpdatedAt     time.Time
	PostedAt      *time.Time
	Lines         []DocumentLine
}

type DocumentLine struct {
	ID         int64
	DocumentID int64
	ProductPK  int64
	ProductID  string // SKU
	Barcode    string
	Name       string
	Unit       string
	Qty        Qty
	UnitPrice  float64
	LineTotal  float64
}

type InventoryCount struct {
	ID            int64
	AccountID     int64
	WarehouseID   int64
	WarehouseName string
	CountNumber   string
	Location      string
	Status        string // "open", "applied", "cancelled"
	Notes         string
	LineCount     int
	TotalCounted  Qty
	TotalVariance Qty
	CreatedAt     time.Time
	UpdatedAt     time.Time
	AppliedAt     *time.Time
	Lines         []InventoryCountLine
}

type InventoryCountLine struct {
	ID         int64
	CountID    int64
	ProductPK  int64
	ProductID  string // SKU
	Barcode    string
	Name       string
	Unit       string
	SystemQty  Qty
	CountedQty Qty
	Variance   Qty
}

type DashboardStats struct {
	TotalProducts      int
	LowStockProducts   int
	TotalStockUnits    Qty
	InventoryValue     float64 // valued at cost price
	SalesValue         float64 // valued at sales price
	WarehouseCount     int
	OpenPurchaseOrders int
	DraftGoodsIn       int
	OpenCounts         int
}

// PWASyncProduct is a compact, JSON-serializable product record synced into
// the PWA's IndexedDB catalog cache. Sensitive fields are omitted by the
// handler when disallowed by ScannerPermissions.
type PWASyncProduct struct {
	ID              int64            `json:"id"`
	ProductID       string           `json:"product_id"`
	Barcode         string           `json:"barcode"`
	Name            string           `json:"name"`
	Category        string           `json:"category"`
	Size            string           `json:"size,omitempty"`
	Color           string           `json:"color,omitempty"`
	Unit            string           `json:"unit"`
	CostPrice       *float64         `json:"cost_price,omitempty"`
	SellPrice       *float64         `json:"sell_price,omitempty"`
	StockQty        *Qty             `json:"stock_qty,omitempty"`
	MinStock        Qty              `json:"min_stock"`
	WarehouseStocks map[int64]Qty    `json:"warehouse_stocks,omitempty"`
	Barcodes        []ProductBarcode `json:"barcodes,omitempty"`
	UpdatedAt       time.Time        `json:"updated_at"`
}
