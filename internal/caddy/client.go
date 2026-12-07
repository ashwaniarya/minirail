package caddy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"minirail/internal/apps"
)

const (
	DefaultAdminURL = "http://localhost:2019"
	ConfigPath      = "/config/apps/http/servers/srv0/routes"
)

// Client manages Caddy reverse proxy configuration via the admin API.
type Client struct {
	BaseURL    string
	HTTPClient *http.Client
}

// NewClient creates a Caddy admin API client.
func NewClient(adminURL string) *Client {
	if adminURL == "" {
		adminURL = DefaultAdminURL
	}

	return &Client{
		BaseURL: adminURL,
		HTTPClient: &http.Client{
			Timeout: 10 * time.Second,
		},
	}
}

// AddRoute adds a reverse proxy route for an app using container name.
func (c *Client) AddRoute(ctx context.Context, app apps.App, domain string, containerName string, port int) error {
	if app.Type != apps.Web {
		return fmt.Errorf("only web apps get routes")
	}

	host := apps.Host(app.Name, domain)

	route := map[string]interface{}{
		"@id":      fmt.Sprintf("minirail-%s", app.Name),
		"terminal": true,
		"match": []map[string]interface{}{
			{
				"host": []string{host},
			},
		},
		"handle": []map[string]interface{}{
			{
				"handler": "reverse_proxy",
				"upstreams": []map[string]interface{}{
					{
						"dial": fmt.Sprintf("%s:%d", containerName, port),
					},
				},
				"headers": map[string]interface{}{
					"request": map[string]interface{}{
						"set": map[string][]string{
							"X-Forwarded-Host": {"{http.request.host}"},
							"X-Real-IP":        {"{http.request.remote.host}"},
						},
					},
				},
			},
		},
	}

	data, err := json.Marshal(route)
	if err != nil {
		return fmt.Errorf("marshal route: %w", err)
	}

	// Replace any previous route for this app, then append.
	// Caddy 2 serves routes in order and appends admin-API routes after
	// the Caddyfile. The file must not contain a terminal catch-all host.
	if err := c.RemoveRoute(ctx, app.Name); err != nil {
		return fmt.Errorf("replace route: %w", err)
	}

	url := fmt.Sprintf("%s%s/-", c.BaseURL, ConfigPath)
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("add route: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("caddy error %d: %s", resp.StatusCode, string(body))
	}

	return nil
}

// RemoveRoute removes a reverse proxy route for an app.
func (c *Client) RemoveRoute(ctx context.Context, appName string) error {
	routeID := fmt.Sprintf("minirail-%s", appName)

	// First, get current routes to find the index
	url := fmt.Sprintf("%s%s", c.BaseURL, ConfigPath)
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return fmt.Errorf("create get request: %w", err)
	}

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("get routes: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("get routes: status %d", resp.StatusCode)
	}

	var routes []map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&routes); err != nil {
		return fmt.Errorf("decode routes: %w", err)
	}

	// Find the route index
	routeIndex := -1
	for i, route := range routes {
		if id, ok := route["@id"].(string); ok && id == routeID {
			routeIndex = i
			break
		}
	}

	if routeIndex == -1 {
		// Route not found, consider it already removed
		return nil
	}

	// Delete the route by index
	deleteURL := fmt.Sprintf("%s%s/%d", c.BaseURL, ConfigPath, routeIndex)
	req, err = http.NewRequestWithContext(ctx, "DELETE", deleteURL, nil)
	if err != nil {
		return fmt.Errorf("create delete request: %w", err)
	}

	resp, err = c.HTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("delete route: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("delete route error %d: %s", resp.StatusCode, string(body))
	}

	return nil
}

// UpdateRoute updates an existing route's upstream target.
func (c *Client) UpdateRoute(ctx context.Context, app apps.App, domain string, containerIP string, port int) error {
	// Remove old route and add new one
	if err := c.RemoveRoute(ctx, app.Name); err != nil {
		return fmt.Errorf("remove old route: %w", err)
	}

	if err := c.AddRoute(ctx, app, domain, containerIP, port); err != nil {
		return fmt.Errorf("add new route: %w", err)
	}

	return nil
}

// ListRoutes lists all minirail routes.
func (c *Client) ListRoutes(ctx context.Context) ([]string, error) {
	url := fmt.Sprintf("%s%s", c.BaseURL, ConfigPath)
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("get routes: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("list routes: status %d", resp.StatusCode)
	}

	var routes []map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&routes); err != nil {
		return nil, fmt.Errorf("decode routes: %w", err)
	}

	var routeNames []string
	for _, route := range routes {
		if id, ok := route["@id"].(string); ok && strings.HasPrefix(id, "minirail-") {
			routeNames = append(routeNames, strings.TrimPrefix(id, "minirail-"))
		}
	}

	return routeNames, nil
}

// Health checks if the Caddy admin API is reachable.
func (c *Client) Health(ctx context.Context) error {
	url := fmt.Sprintf("%s/config/", c.BaseURL)
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return fmt.Errorf("create health request: %w", err)
	}

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("health check: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("caddy unhealthy: status %d", resp.StatusCode)
	}

	return nil
}
