package web

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"minirail/internal/apps"
	"minirail/internal/build"
	"minirail/internal/caddy"
	"minirail/internal/docker"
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
		throttle.overflowAt = time.Time{}
		throttle.reserve("client-" + strconv.Itoa(i))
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
		throttle.reserve("client-" + strconv.Itoa(i))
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

func TestWebhookFailedDeliveryCanBeRetriedAndNonHeadPushIsIgnored(t *testing.T) {
	store, err := storage.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := apps.App{Name: "site", Repo: "https://github.com/o/r", Branch: "main", Type: apps.Web, Port: 80, Replicas: 1}
	if err := store.SaveApp(app); err != nil {
		t.Fatal(err)
	}
	server := &Server{Config: apps.Config{WebhookSecret: "s"}, Store: store,
		ResolveBranchHead: func(context.Context, string, string) (string, error) { return strings.Repeat("b", 40), nil }}
	sha := strings.Repeat("a", 40)
	holdAppLockSoUnexpectedDeployCannotReachNilBuilder(t, server)

	if rec := signedPush(server, "d1", `{"ref":"refs/heads/main","after":"nothex"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad payload: got %d", rec.Code)
	}
	if server.deliveries.seenBefore("d1") {
		t.Error("failed delivery was recorded")
	}

	nonHead := `{"ref":"refs/heads/main","after":"` + sha + `","repository":{"html_url":"https://github.com/o/r"}}`
	if rec := signedPush(server, "d2", nonHead); rec.Code != http.StatusNoContent {
		t.Errorf("non-head push: got %d, want 204", rec.Code)
	}
	if !server.deliveries.seenBefore("d2") {
		t.Error("handled delivery not recorded")
	}
}

func TestBlockedClientIsRejectedEvenWithCorrectPassword(t *testing.T) {
	server := &Server{Config: apps.Config{AdminPassword: "pw"}}
	for range maxLoginFailures {
		server.loginFailures.reserve("203.0.113.9")
	}
	for i := range maxGlobalLoginFailures {
		server.loginFailures.reserve("client-" + strconv.Itoa(i))
	}
	server.loginFailures.overflowAt = time.Time{}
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

func TestOverCeilingUnknownClientsShareOneAttemptPerSecond(t *testing.T) {
	server := &Server{Config: apps.Config{AdminPassword: "pw"}}
	handler := server.requireAdmin(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	attempt := func(address, password string) int {
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = address
		req.SetBasicAuth("admin", password)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}
	if got := attempt("198.51.100.7:1", "pw"); got != http.StatusOK {
		t.Fatalf("first login: got %d", got)
	}
	for i := range maxGlobalLoginFailures {
		server.loginFailures.reserve("client-" + strconv.Itoa(i))
	}
	server.loginFailures.overflowAt = time.Time{}

	var compared, refused atomic.Int32
	var group sync.WaitGroup
	for i := range 50 {
		group.Add(1)
		go func() {
			defer group.Done()
			switch attempt("[2001:db8:0:"+strconv.Itoa(i)+"::1]:1", "wrong") {
			case http.StatusUnauthorized:
				compared.Add(1)
			case http.StatusTooManyRequests:
				refused.Add(1)
			}
		}()
	}
	group.Wait()
	if compared.Load() != 1 || refused.Load() != 49 {
		t.Errorf("%d guesses reached the password check and %d were refused, want 1 and 49", compared.Load(), refused.Load())
	}
	if got := attempt("203.0.113.50:1", "pw"); got != http.StatusTooManyRequests {
		t.Errorf("refused unknown client with correct password: got %d, want 429", got)
	}
	if got := attempt("198.51.100.7:1", "wrong"); got != http.StatusUnauthorized {
		t.Errorf("known client wrong password: got %d, want 401", got)
	}
	if got := attempt("198.51.100.7:1", "pw"); got != http.StatusOK {
		t.Errorf("known client correct password: got %d, want 200", got)
	}
	server.loginFailures.overflowAt = time.Now().Add(-2 * time.Second)
	if got := attempt("203.0.113.50:1", "pw"); got != http.StatusOK {
		t.Errorf("unknown client after a second: got %d, want 200", got)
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
	holdAppLockSoUnexpectedDeployCannotReachNilBuilder(t, server)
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

func TestLoginThrottleParallelWrongGuessesAreCapped(t *testing.T) {
	server := &Server{Config: apps.Config{AdminPassword: "pw"}}
	handler := server.requireAdmin(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	var tooMany atomic.Int32
	var group sync.WaitGroup
	for range 50 {
		group.Add(1)
		go func() {
			defer group.Done()
			req := httptest.NewRequest("GET", "/", nil)
			req.RemoteAddr = "203.0.113.9:1"
			req.SetBasicAuth("admin", "wrong")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code == http.StatusTooManyRequests {
				tooMany.Add(1)
			}
		}()
	}
	group.Wait()
	if got := tooMany.Load(); got < int32(50-maxLoginFailures) {
		t.Errorf("only %d of 50 parallel guesses were refused, want at least %d", got, 50-maxLoginFailures)
	}
}

func TestLoginThrottleNeverEvictsBlockedClients(t *testing.T) {
	var throttle loginThrottle
	for range maxLoginFailures {
		throttle.reserve("attacker")
	}
	for i := range maxTrackedClients {
		throttle.overflowAt = time.Time{}
		throttle.reserve("client-" + strconv.Itoa(i))
	}
	if !throttle.blocked("attacker") {
		t.Error("blocked client was evicted")
	}
}

func TestEnvSaveAttachAndCronRunWaitForTheAppLock(t *testing.T) {
	store, err := storage.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := apps.App{Name: "site", Repo: "https://github.com/o/r", Branch: "main", Type: apps.Web, Port: 80, Replicas: 1}
	if err := store.SaveApp(app); err != nil {
		t.Fatal(err)
	}
	provisionCalls := 0
	server := &Server{Store: store, Provision: func(context.Context, string) (string, error) {
		provisionCalls++
		return "postgres://x", nil
	}}
	unlock, err := server.appLocks.lock(context.Background(), "site")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()

	shortContext := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), 50*time.Millisecond)
	}

	ctx, cancel := shortContext()
	defer cancel()
	request := httptest.NewRequest("POST", "/apps/site/env", strings.NewReader("env=A%3D1")).WithContext(ctx)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.SetPathValue("name", "site")
	recorder := httptest.NewRecorder()
	server.saveEnvHandler(recorder, request)
	if recorder.Code == http.StatusSeeOther {
		t.Error("env save ran while the app lock was held")
	}
	if env, _ := store.GetEnv("site"); len(env) != 0 {
		t.Errorf("env written while locked: %v", env)
	}

	ctx, cancel = shortContext()
	defer cancel()
	if err := server.attachPostgres(ctx, app); !errors.Is(err, context.DeadlineExceeded) || provisionCalls != 0 {
		t.Errorf("attach must wait for the lock: err=%v provisionCalls=%d", err, provisionCalls)
	}

	ctx, cancel = shortContext()
	defer cancel()
	if err := server.runCronNow(ctx, app); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("cron run must wait for the lock: err=%v", err)
	}
}

func holdAppLockSoUnexpectedDeployCannotReachNilBuilder(t *testing.T, server *Server) {
	t.Helper()
	if _, err := server.appLocks.lock(context.Background(), "site"); err != nil {
		t.Fatal(err)
	}
}

func fillWithBlockedClients(throttle *loginThrottle) {
	if throttle.clients == nil {
		throttle.clients = map[string]failureWindow{}
	}
	for i := range maxTrackedClients - len(throttle.clients) {
		throttle.clients["blocked-"+strconv.Itoa(i)] = failureWindow{count: maxLoginFailures, start: time.Now()}
	}
}

func TestLoginThrottleBlockedEntriesSurviveFullTableFlood(t *testing.T) {
	var throttle loginThrottle
	fillWithBlockedClients(&throttle)
	for i := range 20 {
		throttle.overflowAt = time.Time{}
		throttle.reserve("flood-" + strconv.Itoa(i))
	}
	for i := range maxTrackedClients {
		if !throttle.blocked("blocked-" + strconv.Itoa(i)) {
			t.Fatalf("blocked-%d lost its lockout", i)
		}
	}
	if len(throttle.clients) != maxTrackedClients {
		t.Errorf("tracking %d clients, want %d", len(throttle.clients), maxTrackedClients)
	}
}

func TestLoginThrottleKnownClientStillAuthenticatesWhenTableFull(t *testing.T) {
	server := &Server{Config: apps.Config{AdminPassword: "pw"}}
	handler := server.requireAdmin(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	attempt := func(password string) int {
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = "198.51.100.7:1"
		req.SetBasicAuth("admin", password)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}
	if got := attempt("pw"); got != http.StatusOK {
		t.Fatalf("first login: got %d", got)
	}
	fillWithBlockedClients(&server.loginFailures)
	for range 20 {
		server.loginFailures.overflowAt = time.Time{}
		server.loginFailures.reserve("flood")
	}
	if got := attempt("wrong"); got != http.StatusUnauthorized {
		t.Errorf("known client wrong password: got %d, want 401", got)
	}
	if got := attempt("pw"); got != http.StatusOK {
		t.Errorf("known client correct password: got %d, want 200", got)
	}
	for range maxLoginFailures {
		attempt("wrong")
	}
	if got := attempt("pw"); got != http.StatusTooManyRequests {
		t.Errorf("known client keeps its own limit: got %d, want 429", got)
	}
}

func TestLoginThrottleOverflowAllowsOneAttemptPerSecond(t *testing.T) {
	var throttle loginThrottle
	fillWithBlockedClients(&throttle)
	if !throttle.reserve("new-a") {
		t.Fatal("first overflow attempt refused")
	}
	if throttle.reserve("new-b") {
		t.Error("second overflow attempt within a second allowed")
	}
	throttle.overflowAt = time.Now().Add(-2 * time.Second)
	if !throttle.reserve("new-c") {
		t.Error("overflow attempt after a second refused")
	}
	if len(throttle.clients) != maxTrackedClients {
		t.Errorf("overflow clients were tracked: %d entries", len(throttle.clients))
	}
}

func TestLoginThrottleKnownClientsCappedAtSixtyFour(t *testing.T) {
	var throttle loginThrottle
	for i := range maxKnownClients + 10 {
		client := "admin-" + strconv.Itoa(i)
		throttle.reserve(client)
		throttle.refund(client)
	}
	known := 0
	for _, window := range throttle.clients {
		if window.knownSeq != 0 {
			known++
		}
	}
	if known != maxKnownClients {
		t.Errorf("%d known clients, want %d", known, maxKnownClients)
	}
	if throttle.clients["admin-0"].knownSeq != 0 || throttle.clients["admin-73"].knownSeq == 0 {
		t.Error("oldest known did not lose the flag first")
	}
}

func TestLoginThrottleRefundKeepsEarlierFailures(t *testing.T) {
	var throttle loginThrottle
	throttle.reserve("client")
	throttle.reserve("client")
	throttle.refund("client")
	if got := throttle.clients["client"].count; got != 1 {
		t.Errorf("count after refund %d, want 1", got)
	}
	throttle.refund("client")
	if window := throttle.clients["client"]; window.count != 0 || window.knownSeq == 0 {
		t.Errorf("want known entry at zero, got %+v", window)
	}
}

func TestSaveHostsWaitsForTheAppLockAndSkipsMissingAppDeploy(t *testing.T) {
	store, err := storage.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := apps.App{Name: "site", Repo: "https://github.com/o/r", Branch: "main", Root: ".", Type: apps.Web, Port: 80, Replicas: 1}
	if err := store.SaveApp(app); err != nil {
		t.Fatal(err)
	}
	server := &Server{Store: store, Config: apps.Config{Domain: "example.com"}}
	unlock, err := server.appLocks.lock(context.Background(), "site")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	request := httptest.NewRequest("POST", "/apps/site/hosts", strings.NewReader("hosts=a.example.org")).WithContext(ctx)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.SetPathValue("name", "site")
	recorder := httptest.NewRecorder()
	server.saveHostsHandler(recorder, request)
	unlock()
	if recorder.Code == http.StatusSeeOther {
		t.Error("hosts saved while the app lock was held")
	}
	if saved, _ := store.GetApp("site"); len(saved.Hosts) != 0 {
		t.Errorf("hosts written while locked: %v", saved.Hosts)
	}

	if err := store.DeleteApp("site"); err != nil {
		t.Fatal(err)
	}
	server.deployBackgroundWithSHA(app, "0123456789abcdef0123456789abcdef01234567")
}

func TestDeployTimeoutOutlastsBuildTimeout(t *testing.T) {
	if deployTimeout <= build.BuildTimeout {
		t.Fatalf("deployTimeout %s must exceed build.BuildTimeout %s", deployTimeout, build.BuildTimeout)
	}
	if deployLockWait < deployTimeout {
		t.Fatalf("deployLockWait %s must cover a full deploy %s", deployLockWait, deployTimeout)
	}
}

func TestLoginThrottleFullTableOnlyScansForTheSlotWinner(t *testing.T) {
	throttle := loginThrottle{clients: map[string]failureWindow{}}
	for i := range maxTrackedClients {
		throttle.clients["stale-"+strconv.Itoa(i)] = failureWindow{count: 1, start: time.Now().Add(-2 * loginFailureWindow)}
	}
	throttle.overflowAt = time.Now()
	if throttle.reserve("new-a") {
		t.Fatal("request inside the overflow second allowed")
	}
	if len(throttle.clients) != maxTrackedClients {
		t.Errorf("table scanned and evicted by a request that lost the slot: %d entries", len(throttle.clients))
	}
	throttle.overflowAt = time.Time{}
	if !throttle.reserve("new-b") {
		t.Fatal("slot winner refused")
	}
	if _, tracked := throttle.clients["new-b"]; !tracked {
		t.Error("slot winner not tracked after eviction freed room")
	}
}

func TestRemoveKeepsTheAppWhenContainerOrRouteRemovalFails(t *testing.T) {
	store, err := storage.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := apps.App{Name: "site", Repo: "https://github.com/o/r", Branch: "main", Root: ".", Type: apps.Web, Port: 80, Replicas: 1}
	if err := store.SaveApp(app); err != nil {
		t.Fatal(err)
	}
	caddyStatus := http.StatusOK
	caddyStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if caddyStatus != http.StatusOK {
			http.Error(w, "boom", caddyStatus)
			return
		}
		w.Write([]byte("[]"))
	}))
	defer caddyStub.Close()
	binDir := t.TempDir()
	t.Setenv("PATH", binDir)
	dockerPath := filepath.Join(binDir, "docker")
	server := &Server{Store: store, DockerCLI: &docker.CLI{}, CaddyClient: caddy.NewClient(caddyStub.URL)}
	attemptRemove := func() int {
		request := httptest.NewRequest("POST", "/apps/site/delete", nil)
		request.SetPathValue("name", "site")
		recorder := httptest.NewRecorder()
		server.remove(recorder, request)
		return recorder.Code
	}

	os.WriteFile(dockerPath, []byte("#!/bin/sh\nexit 1\n"), 0o755)
	if code := attemptRemove(); code != http.StatusInternalServerError {
		t.Errorf("container removal failure: got %d, want 500", code)
	}
	if _, err := store.GetApp("site"); err != nil {
		t.Errorf("app record lost after container removal failure: %v", err)
	}

	os.WriteFile(dockerPath, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	caddyStatus = http.StatusInternalServerError
	if code := attemptRemove(); code != http.StatusInternalServerError {
		t.Errorf("route removal failure: got %d, want 500", code)
	}
	if _, err := store.GetApp("site"); err != nil {
		t.Errorf("app record lost after route removal failure: %v", err)
	}

	caddyStatus = http.StatusOK
	if code := attemptRemove(); code != http.StatusSeeOther {
		t.Errorf("clean removal: got %d, want 303", code)
	}
	if _, err := store.GetApp("site"); err == nil {
		t.Error("app record kept after a clean removal")
	}
}

func TestRemoveFinishesAfterTheTabCloses(t *testing.T) {
	store, err := storage.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveApp(apps.App{Name: "site", Type: apps.Web}); err != nil {
		t.Fatal(err)
	}
	tab, closeTab := context.WithCancel(context.Background())
	defer closeTab()
	caddyStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		closeTab()
		time.Sleep(50 * time.Millisecond) // a request tied to the tab gives up now
		w.Write([]byte("[]"))
	}))
	defer caddyStub.Close()
	binDir := t.TempDir()
	os.WriteFile(filepath.Join(binDir, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	t.Setenv("PATH", binDir)
	server := &Server{Store: store, DockerCLI: &docker.CLI{}, CaddyClient: caddy.NewClient(caddyStub.URL)}

	request := httptest.NewRequest("POST", "/apps/site/delete", nil).WithContext(tab)
	request.SetPathValue("name", "site")
	recorder := httptest.NewRecorder()
	server.remove(recorder, request)
	if _, err := store.GetApp("site"); err == nil {
		t.Errorf("a closed tab left the app half deleted: status %d: %s", recorder.Code, recorder.Body)
	}
}

func TestSaveResourcesStoresAValidProjectOnly(t *testing.T) {
	store, err := storage.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveApp(apps.App{Name: "site", Repo: "https://github.com/o/r", Branch: "main", Root: ".", Type: apps.Web, Port: 80, Replicas: 1}); err != nil {
		t.Fatal(err)
	}
	server := &Server{Store: store, Config: apps.Config{Domain: "example.com"}}
	saveProject := func(project string) int {
		request := httptest.NewRequest("POST", "/apps/site/resources", strings.NewReader("memory=&volumes=&project="+project))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.SetPathValue("name", "site")
		recorder := httptest.NewRecorder()
		server.saveResourcesHandler(recorder, request)
		return recorder.Code
	}
	if code := saveProject("+shop+"); code != http.StatusSeeOther {
		t.Fatalf("valid project: status %d", code)
	}
	if saved, _ := store.GetApp("site"); saved.Project != "shop" {
		t.Fatalf("project = %q, want shop", saved.Project)
	}
	if code := saveProject("..%2Fminirail"); code != http.StatusBadRequest {
		t.Fatalf("invalid project: status %d, want 400", code)
	}
	if saved, _ := store.GetApp("site"); saved.Project != "shop" {
		t.Fatalf("invalid project overwrote the stored one: %q", saved.Project)
	}
}
