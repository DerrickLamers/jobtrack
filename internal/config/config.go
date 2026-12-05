// Package config loads jobtrack settings from environment variables.
package config

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

type Config struct {
	DatabaseURL string

	// Microsoft Graph / Entra ID app registration.
	TenantID   string // "common", "organizations", "consumers" or a tenant GUID
	ClientID   string
	MailFolder string // e.g. "Applications" or "Inbox/Applications"

	PollInterval time.Duration
	StaleDays    int // applications with no reply after this many days show as "No response"

	ListenAddr    string
	BasicAuthUser string
	BasicAuthPass string
}

func Load() (*Config, error) {
	c := &Config{
		DatabaseURL:   os.Getenv("DATABASE_URL"),
		TenantID:      env("GRAPH_TENANT_ID", "common"),
		ClientID:      os.Getenv("GRAPH_CLIENT_ID"),
		MailFolder:    env("MAIL_FOLDER", "Applications"),
		ListenAddr:    env("LISTEN_ADDR", ":8080"),
		BasicAuthUser: os.Getenv("BASIC_AUTH_USER"),
		BasicAuthPass: os.Getenv("BASIC_AUTH_PASS"),
	}

	var err error
	if c.PollInterval, err = time.ParseDuration(env("POLL_INTERVAL", "15m")); err != nil {
		return nil, fmt.Errorf("POLL_INTERVAL: %w", err)
	}
	if c.StaleDays, err = strconv.Atoi(env("STALE_DAYS", "30")); err != nil {
		return nil, fmt.Errorf("STALE_DAYS: %w", err)
	}

	if c.DatabaseURL == "" {
		return nil, fmt.Errorf("DATABASE_URL is required")
	}
	if c.ClientID == "" {
		return nil, fmt.Errorf("GRAPH_CLIENT_ID is required (see README: Azure app registration)")
	}
	if (c.BasicAuthUser == "") != (c.BasicAuthPass == "") {
		return nil, fmt.Errorf("set both BASIC_AUTH_USER and BASIC_AUTH_PASS, or neither")
	}
	return c, nil
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
