package web

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"html/template"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"minirail/internal/apps"
)

func TestVerifySignature(t *testing.T) {
	secret := "test-secret"
	body := []byte(`{"test":"payload"}`)

	// Generate valid signature
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	validSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	tests := []struct {
		name      string
		secret    string
		body      []byte
		header    string
		shouldPass bool
	}{
		{"valid signature", secret, body, validSig, true},
		{"invalid signature", secret, body, "sha256=invalid", false},
		{"wrong prefix", secret, body, "sha1=" + hex.EncodeToString(mac.Sum(nil)), false},
		{"no prefix", secret, body, hex.EncodeToString(mac.Sum(nil)), false},
		{"empty header", secret, body, "", false},
		{"wrong secret", "wrong-secret", body, validSig, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := verifySignature(tt.secret, tt.body, tt.header)
			if result != tt.shouldPass {
				t.Errorf("verifySignature = %v, want %v", result, tt.shouldPass)
			}
		})
	}
}

func TestWebhookPing(t *testing.T) {
	server := &Server{
		Config: apps.Config{
			WebhookSecret: "test-secret",
		},
	}

	body := []byte(`{"zen":"test"}`)
	mac := hmac.New(sha256.New, []byte("test-secret"))
	mac.Write(body)
	sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	req := httptest.NewRequest("POST", "/webhook/github", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Event", "ping")
	req.Header.Set("X-Hub-Signature-256", sig)

	rec := httptest.NewRecorder()
	server.webhook(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("Ping event: got status %d, want %d", rec.Code, http.StatusOK)
	}
}

func TestWebhookBadSignature(t *testing.T) {
	server := &Server{
		Config: apps.Config{
			WebhookSecret: "test-secret",
		},
	}

	body := []byte(`{"test":"payload"}`)
	req := httptest.NewRequest("POST", "/webhook/github", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Event", "push")
	req.Header.Set("X-Hub-Signature-256", "sha256=invalid")

	rec := httptest.NewRecorder()
	server.webhook(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("Bad signature: got status %d, want %d", rec.Code, http.StatusUnauthorized)
	}
}

func TestWebhookUnsupportedEvent(t *testing.T) {
	server := &Server{
		Config: apps.Config{
			WebhookSecret: "test-secret",
		},
	}

	body := []byte(`{"test":"payload"}`)
	mac := hmac.New(sha256.New, []byte("test-secret"))
	mac.Write(body)
	sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	req := httptest.NewRequest("POST", "/webhook/github", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Event", "pull_request")
	req.Header.Set("X-Hub-Signature-256", sig)

	rec := httptest.NewRecorder()
	server.webhook(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Errorf("Unsupported event: got status %d, want %d", rec.Code, http.StatusNoContent)
	}
}

func TestPushEventParsing(t *testing.T) {
	payload := pushEvent{
		Ref:   "refs/heads/main",
		After: "abc1234567890123456789012345678901234567",
		Repository: struct {
			HTMLURL string `json:"html_url"`
		}{
			HTMLURL: "https://github.com/owner/repo",
		},
	}

	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("Marshal payload: %v", err)
	}

	var parsed pushEvent
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("Unmarshal payload: %v", err)
	}

	if parsed.Ref != "refs/heads/main" {
		t.Errorf("Ref: got %s, want refs/heads/main", parsed.Ref)
	}

	if parsed.After != "abc1234567890123456789012345678901234567" {
		t.Errorf("After: got %s", parsed.After)
	}
}

func TestRequireAdmin(t *testing.T) {
	server := &Server{
		Config: apps.Config{
			AdminPassword: "test-password",
		},
	}

	handler := server.requireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	tests := []struct {
		name       string
		user       string
		password   string
		wantStatus int
	}{
		{"valid credentials", "admin", "test-password", http.StatusOK},
		{"wrong password", "admin", "wrong", http.StatusUnauthorized},
		{"wrong user", "user", "test-password", http.StatusUnauthorized},
		{"empty credentials", "", "", http.StatusUnauthorized},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/", nil)
			if tt.user != "" || tt.password != "" {
				req.SetBasicAuth(tt.user, tt.password)
			}

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Errorf("Status: got %d, want %d", rec.Code, tt.wantStatus)
			}

			if tt.wantStatus == http.StatusUnauthorized {
				if rec.Header().Get("WWW-Authenticate") == "" {
					t.Error("Missing WWW-Authenticate header")
				}
			}
		})
	}
}

func TestHealthz(t *testing.T) {
	server := &Server{}

	req := httptest.NewRequest("GET", "/healthz", nil)
	rec := httptest.NewRecorder()

	handler := server.Handler()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("Healthz: got status %d, want %d", rec.Code, http.StatusOK)
	}

	if body := rec.Body.String(); body != "ok" {
		t.Errorf("Healthz body: got %q, want %q", body, "ok")
	}
}

