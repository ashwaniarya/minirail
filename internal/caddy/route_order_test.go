package caddy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"minirail/internal/apps"
)

func TestOrderedRoutesPlacesAppBeforeCatchAll(t *testing.T) {
	console := map[string]interface{}{
		"match": []interface{}{map[string]interface{}{"host": []interface{}{"console.localhost"}}},
	}
	wildcard := map[string]interface{}{
		"@id":   "catchall",
		"match": []interface{}{map[string]interface{}{"host": []interface{}{"*.localhost"}}},
	}
	stale := map[string]interface{}{
		"@id":   "minirail-hello",
		"match": []interface{}{map[string]interface{}{"host": []interface{}{"hello.localhost"}}},
		"handle": []interface{}{map[string]interface{}{
			"handler":   "reverse_proxy",
			"upstreams": []interface{}{map[string]interface{}{"dial": "minirail-hello-web:8080"}},
		}},
	}
	fresh := map[string]interface{}{
		"@id":   "minirail-hello",
		"match": []interface{}{map[string]interface{}{"host": []interface{}{"hello.localhost"}}},
		"handle": []interface{}{map[string]interface{}{
			"handler":   "reverse_proxy",
			"upstreams": []interface{}{map[string]interface{}{"dial": "minirail-hello-web:9090"}},
		}},
	}

	// The stale app route is after the terminal wildcard, which is what
	// Caddy produces when a route is appended.
	ordered := orderedRoutes([]map[string]interface{}{console, wildcard, stale}, fresh)

	if len(ordered) != 3 {
		t.Fatalf("got %d routes, want 3 (no duplicate)", len(ordered))
	}
	if hostOf(ordered[0]) != "console.localhost" {
		t.Fatalf("route 0 host = %s", hostOf(ordered[0]))
	}
	if ordered[1]["@id"] != "minirail-hello" {
		t.Fatalf("route 1 id = %v", ordered[1]["@id"])
	}
	if dialOf(ordered[1]) != "minirail-hello-web:9090" {
		t.Fatalf("redeploy kept old dial %s", dialOf(ordered[1]))
	}
	if hostOf(ordered[2]) != "*.localhost" {
		t.Fatalf("catch-all moved to %s", hostOf(ordered[2]))
	}
}

