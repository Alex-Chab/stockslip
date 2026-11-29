package config

import "os"

type Config struct {
	Port        string
	DatabaseURL string
	AppBaseURL  string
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
	baseURL := os.Getenv("APP_BASE_URL")
	if baseURL == "" {
		baseURL = "http://localhost:" + port
	}
	return Config{
		Port:        port,
		DatabaseURL: dbURL,
		AppBaseURL:  baseURL,
	}
}