func TestParseAppForm(t *testing.T) {
	tests := []struct {
		name     string
		formData string
		wantApp  apps.App
	}{
		{
			name:     "default port and root",
			formData: "name=testapp&repo=https://github.com/owner/repo&branch=main&type=web",
			wantApp: apps.App{
				Name:     "testapp",
				Repo:     "https://github.com/owner/repo",
				Branch:   "main",
				Type:     apps.Web,
				Port:     8080,
				Root:     ".",
				Replicas: 1,
			},
		},
		{
			name:     "custom port and root",
			formData: "name=myapp&repo=https://github.com/user/repo&branch=dev&type=web&port=3000&root=backend",
			wantApp: apps.App{
				Name:     "myapp",
				Repo:     "https://github.com/user/repo",
				Branch:   "dev",
				Type:     apps.Web,
				Port:     3000,
				Root:     "backend",
				Replicas: 1,
			},
		},
		{
			name:     "nested root path",
			formData: "name=api&repo=https://github.com/org/monorepo&branch=main&type=web&port=5000&root=services/api/v1",
			wantApp: apps.App{
				Name:     "api",
				Repo:     "https://github.com/org/monorepo",
				Branch:   "main",
				Type:     apps.Web,
				Port:     5000,
				Root:     "services/api/v1",
				Replicas: 1,
			},
		},
		{
			name:     "invalid port falls back to default",
			formData: "name=app2&repo=https://github.com/u/r&branch=main&type=worker&port=invalid&root=src",
			wantApp: apps.App{
				Name:     "app2",
				Repo:     "https://github.com/u/r",
				Branch:   "main",
				Type:     apps.Worker,
				Port:     8080,
				Root:     "src",
				Replicas: 1,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/apps/new", strings.NewReader(tt.formData))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.ParseForm()

			got := parseAppForm(req)

			if got.Name != tt.wantApp.Name {
				t.Errorf("Name = %q, want %q", got.Name, tt.wantApp.Name)
			}
			if got.Repo != tt.wantApp.Repo {
				t.Errorf("Repo = %q, want %q", got.Repo, tt.wantApp.Repo)
			}
			if got.Branch != tt.wantApp.Branch {
				t.Errorf("Branch = %q, want %q", got.Branch, tt.wantApp.Branch)
			}
			if got.Type != tt.wantApp.Type {
				t.Errorf("Type = %q, want %q", got.Type, tt.wantApp.Type)
			}
			if got.Port != tt.wantApp.Port {
				t.Errorf("Port = %d, want %d", got.Port, tt.wantApp.Port)
			}
			if got.Root != tt.wantApp.Root {
				t.Errorf("Root = %q, want %q", got.Root, tt.wantApp.Root)
			}
		})
	}
}

func TestFailErrorHandling(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantStatus int
	}{
		{"bad request", errBadRequest, http.StatusBadRequest},
		{"not found", apps.ErrNotFound, http.StatusNotFound},
		{"exists", apps.ErrExists, http.StatusConflict},
		{"not deployed", apps.ErrNotDeployed, http.StatusConflict},
		{"generic error", context.DeadlineExceeded, http.StatusInternalServerError},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			fail(rec, tt.err)

			if rec.Code != tt.wantStatus {
				t.Errorf("Status: got %d, want %d", rec.Code, tt.wantStatus)
			}
		})
	}
}

func TestRenderTemplate(t *testing.T) {
	tmpl := template.Must(template.New("test").Parse(`
		{{define "layout"}}
		<html><body>{{template "content" .}}</body></html>
		{{end}}
		{{define "content"}}Hello {{.Name}}{{end}}
	`))

	rec := httptest.NewRecorder()
	render(rec, http.StatusOK, tmpl, map[string]string{"Name": "World"})

	if rec.Code != http.StatusOK {
		t.Errorf("Status: got %d, want %d", rec.Code, http.StatusOK)
	}

	if contentType := rec.Header().Get("Content-Type"); contentType != "text/html; charset=utf-8" {
		t.Errorf("Content-Type: got %s, want text/html; charset=utf-8", contentType)
	}

	body := rec.Body.String()
	if !strings.Contains(body, "Hello World") {
		t.Errorf("Body should contain 'Hello World', got: %s", body)
	}
}

func TestMaxBytesHandler(t *testing.T) {
	server := &Server{
		Config: apps.Config{
			WebhookSecret: "test-secret",
		},
	}

	// Create a payload larger than maxBodyBytes (1 MB)
	largePayload := bytes.Repeat([]byte("a"), maxBodyBytes+1)

	req := httptest.NewRequest("POST", "/webhook/github", bytes.NewReader(largePayload))
	req.Header.Set("X-GitHub-Event", "push")

	rec := httptest.NewRecorder()
	handler := server.Handler()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("Large payload: got status %d, want %d", rec.Code, http.StatusRequestEntityTooLarge)
	}
}
