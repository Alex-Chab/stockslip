package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const ConnectorVersion = "0.2.0"

// Config holds connector settings. Stored locally on the customer machine
// (never committed to git, never sent to StockSlip).
type Config struct {
	StockSlipURL   string `json:"stockslip_url"`
	ConnectorToken string `json:"connector_token"`

	SQLHost     string `json:"sql_host"`
	SQLPort     int    `json:"sql_port"`
	SQLDatabase string `json:"sql_database"`
	SQLUser     string `json:"sql_user"`
	SQLPassword string `json:"sql_password"`
	SQLEncrypt  string `json:"sql_encrypt"` // "disable", "true", "false"

	// Optional filters & price list selections
	WarehouseKeys     []string `json:"warehouse_keys"`      // empty = all active warehouses
	SalesPriceListKey string   `json:"sales_price_list_key"` // empty = fallback to InvProduct.BasePrice
	CostPriceListKey  string   `json:"cost_price_list_key"`  // empty = use latest InvProductCost
	UseAvailableStock bool     `json:"use_available_stock"`  // false = InStockQuantity, true = AvailableQuantity

	// Schedule intervals in minutes
	StockIntervalMinutes      int `json:"stock_interval_minutes"`       // default 5
	MasterDataIntervalMinutes int `json:"master_data_interval_minutes"` // default 60
	FullResyncHours           int `json:"full_resync_hours"`            // default 24
	BatchSize                 int `json:"batch_size"`                   // default 500 (max 500)
}

func DefaultConfig() Config {
	return Config{
		StockSlipURL:              "http://localhost:8080",
		SQLPort:                   1433,
		SQLEncrypt:                "disable",
		StockIntervalMinutes:      5,
		MasterDataIntervalMinutes: 60,
		FullResyncHours:           24,
		BatchSize:                 500,
	}
}

func LoadConfig(path string) (Config, error) {
	cfg := DefaultConfig()
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			cfg.applyEnvOverrides()
			cfg.normalize()
			return cfg, nil
		}
		return cfg, err
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, err
	}
	cfg.applyEnvOverrides()
	cfg.normalize()
	return cfg, nil
}

func SaveConfig(path string, cfg Config) error {
	cfg.normalize()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil && filepath.Dir(path) != "." {
		return err
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (c *Config) applyEnvOverrides() {
	if v := strings.TrimSpace(os.Getenv("STOCKSLIP_URL")); v != "" {
		c.StockSlipURL = v
	}
	if v := strings.TrimSpace(os.Getenv("STOCKSLIP_CONNECTOR_TOKEN")); v != "" {
		c.ConnectorToken = v
	}
	if v := strings.TrimSpace(os.Getenv("IVEND_SQL_HOST")); v != "" {
		c.SQLHost = v
	}
	if v := strings.TrimSpace(os.Getenv("IVEND_SQL_DB")); v != "" {
		c.SQLDatabase = v
	}
	if v := strings.TrimSpace(os.Getenv("IVEND_SQL_USER")); v != "" {
		c.SQLUser = v
	}
	if v := os.Getenv("IVEND_SQL_PASS"); v != "" {
		c.SQLPassword = v
	}
	if v := strings.TrimSpace(os.Getenv("IVEND_SALES_PRICELIST_KEY")); v != "" {
		c.SalesPriceListKey = v
	}
	if v := strings.TrimSpace(os.Getenv("IVEND_COST_PRICELIST_KEY")); v != "" {
		c.CostPriceListKey = v
	}
}

func (c *Config) normalize() {
	c.StockSlipURL = strings.TrimRight(strings.TrimSpace(c.StockSlipURL), "/")
	c.ConnectorToken = strings.TrimSpace(c.ConnectorToken)
	c.SQLHost = strings.TrimSpace(c.SQLHost)
	c.SQLDatabase = strings.TrimSpace(c.SQLDatabase)
	c.SQLUser = strings.TrimSpace(c.SQLUser)
	if c.SQLPort <= 0 {
		c.SQLPort = 1433
	}
	if c.SQLEncrypt == "" {
		c.SQLEncrypt = "disable"
	}
	if c.StockIntervalMinutes <= 0 {
		c.StockIntervalMinutes = 5
	}
	if c.MasterDataIntervalMinutes <= 0 {
		c.MasterDataIntervalMinutes = 60
	}
	if c.FullResyncHours <= 0 {
		c.FullResyncHours = 24
	}
	if c.BatchSize <= 0 || c.BatchSize > 500 {
		c.BatchSize = 500
	}
}

func (c Config) IsConfigured() bool {
	return c.StockSlipURL != "" && c.ConnectorToken != "" && c.SQLHost != "" && c.SQLDatabase != "" && c.SQLUser != ""
}
