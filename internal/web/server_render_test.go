package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"minirail/internal/apps"
	"minirail/internal/build"
	"minirail/internal/caddy"
	"minirail/internal/docker"
	"minirail/internal/storage"
)

// TestTemplateRendering ensures all pages render without "render failed" errors
func TestTemplateRendering(t *testing.T) {
	store, err := storage.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	server := &Server{
		Config: apps.Config{
			Domain:        "test.com",
			AdminPassword: "test",
			Scheme:        "https",
		},
		Store:       store,
		Builder:     &build.Builder{},
		DockerCLI:   &docker.CLI{},
		CaddyClient: caddy.NewClient("http://localhost:2019"),
	}

	// Test dashboard (empty)
	t.Run("dashboard_empty", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/", nil)
		req.SetBasicAuth("admin", "test")
		w := httptest.NewRecorder()

		server.index(w, req)

		if w.Code != http.StatusOK {
			t.Errorf("Expected 200, got %d", w.Code)
		}

		body := w.Body.String()
		if strings.Contains(body, "render failed") {
			t.Error("Dashboard contains 'render failed'")
		}
		if !strings.Contains(body, "No apps yet") {
			t.Error("Expected 'No apps yet' message")
		}
	})

	// Add an app and test dashboard with apps
	t.Run("dashboard_with_apps", func(t *testing.T) {
		app := apps.App{
			Name:   "testapp",
			Repo:   "https://github.com/test/repo",
			Branch: "main",
			Type:   apps.Web,
			Port:   8080,
		}
		if err := store.SaveApp(app); err != nil {
			t.Fatal(err)
		}

		req := httptest.NewRequest("GET", "/", nil)
		req.SetBasicAuth("admin", "test")
		w := httptest.NewRecorder()

		server.index(w, req)

		if w.Code != http.StatusOK {
			t.Errorf("Expected 200, got %d", w.Code)
		}

		body := w.Body.String()
		if strings.Contains(body, "render failed") {
			t.Error("Dashboard contains 'render failed'")
		}
		if !strings.Contains(body, "testapp") {
			t.Error("Expected app name 'testapp' in dashboard")
		}
		if !strings.Contains(body, "https://testapp.test.com") {
			t.Error("Expected app URL in dashboard")
		}
	})

	// Test new app form
	t.Run("new_app_form", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/apps/new", nil)
		req.SetBasicAuth("admin", "test")
		w := httptest.NewRecorder()

		server.newForm(w, req)

		if w.Code != http.StatusOK {
			t.Errorf("Expected 200, got %d", w.Code)
		}

		body := w.Body.String()
		if strings.Contains(body, "render failed") {
			t.Error("New app form contains 'render failed'")
		}
		if !strings.Contains(body, "<form") {
			t.Error("Expected form in new app page")
		}
	})

	// Test app detail page
	t.Run("app_detail", func(t *testing.T) {
		app := apps.App{
			Name:        "detailtest",
			Repo:        "https://github.com/test/repo",
			Branch:      "main",
			Type:        apps.Web,
			Port:        8080,
			DeployedSHA: "abc123",
			Project:     "shop",
		}
		if err := store.SaveApp(app); err != nil {
			t.Fatal(err)
		}

		req := httptest.NewRequest("GET", "/apps/detailtest", nil)
		req.SetBasicAuth("admin", "test")
		req.SetPathValue("name", "detailtest")
		w := httptest.NewRecorder()

		server.detail(w, req)

		if w.Code != http.StatusOK {
			t.Errorf("Expected 200, got %d", w.Code)
		}

		body := w.Body.String()
		if strings.Contains(body, "render failed") {
			t.Error("App detail contains 'render failed'")
		}
		if !strings.Contains(body, "detailtest") {
			t.Error("Expected app name in detail page")
		}
		if !strings.Contains(body, "Deploy") {
			t.Error("Expected Deploy button in detail page")
		}
		if !strings.Contains(body, `name="project" size="20" value="shop"`) {
			t.Error("Expected the project input to show the stored project")
		}
	})
}

func TestDetailBuildStatusRenders(t *testing.T) {
	record := &build.BuildRecord{
		AppName:   "hello",
		SHA:       "abcdef1234567890",
		Status:    build.StatusRunning,
		StartedAt: time.Date(2026, 12, 7, 13, 17, 34, 0, time.UTC),
		Log:       "cloning repository",
	}
	rec := httptest.NewRecorder()
	render(rec, httptest.NewRequest("GET", "/", nil), http.StatusOK, page("detail"), map[string]interface{}{
		"App": apps.App{
			Name:   "hello",
			Type:   apps.Web,
			Repo:   "https://github.com/example/app",
			Branch: "main",
			Root:   "examples/hello-node",
		},
		"Builds": []*build.BuildRecord{record},
		"Containers": []docker.ContainerSnapshot{{
			Name:     "minirail-hello-web",
			Status:   "running",
			Restarts: 0,
		}},
		"WebhookURL": "http://console.localhost/webhook/github",
	})

	body := rec.Body.String()
	if strings.Contains(body, "render failed") {
		t.Fatalf("detail render failed: %s", body)
	}
	if !strings.Contains(body, "abcdef1") {
		t.Fatalf("commit not shown: %s", body)
	}
	if !strings.Contains(body, "running") {
		t.Fatalf("status not shown: %s", body)
	}
	if !strings.Contains(body, "minirail-hello-web") {
		t.Fatalf("container not shown: %s", body)
	}
}
