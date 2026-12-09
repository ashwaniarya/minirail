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

	hosts := append([]string{apps.Host(app.Name, domain)}, app.Hosts...)

	route := map[string]interface{}{
		"@id":      fmt.Sprintf("minirail-%s", app.Name),
		"terminal": true,
		"match": []map[string]interface{}{
			{
				"host": hosts,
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

	current, err := c.getRoutes(ctx)
	if err != nil {
		return err
	}

	// Caddy serves routes in order and POST only appends. A terminal
	// catch-all (*.localhost, or :80) that already sits in the list would
	// match the app host before an appended route. Rewrite the list so
	// this app's route is directly in front of the first catch-all, and
	// drop any previous copy so redeploy does not duplicate it.
	ordered := orderedRoutes(current, route)
	if err := c.writeRoutes(ctx, current, ordered); err != nil {
		return err
	}
	return nil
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

// writeRoutes replaces the live route list. Caddy's admin API appends on
// POST, so the only reliable order is to delete every current route and
// append the desired list from front to back.
func (c *Client) writeRoutes(ctx context.Context, current, ordered []map[string]interface{}) error {
	for index := len(current) - 1; index >= 0; index-- {
		deleteURL := fmt.Sprintf("%s%s/%d", c.BaseURL, ConfigPath, index)
		req, err := http.NewRequestWithContext(ctx, "DELETE", deleteURL, nil)
		if err != nil {
			return fmt.Errorf("create delete request: %w", err)
		}
		resp, err := c.HTTPClient.Do(req)
		if err != nil {
			return fmt.Errorf("delete route %d: %w", index, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
			return fmt.Errorf("delete route %d: status %d: %s", index, resp.StatusCode, string(body))
		}
	}

	for _, route := range ordered {
		data, err := json.Marshal(route)
		if err != nil {
			return fmt.Errorf("marshal route: %w", err)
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
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
			return fmt.Errorf("caddy error %d: %s", resp.StatusCode, string(body))
		}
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
