package models

import (
	"strings"
	"time"
)

type Supplier struct {
	ID        int64     `json:"id"`
	AccountID int64     `json:"account_id"`
	Code      string    `json:"code"`
	Name      string    `json:"name"`
	Email     string    `json:"email"`
	Phone     string    `json:"phone"`
	Address   string    `json:"address"`
	Notes     string    `json:"notes"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type APIKey struct {
	ID         int64      `json:"id"`
	AccountID  int64      `json:"account_id"`
	UserID     int64      `json:"user_id"`
	UserEmail  string     `json:"user_email,omitempty"`
	UserName   string     `json:"user_name,omitempty"`
	Name       string     `json:"name"`
	KeyPrefix  string     `json:"key_prefix"`
	KeyHash    string     `json:"-"`
	Scopes     string     `json:"scopes"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

type BearerIdentity struct {
	UserID            int64
	AccountID         int64
	Account           *Account
	User              *User
	AllowedWarehouses []Warehouse
	Perms             ScannerPermissions
	Scopes            []string
	AuthMethod        string // "api_key" or "oauth"
}

func (b *BearerIdentity) IsAdmin() bool {
	return b != nil && b.Account != nil && b.Account.IsAdmin()
}

func (b *BearerIdentity) AllowedWarehouseIDs() []int64 {
	if b == nil {
		return nil
	}
	ids := make([]int64, 0, len(b.AllowedWarehouses))
	for _, w := range b.AllowedWarehouses {
		ids = append(ids, w.ID)
	}
	return ids
}

func (b *BearerIdentity) CanAccessWarehouse(warehouseID int64) bool {
	if b == nil {
		return false
	}
	for _, w := range b.AllowedWarehouses {
		if w.ID == warehouseID {
			return true
		}
	}
	return false
}

func (b *BearerIdentity) HasScope(want string) bool {
	if b == nil {
		return false
	}
	want = strings.ToLower(strings.TrimSpace(want))
	if want == "" {
		return true
	}
	for _, s := range b.Scopes {
		cur := strings.ToLower(strings.TrimSpace(s))
		if cur == want || cur == "*" || cur == "mcp:tools" {
			return true
		}
	}
	return false
}
