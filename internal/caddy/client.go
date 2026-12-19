package caddy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"minirail/internal/apps"
)

const (
	DefaultAdminURL = "http://localhost:2019"
	ConfigPath      = "/config/apps/http/servers/srv0/routes"

	HSTSHeaderValue = "max-age=31536000"
)

func ParseHSTSSetting(setting string) (bool, error) {
	switch setting {
	case "", "on":
		return true, nil
	case "off":
		return false, nil
	}
	return false, fmt.Errorf("invalid APP_HSTS %q: use on or off", setting)
}

// Client manages Caddy reverse proxy configuration via the admin API.
type Client struct {
	BaseURL    string
	HTTPClient *http.Client
	HSTS       bool

	routesMu sync.Mutex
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

	hosts := append([]string{apps.Host(app.Name, domain)}, app.Hosts...)

	handlers := []map[string]interface{}{}
	if c.HSTS {
		handlers = append(handlers, map[string]interface{}{
			"handler": "headers",
			"response": map[string]interface{}{
				"deferred": true,
				"set":      map[string][]string{"Strict-Transport-Security": {HSTSHeaderValue}},
			},
		})
	}
	handlers = append(handlers, map[string]interface{}{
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
	})

	route := map[string]interface{}{
		"@id":      fmt.Sprintf("minirail-%s", app.Name),
		"terminal": true,
		"match": []map[string]interface{}{
			{
				"host": hosts,
			},
		},
		"handle": handlers,
	}

	c.routesMu.Lock()
	defer c.routesMu.Unlock()

	current, err := c.getRoutes(ctx)
	if err != nil {
		return err
	}

	// Caddy serves routes in order and POST only appends. A terminal
	// catch-all (*.localhost, or :80) that already sits in the list would
	// match the app host before an appended route. Rewrite the list so
	// this app's route is directly in front of the first catch-all, and
	// drop any previous copy so redeploy does not duplicate it.
	return c.replaceRoutes(ctx, orderedRoutes(current, route))
}

func (c *Client) getRoutes(ctx context.Context) ([]map[string]interface{}, error) {
	url := fmt.Sprintf("%s%s", c.BaseURL, ConfigPath)
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("create get request: %w", err)
	}

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("get routes: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("get routes: status %d: %s", resp.StatusCode, string(body))
	}

	var routes []map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&routes); err != nil {
		return nil, fmt.Errorf("decode routes: %w", err)
	}
	return routes, nil
}

// replaceRoutes swaps the whole route list in one PATCH, so a failure leaves
// the previous list serving instead of every app unrouted.
func (c *Client) replaceRoutes(ctx context.Context, routes []map[string]interface{}) error {
	data, err := json.Marshal(routes)
	if err != nil {
		return fmt.Errorf("marshal routes: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, "PATCH", c.BaseURL+ConfigPath, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("replace routes: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("caddy error %d: %s", resp.StatusCode, string(body))
	}
	return nil
}

// orderedRoutes puts appRoute once, immediately before the first catch-all.
// Routes that name the same app are dropped, so a redeploy replaces in place.
func orderedRoutes(existing []map[string]interface{}, appRoute map[string]interface{}) []map[string]interface{} {
	appID, _ := appRoute["@id"].(string)
	var head, tail []map[string]interface{}
	seenCatchAll := false
	for _, route := range existing {
		if id, _ := route["@id"].(string); appID != "" && id == appID {
			continue
		}
		if !seenCatchAll && isCatchAllRoute(route) {
			seenCatchAll = true
		}
		if seenCatchAll {
			tail = append(tail, route)
		} else {
			head = append(head, route)
		}
	}

	ordered := make([]map[string]interface{}, 0, len(head)+1+len(tail))
	ordered = append(ordered, head...)
	ordered = append(ordered, appRoute)
	return append(ordered, tail...)
}

// isCatchAllRoute reports a route that can match an app host other than its
// own name. That includes *.localhost, an empty host list, and a route with
// no host matcher (the VPS :80/:443 fallback).
func isCatchAllRoute(route map[string]interface{}) bool {
	raw, ok := route["match"]
	if !ok || raw == nil {
		return true
	}
	matches, ok := raw.([]interface{})
	if !ok || len(matches) == 0 {
		return true
	}

	sawSpecificHost := false
	for _, item := range matches {
		matcher, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		hosts, ok := matcher["host"]
		if !ok {
			return true
		}
		switch typed := hosts.(type) {
		case []interface{}:
			if len(typed) == 0 {
				return true
			}
			for _, host := range typed {
				text, _ := host.(string)
				if text == "" || strings.Contains(text, "*") {
					return true
				}
				sawSpecificHost = true
			}
		case []string:
			if len(typed) == 0 {
				return true
			}
			for _, host := range typed {
				if host == "" || strings.Contains(host, "*") {
					return true
				}
				sawSpecificHost = true
			}
		default:
			return true
		}
	}
	return !sawSpecificHost
}

// RemoveRoute removes a reverse proxy route for an app.
func (c *Client) RemoveRoute(ctx context.Context, appName string) error {
	routeID := fmt.Sprintf("minirail-%s", appName)

	c.routesMu.Lock()
	defer c.routesMu.Unlock()

	current, err := c.getRoutes(ctx)
	if err != nil {
		return err
	}
	kept := make([]map[string]interface{}, 0, len(current))
	for _, route := range current {
		if id, _ := route["@id"].(string); id != routeID {
			kept = append(kept, route)
		}
	}
	if len(kept) == len(current) {
		return nil
	}
	return c.replaceRoutes(ctx, kept)
}

// UpdateRoute updates an existing route's upstream target.
func (c *Client) UpdateRoute(ctx context.Context, app apps.App, domain string, containerIP string, port int) error {
	return c.AddRoute(ctx, app, domain, containerIP, port)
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
