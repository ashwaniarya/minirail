package caddy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"minirail/internal/apps"
)

func TestNewClient(t *testing.T) {
	client := NewClient("")
	if client.BaseURL != DefaultAdminURL {
		t.Errorf("NewClient with empty URL: got %s, want %s", client.BaseURL, DefaultAdminURL)
	}

	customURL := "http://localhost:2020"
	client = NewClient(customURL)
	if client.BaseURL != customURL {
		t.Errorf("NewClient with custom URL: got %s, want %s", client.BaseURL, customURL)
	}
}

func TestAddRoute(t *testing.T) {
	routeAdded := false
	var capturedRoute map[string]interface{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/config/apps/http/servers/srv0/routes" {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte("[]"))
			return
		}
		if r.Method == "PATCH" && r.URL.Path == "/config/apps/http/servers/srv0/routes" {
			routeAdded = true
			var written []map[string]interface{}
			json.NewDecoder(r.Body).Decode(&written)
			capturedRoute = written[0]
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	client := NewClient(server.URL)
	app := apps.App{
		Name: "testapp",
		Type: apps.Web,
		Port: 8080,
	}

	ctx := context.Background()
	err := client.AddRoute(ctx, app, "example.com", "172.18.0.5", 8080)
	if err != nil {
		t.Fatalf("AddRoute: %v", err)
	}

	if !routeAdded {
		t.Error("Route was not added")
	}

	if capturedRoute["@id"] != "minirail-testapp" {
		t.Errorf("Route ID: got %v, want minirail-testapp", capturedRoute["@id"])
	}

	// Verify match host
	matches, ok := capturedRoute["match"].([]interface{})
	if !ok || len(matches) == 0 {
		t.Fatal("Route match not found")
	}

	match, ok := matches[0].(map[string]interface{})
	if !ok {
		t.Fatal("Route match is not a map")
	}

	hosts, ok := match["host"].([]interface{})
	if !ok || len(hosts) == 0 {
		t.Fatal("Route host not found")
	}

	expectedHost := "testapp.example.com"
	if hosts[0] != expectedHost {
		t.Errorf("Route host: got %v, want %s", hosts[0], expectedHost)
	}
}

func addRouteHandlers(t *testing.T, hsts bool) []interface{} {
	t.Helper()
	var captured map[string]interface{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			w.Write([]byte("[]"))
			return
		}
		var written []map[string]interface{}
		json.NewDecoder(r.Body).Decode(&written)
		captured = written[0]
	}))
	defer server.Close()

	client := NewClient(server.URL)
	client.HSTS = hsts
	app := apps.App{Name: "testapp", Type: apps.Web, Port: 8080}
	if err := client.AddRoute(context.Background(), app, "example.com", "172.18.0.5", 8080); err != nil {
		t.Fatalf("AddRoute: %v", err)
	}
	return captured["handle"].([]interface{})
}

func TestAddRouteHSTSHandler(t *testing.T) {
	handlers := addRouteHandlers(t, true)
	if len(handlers) != 2 {
		t.Fatalf("handlers: got %d, want 2", len(handlers))
	}
	headers := handlers[0].(map[string]interface{})
	if headers["handler"] != "headers" || handlers[1].(map[string]interface{})["handler"] != "reverse_proxy" {
		t.Fatalf("handler order: got %v", handlers)
	}
	response := headers["response"].(map[string]interface{})
	value := response["set"].(map[string]interface{})["Strict-Transport-Security"].([]interface{})
	if response["deferred"] != true || value[0] != HSTSHeaderValue {
		t.Errorf("response: got %v", response)
	}
}

func TestAddRouteWithoutHSTS(t *testing.T) {
	handlers := addRouteHandlers(t, false)
	if len(handlers) != 1 || handlers[0].(map[string]interface{})["handler"] != "reverse_proxy" {
		t.Errorf("handlers: got %v, want only reverse_proxy", handlers)
	}
}

func TestParseHSTSSetting(t *testing.T) {
	for setting, want := range map[string]bool{"": true, "on": true, "off": false} {
		if got, err := ParseHSTSSetting(setting); err != nil || got != want {
			t.Errorf("ParseHSTSSetting(%q) = %v, %v; want %v, nil", setting, got, err, want)
		}
	}
	if _, err := ParseHSTSSetting("maybe"); err == nil {
		t.Error("ParseHSTSSetting(\"maybe\") = nil error, want error")
	}
}

func TestAddRouteNonWebApp(t *testing.T) {
	client := NewClient("http://localhost:2019")
	app := apps.App{
		Name: "worker",
		Type: apps.Worker,
	}

	ctx := context.Background()
	err := client.AddRoute(ctx, app, "example.com", "172.18.0.5", 8080)
	if err == nil {
		t.Error("Expected error for non-web app, got nil")
	}
}