func TestCatchAllDetection(t *testing.T) {
	cases := []struct {
		name  string
		route map[string]interface{}
		want  bool
	}{
		{"wildcard host", map[string]interface{}{"match": []interface{}{map[string]interface{}{"host": []interface{}{"*.localhost"}}}}, true},
		{"vps listen without host", map[string]interface{}{}, true},
		{"empty matcher", map[string]interface{}{"match": []interface{}{map[string]interface{}{}}}, true},
		{"exact host", map[string]interface{}{"match": []interface{}{map[string]interface{}{"host": []interface{}{"console.localhost"}}}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isCatchAllRoute(tc.route); got != tc.want {
				t.Fatalf("isCatchAll = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestAddRouteWinsOverAppendedCatchAll uses a fake admin API that only
// appends, matching Caddy 2. The app route must still end up before the
// catch-all, and a second add must not duplicate it.
func TestAddRouteWinsOverAppendedCatchAll(t *testing.T) {
	store := &routeStore{routes: []map[string]interface{}{
		{"match": []interface{}{map[string]interface{}{"host": []interface{}{"console.localhost"}}}},
		{"@id": "catchall", "match": []interface{}{map[string]interface{}{"host": []interface{}{"*.localhost"}}}},
	}}
	server := httptest.NewServer(store)
	defer server.Close()

	client := NewClient(server.URL)
	app := apps.App{Name: "e2e-test", Type: apps.Web, Port: 8080}
	ctx := context.Background()

	if err := client.AddRoute(ctx, app, "localhost", "minirail-e2e-test-web", 8080); err != nil {
		t.Fatal(err)
	}
	store.assertOrder(t, []string{"console.localhost", "e2e-test.localhost", "*.localhost"})

	if err := client.AddRoute(ctx, app, "localhost", "minirail-e2e-test-web", 9090); err != nil {
		t.Fatal(err)
	}
	store.assertOrder(t, []string{"console.localhost", "e2e-test.localhost", "*.localhost"})
	if dial := dialOf(store.snapshot()[1]); dial != "minirail-e2e-test-web:9090" {
		t.Fatalf("dial after redeploy = %s", dial)
	}

	if err := client.RemoveRoute(ctx, app.Name); err != nil {
		t.Fatal(err)
	}
	store.assertOrder(t, []string{"console.localhost", "*.localhost"})
}

type routeStore struct {
	mu     sync.Mutex
	routes []map[string]interface{}
}

func (s *routeStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	const prefix = "/config/apps/http/servers/srv0/routes"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		http.NotFound(w, r)
		return
	}
	suffix := strings.TrimPrefix(r.URL.Path, prefix)
	suffix = strings.Trim(suffix, "/")

	s.mu.Lock()
	defer s.mu.Unlock()

	switch r.Method {
	case http.MethodGet:
		if suffix != "" {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(s.routes)
	case http.MethodPatch:
		if suffix != "" {
			http.NotFound(w, r)
			return
		}
		var routes []map[string]interface{}
		if err := json.NewDecoder(r.Body).Decode(&routes); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		s.routes = routes
		w.WriteHeader(http.StatusOK)
	default:
		http.Error(w, "unsupported", http.StatusMethodNotAllowed)
	}
}

func (s *routeStore) snapshot() []map[string]interface{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]map[string]interface{}, len(s.routes))
	copy(out, s.routes)
	return out
}

func (s *routeStore) assertOrder(t *testing.T, hosts []string) {
	t.Helper()
	routes := s.snapshot()
	if len(routes) != len(hosts) {
		t.Fatalf("got %d routes, want %d (%v)", len(routes), len(hosts), hostsOf(routes))
	}
	for i, host := range hosts {
		if got := hostOf(routes[i]); got != host {
			t.Fatalf("route %d host = %s, want %s (full %v)", i, got, host, hostsOf(routes))
		}
	}
}

func hostOf(route map[string]interface{}) string {
	matches, _ := route["match"].([]interface{})
	if len(matches) == 0 {
		return ""
	}
	matcher, _ := matches[0].(map[string]interface{})
	hosts, _ := matcher["host"].([]interface{})
	if len(hosts) == 0 {
		return ""
	}
	text, _ := hosts[0].(string)
	return text
}

func hostsOf(routes []map[string]interface{}) []string {
	hosts := make([]string, len(routes))
	for i, route := range routes {
		hosts[i] = hostOf(route)
	}
	return hosts
}

func dialOf(route map[string]interface{}) string {
	handles, _ := route["handle"].([]interface{})
	if len(handles) == 0 {
		return ""
	}
	handle, _ := handles[0].(map[string]interface{})
	upstreams, _ := handle["upstreams"].([]interface{})
	if len(upstreams) == 0 {
		return ""
	}
	upstream, _ := upstreams[0].(map[string]interface{})
	dial, _ := upstream["dial"].(string)
	return dial
}

func TestConcurrentDeploysKeepEveryRoute(t *testing.T) {
	store := &routeStore{routes: []map[string]interface{}{
		{"@id": "catchall", "match": []interface{}{map[string]interface{}{"host": []interface{}{"*.localhost"}}}},
	}}
	server := httptest.NewServer(store)
	defer server.Close()

	client := NewClient(server.URL)
	var group sync.WaitGroup
	for i := 0; i < 10; i++ {
		group.Add(1)
		go func(i int) {
			defer group.Done()
			app := apps.App{Name: fmt.Sprintf("app%d", i), Type: apps.Web, Port: 8080}
			if err := client.AddRoute(context.Background(), app, "localhost", "container", 8080); err != nil {
				t.Error(err)
			}
		}(i)
	}
	group.Wait()

	if routes := store.snapshot(); len(routes) != 11 {
		t.Fatalf("got %d routes, want 11 (%v)", len(routes), hostsOf(routes))
	}
}
