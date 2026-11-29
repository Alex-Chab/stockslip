package config

import (
	"crypto/sha256"
	"encoding/hex"
	"log"
	"net/url"
	"os"
	"strconv"
	"strings"
)

type Config struct {
	Port               string
	DatabaseURL        string
	AppBaseURL         string
	GoogleClientID     string
	GoogleClientSecret string
	AuthEncryptionKey  []byte // 32-byte AES-256 key
	WebAuthnRPID       string
	WebAuthnRPOrigins  []string
	SeedDemo           bool // create the public demo account (SEED_DEMO=true); never enable in production
}

func Load() Config {
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://inventory:inventory_secret@localhost:5432/inventory_saas?sslmode=disable"
	}
	baseURL := strings.TrimRight(os.Getenv("APP_BASE_URL"), "/")
	if baseURL == "" {
		baseURL = "http://localhost:" + port
	}

	googleClientID := strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_ID"))
	googleClientSecret := strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_SECRET"))

	encKey := deriveAuthKey(os.Getenv("AUTH_ENCRYPTION_KEY"), dbURL)

	rpID := strings.TrimSpace(os.Getenv("WEBAUTHN_RP_ID"))
	if rpID == "" {
		if u, err := url.Parse(baseURL); err == nil && u.Hostname() != "" {
			rpID = u.Hostname()
		} else {
			rpID = "localhost"
		}
	}

	var rpOrigins []string
	if rawOrigins := strings.TrimSpace(os.Getenv("WEBAUTHN_RP_ORIGINS")); rawOrigins != "" {
		for _, o := range strings.Split(rawOrigins, ",") {
			o = strings.TrimRight(strings.TrimSpace(o), "/")
			if o != "" {
				rpOrigins = append(rpOrigins, o)
			}
		}
	}
	if len(rpOrigins) == 0 {
		rpOrigins = []string{baseURL}
	}

	// Demo data ships with a publicly known password, so it is opt-in.
	seedDemo, _ := strconv.ParseBool(strings.TrimSpace(os.Getenv("SEED_DEMO")))

	return Config{
		Port:               port,
		DatabaseURL:        dbURL,
		AppBaseURL:         baseURL,
		GoogleClientID:     googleClientID,
		GoogleClientSecret: googleClientSecret,
		AuthEncryptionKey:  encKey,
		WebAuthnRPID:       rpID,
		WebAuthnRPOrigins:  rpOrigins,
		SeedDemo:           seedDemo,
	}
}

func (c Config) GoogleAuthEnabled() bool {
	return c.GoogleClientID != "" && c.GoogleClientSecret != ""
}

func (c Config) IsHTTPS() bool {
	return strings.HasPrefix(strings.ToLower(c.AppBaseURL), "https://")
}

func deriveAuthKey(rawKey, fallbackSeed string) []byte {
	rawKey = strings.TrimSpace(rawKey)
	if rawKey == "" {
		log.Printf("auth warning: AUTH_ENCRYPTION_KEY not set; deriving dev fallback key from DATABASE_URL (set AUTH_ENCRYPTION_KEY in production)")
		sum := sha256.Sum256([]byte("stockslip-auth-key:" + fallbackSeed))
		return sum[:]
	}
	if decoded, err := hex.DecodeString(rawKey); err == nil && len(decoded) == 32 {
		return decoded
	}
	sum := sha256.Sum256([]byte(rawKey))
	return sum[:]
}