func TestRemoveRoute(t *testing.T) {
	callCount := 0
	var remaining []map[string]interface{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++

		if r.Method == "GET" && r.URL.Path == "/config/apps/http/servers/srv0/routes" {
			// Return mock routes
			routes := []map[string]interface{}{
				{
					"@id": "minirail-otherapp",
					"match": []map[string]interface{}{
						{"host": []string{"otherapp.example.com"}},
					},
				},
				{
					"@id": "minirail-testapp",
					"match": []map[string]interface{}{
						{"host": []string{"testapp.example.com"}},
					},
				},
			}
			json.NewEncoder(w).Encode(routes)
		} else if r.Method == "PATCH" && r.URL.Path == "/config/apps/http/servers/srv0/routes" {
			json.NewDecoder(r.Body).Decode(&remaining)
			w.WriteHeader(http.StatusOK)
		} else {
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	client := NewClient(server.URL)
	ctx := context.Background()

	err := client.RemoveRoute(ctx, "testapp")
	if err != nil {
		t.Fatalf("RemoveRoute: %v", err)
	}

	if callCount != 2 {
		t.Errorf("Expected 2 HTTP calls (GET + PATCH), got %d", callCount)
	}

	if len(remaining) != 1 || remaining[0]["@id"] != "minirail-otherapp" {
		t.Errorf("Expected only minirail-otherapp to remain, got %v", remaining)
	}
}

func TestRemoveRouteNotFound(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			// Return empty routes
			json.NewEncoder(w).Encode([]map[string]interface{}{})
		} else {
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	client := NewClient(server.URL)
	ctx := context.Background()

	// Removing a non-existent route should not error (idempotent)
	err := client.RemoveRoute(ctx, "nonexistent")
	if err != nil {
		t.Errorf("RemoveRoute for non-existent route should not error, got: %v", err)
	}
}

func TestUpdateRoute(t *testing.T) {
	patchPath := ""

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			routes := []map[string]interface{}{
				{"@id": "minirail-testapp"},
			}
			json.NewEncoder(w).Encode(routes)
		} else if r.Method == "PATCH" {
			patchPath = r.URL.Path
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer server.Close()

	client := NewClient(server.URL)
	app := apps.App{
		Name: "testapp",
		Type: apps.Web,
		Port: 3000,
	}

	ctx := context.Background()
	err := client.UpdateRoute(ctx, app, "example.com", "172.18.0.10", 3000)
	if err != nil {
		t.Fatalf("UpdateRoute: %v", err)
	}

	if patchPath != "/config/apps/http/servers/srv0/routes" {
		t.Errorf("route patched at %q, want the routes collection", patchPath)
	}
}

func TestListRoutes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			routes := []map[string]interface{}{
				{"@id": "minirail-app1"},
				{"@id": "minirail-app2"},
				{"@id": "other-route"},
				{"@id": "minirail-app3"},
			}
			json.NewEncoder(w).Encode(routes)
		}
	}))
	defer server.Close()

	client := NewClient(server.URL)
	ctx := context.Background()

	routes, err := client.ListRoutes(ctx)
	if err != nil {
		t.Fatalf("ListRoutes: %v", err)
	}

	expected := []string{"app1", "app2", "app3"}
	if len(routes) != len(expected) {
		t.Errorf("Expected %d routes, got %d", len(expected), len(routes))
	}

	for i, route := range routes {
		if route != expected[i] {
			t.Errorf("Route %d: got %s, want %s", i, route, expected[i])
		}
	}
}

func TestHealth(t *testing.T) {
	t.Run("healthy", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/config/" {
				w.WriteHeader(http.StatusOK)
			}
		}))
		defer server.Close()

		client := NewClient(server.URL)
		ctx := context.Background()

		if err := client.Health(ctx); err != nil {
			t.Errorf("Health check should pass, got error: %v", err)
		}
	})

	t.Run("unhealthy", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer server.Close()

		client := NewClient(server.URL)
		ctx := context.Background()

		if err := client.Health(ctx); err == nil {
			t.Error("Health check should fail for unhealthy Caddy")
		}
	})

	t.Run("unreachable", func(t *testing.T) {
		client := NewClient("http://localhost:9999")
		ctx := context.Background()

		if err := client.Health(ctx); err == nil {
			t.Error("Health check should fail for unreachable Caddy")
		}
	})
}

func TestAddRouteErrorResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte("invalid route configuration"))
	}))
	defer server.Close()

	client := NewClient(server.URL)
	app := apps.App{
		Name: "testapp",
		Type: apps.Web,
		Port: 8080,
	}

	ctx := context.Background()
	err := client.AddRoute(ctx, app, "example.com", "172.18.0.5", 8080)
	if err == nil {
		t.Error("Expected error for bad request, got nil")
	}

	if err != nil && !contains(err.Error(), "400") {
		t.Errorf("Expected error to mention status code 400, got: %v", err)
	}
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(substr) == 0 ||
		(len(s) > 0 && (s[0:len(substr)] == substr || contains(s[1:], substr))))
}
