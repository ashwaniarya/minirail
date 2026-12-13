package web

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"minirail/internal/apps"
	"minirail/internal/storage"
)

func TestClientIPTrustsForwardedHeaderOnlyFromProxyPeers(t *testing.T) {
	tests := []struct {
		name, remote, forwarded, want string
	}{
		{"public peer cannot spoof", "203.0.113.9:1", "198.51.100.1", "203.0.113.9"},
		{"loopback proxy", "127.0.0.1:1", "spoofed, 198.51.100.1", "198.51.100.1"},
		{"trusted proxy", "172.18.0.2:1", "198.51.100.1", "198.51.100.1"},
		{"untrusted private peer cannot spoof", "10.0.0.5:1", "198.51.100.1", "10.0.0.5"},
		{"garbage forwarded value", "127.0.0.1:1", "nope", "127.0.0.1"},
		{"ipv6 keyed by /64", "[2001:db8:1:2:aaaa::1]:1", "", "2001:db8:1:2::"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/", nil)
			req.RemoteAddr = tt.remote
			if tt.forwarded != "" {
				req.Header.Set("X-Forwarded-For", tt.forwarded)
			}
			if got := clientIP(req, []net.IP{net.ParseIP("172.18.0.2")}); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestLoginThrottleEvictsOldestInsteadOfWipingAll(t *testing.T) {
	var throttle loginThrottle
	for i := range maxTrackedClients + 5 {
		throttle.recordFailure("client-" + strconv.Itoa(i))
	}
	if len(throttle.clients) != maxTrackedClients {
		t.Errorf("tracking %d clients, want %d", len(throttle.clients), maxTrackedClients)
	}
	if _, kept := throttle.clients["client-"+strconv.Itoa(maxTrackedClients+4)]; !kept {
		t.Error("newest client was dropped")
	}
}

func TestLoginThrottleGlobalCeiling(t *testing.T) {
	var throttle loginThrottle
	for i := range maxGlobalLoginFailures {
		throttle.recordFailure("client-" + strconv.Itoa(i))
	}
	if !throttle.overCeiling() {
		t.Error("ceiling not reported after global failures")
	}
	if throttle.blocked("fresh-client") {
		t.Error("fresh client rejected by global ceiling")
	}
}

func TestRequireAdminCSPUsesFreshNonce(t *testing.T) {
	get := func() string {
		req := httptest.NewRequest("GET", "/", nil)
		req.SetBasicAuth("admin", "pw")
		rec := httptest.NewRecorder()
		newAdminHandler().ServeHTTP(rec, req)
		return rec.Header().Get("Content-Security-Policy")
	}
	first, second := get(), get()
	if !strings.Contains(first, "script-src 'nonce-") || strings.Contains(first, "script-src 'unsafe-inline'") {
		t.Errorf("script-src not nonce based: %s", first)
	}
	if first == second {
		t.Error("nonce reused across requests")
	}
}

func signedPush(server *Server, id, body string) *httptest.ResponseRecorder {
	mac := hmac.New(sha256.New, []byte(server.Config.WebhookSecret))
	mac.Write([]byte(body))
	req := httptest.NewRequest("POST", "/webhook/github", bytes.NewReader([]byte(body)))
	req.Header.Set("X-GitHub-Event", "push")
	req.Header.Set("X-GitHub-Delivery", id)
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	rec := httptest.NewRecorder()
	server.webhook(rec, req)
	return rec
}

func TestWebhookFailedDeliveryCanBeRetriedAndStalePushIsIgnored(t *testing.T) {
	store, err := storage.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	deployedAt := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	app := apps.App{Name: "site", Repo: "https://github.com/o/r", Branch: "main", Type: apps.Web, Port: 80, Replicas: 1, DeployedCommitAt: deployedAt}
	if err := store.SaveApp(app); err != nil {
		t.Fatal(err)
	}
	server := &Server{Config: apps.Config{WebhookSecret: "s"}, Store: store}
	sha := strings.Repeat("a", 40)

	if rec := signedPush(server, "d1", `{"ref":"refs/heads/main","after":"nothex"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad payload: got %d", rec.Code)
	}
	if server.deliveries.seenBefore("d1") {
		t.Error("failed delivery was recorded")
	}

	stale := `{"ref":"refs/heads/main","after":"` + sha + `","repository":{"html_url":"https://github.com/o/r"},"head_commit":{"timestamp":"2026-01-01T00:00:00Z"}}`
	if rec := signedPush(server, "d2", stale); rec.Code != http.StatusNoContent {
		t.Errorf("stale push: got %d, want 204", rec.Code)
	}
	if !server.deliveries.seenBefore("d2") {
		t.Error("handled delivery not recorded")
	}
}

func TestBlockedClientIsRejectedEvenWithCorrectPassword(t *testing.T) {
	server := &Server{Config: apps.Config{AdminPassword: "pw"}, saturationDelay: func(context.Context) error { return nil }}
	for range maxLoginFailures {
		server.loginFailures.recordFailure("203.0.113.9")
	}
	for i := range maxGlobalLoginFailures {
		server.loginFailures.recordFailure("client-" + strconv.Itoa(i))
	}
	handler := server.requireAdmin(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	for address, want := range map[string]int{"203.0.113.9:1": http.StatusTooManyRequests, "198.51.100.1:1": http.StatusOK} {
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = address
		req.SetBasicAuth("admin", "pw")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s: got %d, want %d", address, rec.Code, want)
		}
	}
}

func TestSaturationDelayFiresOnlyOverCeiling(t *testing.T) {
	delays := 0
	server := &Server{Config: apps.Config{AdminPassword: "pw"}, saturationDelay: func(context.Context) error { delays++; return nil }}
	handler := server.requireAdmin(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	attempt := func(password string) {
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = "198.51.100.1:1"
		req.SetBasicAuth("admin", password)
		handler.ServeHTTP(httptest.NewRecorder(), req)
	}
	attempt("pw")
	attempt("wrong")
	if delays != 0 {
		t.Fatalf("delay fired %d times below the ceiling", delays)
	}
	for i := range maxGlobalLoginFailures {
		server.loginFailures.recordFailure("client-" + strconv.Itoa(i))
	}
	attempt("pw")
	attempt("wrong")
	if delays != 2 {
		t.Errorf("delay fired %d times over the ceiling, want 2", delays)
	}
}

func TestWebhookIgnoresPushThatIsNotBranchHead(t *testing.T) {
	store, err := storage.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := apps.App{Name: "site", Repo: "https://github.com/o/r", Branch: "main", Type: apps.Web, Port: 80, Replicas: 1}
	if err := store.SaveApp(app); err != nil {
		t.Fatal(err)
	}
	head := strings.Repeat("b", 40)
	server := &Server{Config: apps.Config{WebhookSecret: "s"}, Store: store,
		ResolveBranchHead: func(context.Context, string, string) (string, error) { return head, nil }}
	push := `{"ref":"refs/heads/main","after":"` + strings.Repeat("a", 40) + `","repository":{"html_url":"https://github.com/o/r"}}`
	if rec := signedPush(server, "d1", push); rec.Code != http.StatusNoContent {
		t.Errorf("non-head push: got %d, want 204", rec.Code)
	}
}

func TestDeployLockWaitIsBoundedAndNewerQueuedDeployReplacesOlder(t *testing.T) {
	var locks keyedMutex
	var queue deployQueue
	unlock, err := locks.lock(context.Background(), "site")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()

	timedOut, cancelTimeout := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancelTimeout()
	if _, err := locks.lock(timedOut, "site"); err == nil {
		t.Fatal("lock wait was not bounded")
	}

	olderCtx, cancelOlder := context.WithCancel(context.Background())
	queue.enqueue("site", cancelOlder)
	_, cancelNewer := context.WithCancel(context.Background())
	queue.enqueue("site", cancelNewer)
	if olderCtx.Err() == nil {
		t.Error("older queued deploy was not cancelled")
	}
}
