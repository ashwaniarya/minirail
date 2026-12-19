package apps

import (
	"errors"
	"fmt"
	"net"
	"strings"
)

// Config holds the control plane configuration for Docker-based deployment.
type Config struct {
	Addr           string
	Domain         string
	Scheme         string
	AdminPassword  string
	WebhookSecret  string
	GitHubToken    string
	PGAdminURL     string
	Registry       string
	RegistryUser   string
	RegistryPass   string
	BuildkitImage  string
	CaddyAdminURL  string
	TrustedProxies []net.IP
	DataDir        string
}

const (
	minAdminPasswordLength = 12
	minWebhookSecretLength = 16
)

// LoadConfig reads configuration from environment variables.
func LoadConfig(getenv func(string) string) (Config, error) {
	config := Config{
		Addr:          getOrDefault(getenv, "ADDR", "127.0.0.1:8080"),
		Domain:        getenv("DOMAIN"),
		Scheme:        getOrDefault(getenv, "SCHEME", "https"),
		AdminPassword: getenv("ADMIN_PASSWORD"),
		WebhookSecret: getenv("WEBHOOK_SECRET"),
		GitHubToken:   getenv("GITHUB_TOKEN"),
		PGAdminURL:    getenv("PG_ADMIN_URL"),
		Registry:      getOrDefault(getenv, "REGISTRY", "localhost:5000"),
		RegistryUser:  getenv("REGISTRY_USER"),
		RegistryPass:  getenv("REGISTRY_PASS"),
		BuildkitImage: getOrDefault(getenv, "BUILDKIT_IMAGE", "moby/buildkit:v0.33.1-rootless"),
		CaddyAdminURL: getOrDefault(getenv, "CADDY_ADMIN_URL", "http://localhost:2019"),
		DataDir:       getOrDefault(getenv, "DATA_DIR", "/opt/minirail/data"),
	}

	for _, raw := range strings.Split(getenv("TRUSTED_PROXIES"), ",") {
		if raw = strings.TrimSpace(raw); raw == "" {
			continue
		}
		address := net.ParseIP(raw)
		if address == nil {
			return Config{}, fmt.Errorf("TRUSTED_PROXIES: invalid IP %q", raw)
		}
		config.TrustedProxies = append(config.TrustedProxies, address)
	}

	var missing []string
	if config.Domain == "" {
		missing = append(missing, "DOMAIN")
	}
	if config.AdminPassword == "" {
		missing = append(missing, "ADMIN_PASSWORD")
	}
	if config.WebhookSecret == "" {
		missing = append(missing, "WEBHOOK_SECRET")
	}

	if len(missing) > 0 {
		return Config{}, fmt.Errorf("missing required env vars: %v", missing)
	}
	if len(config.AdminPassword) < minAdminPasswordLength {
		return Config{}, fmt.Errorf("ADMIN_PASSWORD must be at least %d characters", minAdminPasswordLength)
	}
	if len(config.WebhookSecret) < minWebhookSecretLength {
		return Config{}, fmt.Errorf("WEBHOOK_SECRET must be at least %d characters", minWebhookSecretLength)
	}

	return config, nil
}

func getOrDefault(getenv func(string) string, key, defaultValue string) string {
	if value := getenv(key); value != "" {
		return value
	}
	return defaultValue
}

var (
	ErrNotFound    = errors.New("app not found")
	ErrExists      = errors.New("app already exists")
	ErrNotDeployed = errors.New("app not yet deployed")
)

// Host constructs the full hostname for an app.
func Host(name, domain string) string {
	return name + "." + domain
}
