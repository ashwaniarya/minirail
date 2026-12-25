package web

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"minirail/internal/apps"
	"minirail/internal/build"
	"minirail/internal/caddy"
	"minirail/internal/docker"
	"minirail/internal/storage"
)

const maxBodyBytes = 1 << 20

// How many times to re-push routes if Caddy is still starting.
const (
	routeRestoreAttempts = 5
	routeRestorePause    = 2 * time.Second
)

const (
	maxLoginFailures        = 5
	loginFailureWindow      = 15 * time.Minute
	maxTrackedClients       = 10000
	maxKnownClients         = 64
	maxGlobalLoginFailures  = 200
	maxRememberedDeliveries = 1024
	deployTimeout           = build.BuildTimeout + 2*time.Minute
	deployLockWait          = deployTimeout
)

const dashboardCSPFormat = "default-src 'none'; script-src 'nonce-%s'; style-src 'unsafe-inline'; connect-src 'self'; img-src 'self' data:; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"

type nonceKey struct{}

var errBadRequest = errors.New("bad request")

//go:embed templates
var templateFiles embed.FS

var templateFuncs = template.FuncMap{
	"short": shortSHA,
	"nonce": func() string { return "" },
	"buildStatus": func(record *build.BuildRecord) string {
		if record == nil {
			return "unknown"
		}
		return build.Status(record)
	},
}

func page(name string) *template.Template {
	return template.Must(template.New(name).Funcs(templateFuncs).ParseFS(templateFiles, "templates/layout.html", "templates/"+name+".html"))
}

// Server is the HTTP server for Docker-based minirail.
type Server struct {
	Config      apps.Config
	Store       *storage.FileStore
	Builder     *build.Builder
	DockerCLI   *docker.CLI
	CaddyClient *caddy.Client
	HSTS        bool
	Provision   func(ctx context.Context, appName string) (string, error)

	loginFailures     loginThrottle
	deliveries        deliveryLog
	appLocks          keyedMutex
	deployQueue       deployQueue
	ResolveBranchHead func(ctx context.Context, repo, branch string) (string, error)
	appsMu            sync.Mutex
	restarts          sync.RWMutex // read-locked by every running container start
}

type keyedMutex struct {
	mu    sync.Mutex
	locks map[string]chan struct{}
}

func (k *keyedMutex) lock(ctx context.Context, key string) (unlock func(), err error) {
	k.mu.Lock()
	if k.locks == nil {
		k.locks = map[string]chan struct{}{}
	}
	slot := k.locks[key]
	if slot == nil {
		slot = make(chan struct{}, 1)
		k.locks[key] = slot
	}
	k.mu.Unlock()
	select {
	case slot <- struct{}{}:
		if ctx.Err() != nil {
			<-slot
			return nil, ctx.Err()
		}
		return func() { <-slot }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (k *keyedMutex) isHeld(key string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.locks[key]) > 0
}

type pendingDeploy struct{ cancel context.CancelFunc }

// deployQueue keeps one waiting deploy per app; a newer one cancels the older.
type deployQueue struct {
	mu      sync.Mutex
	pending map[string]*pendingDeploy
}

func (q *deployQueue) enqueue(app string, cancel context.CancelFunc) *pendingDeploy {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.pending == nil {
		q.pending = map[string]*pendingDeploy{}
	}
	if older := q.pending[app]; older != nil {
		older.cancel()
	}
	entry := &pendingDeploy{cancel: cancel}
	q.pending[app] = entry
	return entry
}

func (q *deployQueue) dequeue(app string, entry *pendingDeploy) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.pending[app] == entry {
		delete(q.pending, app)
	}
}

type failureWindow struct {
	count    int
	start    time.Time
	knownSeq uint64
}

type loginThrottle struct {
	mu         sync.Mutex
	clients    map[string]failureWindow
	global     failureWindow
	knownSeq   uint64
	overflowAt time.Time
}

func (t *loginThrottle) overCeiling() bool {
	return time.Since(t.global.start) <= loginFailureWindow && t.global.count >= maxGlobalLoginFailures
}

func (t *loginThrottle) expire(client string, window failureWindow) failureWindow {
	if time.Since(window.start) <= loginFailureWindow {
		return window
	}
	if window.knownSeq == 0 {
		delete(t.clients, client)
		return failureWindow{}
	}
	window = failureWindow{knownSeq: window.knownSeq}
	t.clients[client] = window
	return window
}

func (t *loginThrottle) blocked(client string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	window, ok := t.clients[client]
	if ok {
		window = t.expire(client, window)
	}
	return window.count >= maxLoginFailures
}

func (t *loginThrottle) reserve(client string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.clients == nil {
		t.clients = map[string]failureWindow{}
	}
	window, tracked := t.clients[client]
	if tracked {
		window = t.expire(client, window)
		_, tracked = t.clients[client]
	}
	if tracked && window.count >= maxLoginFailures {
		return false
	}
	full := !tracked && len(t.clients) >= maxTrackedClients
	if full || (window.knownSeq == 0 && t.overCeiling()) {
		if time.Since(t.overflowAt) < time.Second {
			return false
		}
		t.overflowAt = time.Now()
	}
	untracked := full && !t.evict()
	if !untracked {
		if window.count == 0 {
			window.start = time.Now()
		}
		window.count++
		t.clients[client] = window
	}
	if t.global.count == 0 || time.Since(t.global.start) > loginFailureWindow {
		t.global = failureWindow{start: time.Now()}
	}
	t.global.count++
	return true
}

// Blocked and known entries are never evicted; with no room left or above the global ceiling, clients that are not known share one attempt per second, which hard-bounds guessing.
func (t *loginThrottle) evict() bool {
	var oldestClient string
	var oldestStart time.Time
	for client, window := range t.clients {
		if window.knownSeq != 0 {
			continue
		}
		if time.Since(window.start) > loginFailureWindow {
			delete(t.clients, client)
			continue
		}
		if window.count < maxLoginFailures && (oldestClient == "" || window.start.Before(oldestStart)) {
			oldestClient, oldestStart = client, window.start
		}
	}
	if len(t.clients) >= maxTrackedClients && oldestClient != "" {
		delete(t.clients, oldestClient)
	}
	return len(t.clients) < maxTrackedClients
}

func (t *loginThrottle) refund(client string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if window, ok := t.clients[client]; ok {
		newlyKnown := window.knownSeq == 0
		t.knownSeq++
		window.knownSeq = t.knownSeq
		if window.count > 0 {
			window.count--
		}
		t.clients[client] = window
		if newlyKnown {
			t.trimKnown()
		}
	}
	if t.global.count > 0 {
		t.global.count--
	}
}

func (t *loginThrottle) trimKnown() {
	known, oldestClient := 0, ""
	var oldestSeq uint64
	for client, window := range t.clients {
		if window.knownSeq == 0 {
			continue
		}
		known++
		if oldestClient == "" || window.knownSeq < oldestSeq {
			oldestClient, oldestSeq = client, window.knownSeq
		}
	}
	if known > maxKnownClients {
		window := t.clients[oldestClient]
		window.knownSeq = 0
		t.clients[oldestClient] = window
	}
}

type deliveryLog struct {
	mu    sync.Mutex
	seen  map[string]bool
	order []string
}

func (d *deliveryLog) seenBefore(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.seen[id]
}

func (d *deliveryLog) remember(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.seen[id] {
		return
	}
	if d.seen == nil {
		d.seen = map[string]bool{}
	}
	if len(d.order) >= maxRememberedDeliveries {
		delete(d.seen, d.order[0])
		d.order = d.order[1:]
	}
	d.seen[id] = true
	d.order = append(d.order, id)
}

// X-Forwarded-For is honoured only from a loopback or configured trusted proxy peer, which appends the real client last.
func clientIP(r *http.Request, trustedProxies []net.IP) string {
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		peer = r.RemoteAddr
	}
	address := net.ParseIP(peer)
	if address != nil && (address.IsLoopback() || slices.ContainsFunc(trustedProxies, address.Equal)) {
		if forwarded := r.Header.Get("X-Forwarded-For"); forwarded != "" {
			parts := strings.Split(forwarded, ",")
			if client := net.ParseIP(strings.TrimSpace(parts[len(parts)-1])); client != nil {
				address = client
			}
		}
	}
	if address == nil {
		return peer
	}
	if address.To4() == nil {
		return address.Mask(net.CIDRMask(64, 128)).String()
	}
	return address.String()
}

func isCrossSiteWrite(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
		return site != "same-origin" && site != "none"
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		parsed, err := url.Parse(origin)
		return err != nil || parsed.Host != r.Host
	}
	return false
}

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler {
	dashboard := http.NewServeMux()
	dashboard.HandleFunc("GET /{$}", s.index)
	dashboard.HandleFunc("GET /apps/new", s.newForm)
	dashboard.HandleFunc("POST /apps/new", s.create)
	dashboard.HandleFunc("GET /apps/{name}", s.detail)
	dashboard.HandleFunc("POST /apps/{name}/env", s.saveEnvHandler)
	dashboard.HandleFunc("POST /apps/{name}/hosts", s.saveHostsHandler)
	dashboard.HandleFunc("POST /apps/{name}/resources", s.saveResourcesHandler)
	dashboard.HandleFunc("POST /apps/{name}/deploy", s.deployHandler)
	dashboard.HandleFunc("POST /apps/{name}/run", s.appAction(s.runCronNow))
	dashboard.HandleFunc("POST /apps/{name}/delete", s.remove)
	dashboard.HandleFunc("GET /apps/{name}/logs", s.logs)
	dashboard.HandleFunc("POST /apps/{name}/attach/postgres", s.appAction(s.attachPostgres))

	root := http.NewServeMux()
	root.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	root.HandleFunc("POST /webhook/github", s.webhook)
	root.Handle("/", s.requireAdmin(dashboard))

	return http.MaxBytesHandler(root, maxBodyBytes)
}

func (s *Server) requireAdmin(next http.Handler) http.Handler {
	want := sha256.Sum256([]byte("admin:" + s.Config.AdminPassword))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := w.Header()
		header.Set("X-Frame-Options", "DENY")
		header.Set("X-Content-Type-Options", "nosniff")
		header.Set("Referrer-Policy", "no-referrer")
		if s.HSTS {
			header.Set("Strict-Transport-Security", caddy.HSTSHeaderValue)
		}
		nonce := newNonce()
		header.Set("Content-Security-Policy", fmt.Sprintf(dashboardCSPFormat, nonce))
		r = r.WithContext(context.WithValue(r.Context(), nonceKey{}, nonce))

		client := clientIP(r, s.Config.TrustedProxies)
		if s.loginFailures.blocked(client) {
			http.Error(w, "too many failed logins, try again later", http.StatusTooManyRequests)
			return
		}
		user, password, hasCredentials := r.BasicAuth()
		reserved := false
		if hasCredentials {
			if reserved = s.loginFailures.reserve(client); !reserved {
				http.Error(w, "too many failed logins, try again later", http.StatusTooManyRequests)
				return
			}
		}
		got := sha256.Sum256([]byte(user + ":" + password))
		if subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			header.Set("WWW-Authenticate", `Basic realm="minirail", charset="UTF-8"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if reserved {
			s.loginFailures.refund(client)
		}
		if isCrossSiteWrite(r) {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func newNonce() string {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		panic(err)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func (s *Server) validateApp(app apps.App) error {
	if err := app.Validate(); err != nil {
		return err
	}
	allApps, err := s.Store.ListApps()
	if err != nil {
		return err
	}
	if err := app.CheckVolumesFree(allApps); err != nil {
		return err
	}
	return app.CheckHostsFree(s.Config.Domain, allApps)
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	allApps, err := s.Store.ListApps()
	if err != nil {
		fail(w, err)
		return
	}

	type appRow struct {
		apps.App
		URL          string
		BuildStatus  string
		LastBuildSHA string
	}

	rows := make([]appRow, 0, len(allApps))
	for _, app := range allApps {
		row := appRow{App: app}

		if app.Type == apps.Web {
			row.URL = s.Config.Scheme + "://" + apps.Host(app.Name, s.Config.Domain)
		}

		builds := s.Builder.ListBuilds(app.Name)
		if len(builds) > 0 {
			row.BuildStatus = build.Status(builds[0])
			row.LastBuildSHA = builds[0].SHA
		}

		rows = append(rows, row)
	}

	render(w, r, http.StatusOK, page("index"), rows)
}

func (s *Server) newForm(w http.ResponseWriter, r *http.Request) {
	render(w, r, http.StatusOK, page("new"), nil)
}

func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		fail(w, fmt.Errorf("%w: %v", errBadRequest, err))
		return
	}

	app := parseAppForm(r)
	s.appsMu.Lock()
	defer s.appsMu.Unlock()
	if err := s.validateApp(app); err != nil {
		fail(w, fmt.Errorf("%w: %v", errBadRequest, err))
		return
	}

	// Check if app already exists
	if _, err := s.Store.GetApp(app.Name); err == nil {
		fail(w, fmt.Errorf("%w: app %s already exists", apps.ErrExists, app.Name))
		return
	}

	if err := s.Store.SaveApp(app); err != nil {
		fail(w, err)
		return
	}

	http.Redirect(w, r, "/apps/"+app.Name, http.StatusSeeOther)
}

func (s *Server) detail(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	restarting := s.appLocks.isHeld(name)
	app, err := s.Store.GetApp(name)
	if err != nil {
		fail(w, err)
		return
	}

	env, err := s.Store.GetEnv(name)
	if err != nil {
		fail(w, err)
		return
	}

	builds := s.Builder.ListBuilds(name)
	containers, err := s.DockerCLI.ListAppContainerSnapshots(r.Context(), name)
	if err != nil {
		log.Printf("list containers for %s: %v", name, err)
		containers = nil
	}

	volumesPending := app.Image != "" && restarting
	if volumesPending {
		w.Header().Set("Refresh", "3")
	}
	render(w, r, http.StatusOK, page("detail"), map[string]interface{}{
		"App":            app,
		"Env":            apps.FormatEnv(env),
		"URL":            s.appURL(app),
		"Builds":         builds,
		"Containers":     containers,
		"WebhookURL":     fmt.Sprintf("%s://%s/webhook/github", s.Config.Scheme, "console."+s.Config.Domain),
		"VolumesPending": volumesPending,
		"VolumesKept":    r.URL.Query().Get("volumes") == "kept",
	})
}

type actionFunc func(context.Context, apps.App) error

func (s *Server) appAction(action actionFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		app, err := s.Store.GetApp(name)
		if err != nil {
			fail(w, err)
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()

		if err := action(ctx, app); err != nil {
			fail(w, err)
			return
		}

		http.Redirect(w, r, "/apps/"+name, http.StatusSeeOther)
	}
}

func (s *Server) lockedApp(ctx context.Context, name string) (apps.App, func(), error) {
	unlock, err := s.appLocks.lock(ctx, name)
	if err != nil {
		return apps.App{}, nil, fmt.Errorf("wait for app lock: %w", err)
	}
	app, err := s.Store.GetApp(name)
	if err != nil {
		unlock()
		return apps.App{}, nil, err
	}
	return app, unlock, nil
}

func (s *Server) runCronNow(ctx context.Context, app apps.App) error {
	app, unlock, err := s.lockedApp(ctx, app.Name)
	if err != nil {
		return err
	}
	defer unlock()

	if app.Type != apps.Cron {
		return fmt.Errorf("%w: only cron apps can run on demand", errBadRequest)
	}

	if app.DeployedSHA == "" {
		return fmt.Errorf("%w: app not yet deployed", apps.ErrNotDeployed)
	}

	env, err := s.Store.GetEnv(app.Name)
	if err != nil {
		return err
	}

	imageRef := build.DeployedImageRef(s.Config.Registry, app, app.DeployedSHA)

	// Create a one-off container for the cron job
	// This is a simplified version - in production you'd want to track this better
	if err := s.startContainer(ctx, app, imageRef, app.DeployedSHA, env); err != nil {
		return fmt.Errorf("run cron now: %w", err)
	}

	return nil
}

// saveEnvHandler stores the env textarea for an app and, if the app is already
// deployed, recreates its container so the new values are live.
func (s *Server) saveEnvHandler(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := r.ParseForm(); err != nil {
		fail(w, fmt.Errorf("%w: %v", errBadRequest, err))
		return
	}
	env, err := apps.ParseEnv(r.PostFormValue("env"))
	if err != nil {
		fail(w, fmt.Errorf("%w: %v", errBadRequest, err))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	app, unlock, err := s.lockedApp(ctx, name)
	if err != nil {
		fail(w, err)
		return
	}
	defer unlock()
	if err := s.Store.SaveEnv(name, env); err != nil {
		fail(w, err)
		return
	}
	if app.DeployedSHA != "" {
		imageRef := build.DeployedImageRef(s.Config.Registry, app, app.DeployedSHA)
		if err := s.startContainer(ctx, app, imageRef, app.DeployedSHA, env); err != nil {
			fail(w, fmt.Errorf("restart app with new environment: %w", err))
			return
		}
	}
	http.Redirect(w, r, "/apps/"+name, http.StatusSeeOther)
}

// saveHostsHandler replaces a web app's extra hostnames and, if the app is
// already deployed, rewrites its Caddy route.
func (s *Server) saveHostsHandler(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := r.ParseForm(); err != nil {
		fail(w, fmt.Errorf("%w: %v", errBadRequest, err))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	app, unlock, err := s.lockedApp(ctx, name)
	if err != nil {
		fail(w, err)
		return
	}
	defer unlock()
	app, err = s.saveHosts(app, apps.ParseHosts(r.PostFormValue("hosts")))
	if err != nil {
		fail(w, err)
		return
	}
	if app.DeployedSHA != "" {
		containerName := fmt.Sprintf("minirail-%s-web", app.Name)
		if err := s.CaddyClient.AddRoute(ctx, app, s.Config.Domain, containerName, app.Port); err != nil {
			fail(w, fmt.Errorf("update route: %w", err))
			return
		}
	}
	http.Redirect(w, r, "/apps/"+name, http.StatusSeeOther)
}

func (s *Server) saveHosts(app apps.App, hosts []string) (apps.App, error) {
	s.appsMu.Lock()
	defer s.appsMu.Unlock()
	if app.Type != apps.Web {
		return app, fmt.Errorf("%w: only web apps have hostnames", errBadRequest)
	}
	app.Hosts = hosts
	if err := s.validateApp(app); err != nil {
		return app, fmt.Errorf("%w: %v", errBadRequest, err)
	}
	return app, s.Store.SaveApp(app)
}

// saveResourcesHandler stores an app's memory limit, volumes and project. They apply on
// the next Deploy or Environment save, which recreate the container.
func (s *Server) saveResourcesHandler(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := r.ParseForm(); err != nil {
		fail(w, fmt.Errorf("%w: %v", errBadRequest, err))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	app, unlock, err := s.lockedApp(ctx, name)
	if err != nil {
		fail(w, err)
		return
	}
	defer unlock()
	app.Memory = strings.ToLower(strings.TrimSpace(r.PostFormValue("memory")))
	app.Project = strings.TrimSpace(r.PostFormValue("project"))
	savedVolumes, typedVolumes := app.Volumes, apps.ParseVolumes(r.PostFormValue("volumes"))
	app.Volumes = typedVolumes
	if app.Image != "" && app.DeployedSHA != "" && !slices.Equal(typedVolumes, savedVolumes) {
		imageRef := build.DeployedImageRef(s.Config.Registry, app, app.DeployedSHA)
		declaredPaths, err := s.DockerCLI.ImageVolumes(ctx, imageRef)
		if err != nil {
			fail(w, fmt.Errorf("check which volumes the image needs: %w", err))
			return
		}
		// A page opened before the first pull lists no volumes, so a missing one is no wish to drop its data.
		app.Volumes = app.WithSavedVolumesFor(declaredPaths, savedVolumes)
	}
	if err := s.saveResources(app); err != nil {
		fail(w, err)
		return
	}
	location := "/apps/" + name
	if len(app.Volumes) > len(typedVolumes) {
		location += "?volumes=kept"
	}
	http.Redirect(w, r, location, http.StatusSeeOther)
}

func (s *Server) saveResources(app apps.App) error {
	s.appsMu.Lock()
	defer s.appsMu.Unlock()
	if err := s.validateApp(app); err != nil {
		return fmt.Errorf("%w: %v", errBadRequest, err)
	}
	return s.Store.SaveApp(app)
}

// deployHandler handles deploy requests by starting background deploy
func (s *Server) deployHandler(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")

	app, err := s.Store.GetApp(name)
	if err != nil {
		fail(w, err)
		return
	}

	log.Printf("Deploy requested for %s", app.Name)

	// Start deploy in background (not bound to HTTP request context)
	go s.deployBackground(app)

	// Return immediately
	http.Redirect(w, r, "/apps/"+name, http.StatusSeeOther)
}

func (s *Server) deployBackground(app apps.App) {
	if app.Image != "" {
		s.deployPulledImage(app.Name)
		return
	}

	// Use background context with generous timeout
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	log.Printf("Starting deploy for %s (repo: %s, branch: %s)", app.Name, app.Repo, app.Branch)

	// Resolve branch to SHA
	resolveSHA := build.LsRemote(s.Config.GitHubToken)
	sha, err := resolveSHA(ctx, app.Repo, app.Branch)
	if err != nil {
		log.Printf("Failed to resolve branch %s: %v", app.Branch, err)
		return
	}

	log.Printf("Resolved %s to SHA %s", app.Branch, shortSHA(sha))

	s.deployBackgroundWithSHA(app, sha)
}

// lockForDeploy waits for the app lock, replaces an older waiting deploy, and
// returns the app as it is stored now.
func (s *Server) lockForDeploy(appName string) (apps.App, func(), error) {
	waitCtx, cancelWait := context.WithTimeout(context.Background(), deployLockWait)
	defer cancelWait()
	entry := s.deployQueue.enqueue(appName, cancelWait)
	defer s.deployQueue.dequeue(appName, entry)
	return s.lockedApp(waitCtx, appName)
}

func (s *Server) deployPulledImage(appName string) {
	app, unlock, err := s.lockForDeploy(appName)
	if err != nil {
		log.Printf("Skipping deploy of %s: %v", appName, err)
		return
	}
	defer unlock()

	ctx, cancel := context.WithTimeout(context.Background(), deployTimeout)
	defer cancel()

	log.Printf("Pulling image %s for %s", app.Image, app.Name)
	startedAt := time.Now()
	digest, err := s.DockerCLI.PullImage(ctx, app.Image)
	if err == nil {
		err = s.deployImage(ctx, app, build.DeployedImageRef(s.Config.Registry, app, digest), digest)
	}
	if failure := s.Builder.RecordImageDeploy(app.Name, digest, startedAt, err); failure != "" {
		log.Printf("Deploy of %s failed: %s", app.Name, failure)
		return
	}
	log.Printf("Deploy succeeded for %s", app.Name)
}

// startContainer is the only caller of CreateContainer: Docker gives a declared volume
// without a saved name a new, empty one on each start.
func (s *Server) startContainer(ctx context.Context, app apps.App, imageRef, sha string, env map[string]string) error {
	s.restarts.RLock()
	defer s.restarts.RUnlock()
	if app.Image != "" {
		var err error
		if app, err = s.saveImageVolumes(ctx, app, imageRef); err != nil {
			return fmt.Errorf("name the image volumes: %w", err)
		}
	}
	if _, err := s.DockerCLI.CreateContainer(ctx, app, imageRef, sha, env); err != nil {
		return err
	}
	s.appsMu.Lock()
	defer s.appsMu.Unlock()
	current, err := s.Store.GetApp(app.Name)
	if err != nil {
		return fmt.Errorf("reload app: %w", err)
	}
	current.DeployedSHA = sha
	return s.Store.SaveApp(current)
}

// FinishRestarts waits for the container starts that are running and holds back new ones for
// good. An app is down between its stop and its start, so minirail may only exit after this.
func (s *Server) FinishRestarts() {
	s.restarts.Lock()
}

func (s *Server) saveImageVolumes(ctx context.Context, app apps.App, imageRef string) (apps.App, error) {
	declaredPaths, err := s.DockerCLI.ImageVolumes(ctx, imageRef)
	if err != nil {
		return app, err
	}
	s.appsMu.Lock()
	defer s.appsMu.Unlock()
	allApps, err := s.Store.ListApps()
	if err != nil {
		return app, err
	}
	volumes := app.WithVolumesFor(declaredPaths, allApps)
	if len(volumes) == len(app.Volumes) {
		return app, nil
	}
	app.Volumes = volumes
	if err := s.validateApp(app); err != nil {
		return app, err
	}
	return app, s.Store.SaveApp(app)
}

func (s *Server) deployBackgroundWithSHA(app apps.App, sha string) {
	current, unlock, err := s.lockForDeploy(app.Name)
	if err != nil {
		log.Printf("Skipping deploy of %s@%s: %v", app.Name, shortSHA(sha), err)
		return
	}
	defer unlock()
	app = current

	ctx, cancel := context.WithTimeout(context.Background(), deployTimeout)
	defer cancel()

	// Trigger build
	if err := s.Builder.TriggerBuild(ctx, app, sha); err != nil {
		log.Printf("Failed to trigger build: %v", err)
		return
	}

	// Wait for build to complete
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			log.Printf("Deploy cancelled: %v", ctx.Err())
			return
		case <-ticker.C:
			record := s.Builder.GetBuildStatus(app.Name, sha)
			if record == nil {
				continue
			}

			switch record.Status {
			case build.StatusSucceeded:
				log.Printf("Build succeeded for %s@%s, deploying...", app.Name, shortSHA(sha))
				// Deploy the built image
				if err := s.deployImage(ctx, app, record.ImageRef, sha); err != nil {
					log.Printf("Deploy failed: %v", err)
				} else {
					log.Printf("Deploy succeeded for %s", app.Name)
				}
				return
			case build.StatusFailed:
				log.Printf("Build failed for %s@%s: %s", app.Name, shortSHA(sha), record.Error)
				return
			}
		}
	}
}

func (s *Server) deployImage(ctx context.Context, app apps.App, imageRef, sha string) error {
	log.Printf("Deploying image %s for %s", imageRef, app.Name)

	env, err := s.Store.GetEnv(app.Name)
	if err != nil {
		return fmt.Errorf("get env: %w", err)
	}

	// Create/update container
	log.Printf("Creating container for %s", app.Name)
	if err := s.startContainer(ctx, app, imageRef, sha, env); err != nil {
		return fmt.Errorf("create container: %w", err)
	}

	log.Printf("Container created successfully")

	// Update Caddy route for web apps using stable container name
	if app.Type == apps.Web {
		containerName := fmt.Sprintf("minirail-%s-web", app.Name)
		log.Printf("Adding Caddy route for %s -> %s:%d", app.Name, containerName, app.Port)
		if err := s.CaddyClient.AddRoute(ctx, app, s.Config.Domain, containerName, app.Port); err != nil {
			log.Printf("Warning: failed to update Caddy route: %v", err)
		} else {
			log.Printf("Caddy route added successfully")
		}
	}

	if err := s.DockerCLI.PruneAppImages(ctx, app, imageRef, app.DeployedSHA); err != nil {
		log.Printf("Warning: failed to prune old images for %s: %v", app.Name, err)
	}
	return nil
}

func (s *Server) attachPostgres(ctx context.Context, app apps.App) error {
	if s.Provision == nil {
		return fmt.Errorf("postgres provisioning not configured")
	}

	app, unlock, err := s.lockedApp(ctx, app.Name)
	if err != nil {
		return err
	}
	defer unlock()

	dbURL, err := s.Provision(ctx, app.Name)
	if err != nil {
		return err
	}

	env, err := s.Store.GetEnv(app.Name)
	if err != nil {
		return err
	}

	env["DATABASE_URL"] = dbURL
	if err := s.Store.SaveEnv(app.Name, env); err != nil {
		return err
	}
	// A running container still has the old environment. Recreate it so
	// DATABASE_URL is live without a second Deploy click.
	if app.DeployedSHA == "" {
		return nil
	}
	imageRef := build.DeployedImageRef(s.Config.Registry, app, app.DeployedSHA)
	if err := s.startContainer(ctx, app, imageRef, app.DeployedSHA, env); err != nil {
		return fmt.Errorf("restart app with DATABASE_URL: %w", err)
	}
	return nil
}

// RestoreRoutes puts each deployed web app back in front of Caddy's catch-all.
// Caddy --resume also reloads its autosaved config. This path covers a start
// where that autosave is missing, so a reboot still routes.
func (s *Server) RestoreRoutes(ctx context.Context) error {
	var lastErr error
	for attempt := 1; attempt <= routeRestoreAttempts; attempt++ {
		lastErr = s.restoreRoutesOnce(ctx)
		if lastErr == nil {
			return nil
		}
		if attempt == routeRestoreAttempts {
			break
		}
		timer := time.NewTimer(routeRestorePause)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return lastErr
}

func (s *Server) restoreRoutesOnce(ctx context.Context) error {
	allApps, err := s.Store.ListApps()
	if err != nil {
		return err
	}
	for _, app := range allApps {
		if app.Type != apps.Web || app.DeployedSHA == "" {
			continue
		}
		containerName := fmt.Sprintf("minirail-%s-web", app.Name)
		if err := s.CaddyClient.AddRoute(ctx, app, s.Config.Domain, containerName, app.Port); err != nil {
			return fmt.Errorf("restore %s: %w", app.Name, err)
		}
	}
	return nil
}

func (s *Server) remove(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")

	lockCtx, cancelLock := context.WithTimeout(r.Context(), time.Minute)
	unlock, err := s.appLocks.lock(lockCtx, name)
	cancelLock()
	if err != nil {
		http.Error(w, "app is busy deploying, try again shortly", http.StatusServiceUnavailable)
		return
	}
	defer unlock()

	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), docker.StopTimeout+30*time.Second)
	defer cancel()

	if err := s.DockerCLI.DeleteAllAppContainers(ctx, name); err != nil {
		fail(w, fmt.Errorf("remove containers: %w", err))
		return
	}

	if err := s.CaddyClient.RemoveRoute(ctx, name); err != nil {
		fail(w, fmt.Errorf("remove route: %w", err))
		return
	}

	// Delete app from store
	if err := s.Store.DeleteApp(name); err != nil {
		fail(w, err)
		return
	}

	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) logs(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")

	if r.URL.Query().Get("source") == "build" {
		builds := s.Builder.ListBuilds(name)
		if len(builds) == 0 {
			http.Error(w, "no builds yet", http.StatusNotFound)
			return
		}
		latest := builds[0]
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprintf(w, "status: %s\nsha: %s\n", latest.Status, latest.SHA)
		if latest.Error != "" {
			fmt.Fprintf(w, "error: %s\n", latest.Error)
		}
		if latest.Log != "" {
			fmt.Fprintf(w, "\n%s\n", latest.Log)
		}
		return
	}

	ctx := r.Context()
	containers, err := s.DockerCLI.ListAppContainers(ctx, name)
	if err != nil {
		fail(w, err)
		return
	}

	if len(containers) == 0 {
		http.Error(w, "no containers found", http.StatusNotFound)
		return
	}

	// Get logs from the first container
	logs, err := s.DockerCLI.GetContainerLogs(ctx, containers[0], false)
	if err != nil {
		fail(w, err)
		return
	}

	w.Header().Set("Content-Type", "text/plain")
	w.Write(logs)
}

func (s *Server) webhook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		if _, tooLarge := err.(*http.MaxBytesError); tooLarge {
			http.Error(w, "payload too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "read body", http.StatusBadRequest)
		return
	}

	if !verifySignature(s.Config.WebhookSecret, body, r.Header.Get("X-Hub-Signature-256")) {
		log.Printf("webhook: bad signature from %s", r.RemoteAddr)
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}

	id := r.Header.Get("X-GitHub-Delivery")
	if id != "" && s.deliveries.seenBefore(id) {
		http.Error(w, "duplicate delivery", http.StatusConflict)
		return
	}

	if s.handleDelivery(w, r, body) && id != "" {
		s.deliveries.remember(id)
	}
}

// handleDelivery reports whether the delivery was handled successfully.
func (s *Server) handleDelivery(w http.ResponseWriter, r *http.Request, body []byte) bool {
	switch r.Header.Get("X-GitHub-Event") {
	case "ping":
		w.WriteHeader(http.StatusOK)
		return true
	case "push":
		// Continue processing
	default:
		w.WriteHeader(http.StatusNoContent)
		return true
	}

	var event pushEvent
	if err := json.Unmarshal(body, &event); err != nil {
		http.Error(w, "invalid push payload", http.StatusBadRequest)
		return false
	}

	branch, isBranch := strings.CutPrefix(event.Ref, "refs/heads/")
	if event.Deleted || !isBranch {
		w.WriteHeader(http.StatusNoContent)
		return true
	}

	if !apps.ValidSHA(event.After) {
		http.Error(w, "invalid after sha", http.StatusBadRequest)
		return false
	}

	allApps, err := s.Store.ListApps()
	if err != nil {
		fail(w, err)
		return false
	}

	repo := apps.NormalizeRepo(event.Repository.HTMLURL)
	matched := 0
	headChecked := false

	for _, app := range allApps {
		if app.Repo != repo || app.Branch != branch {
			continue
		}
		if !headChecked {
			resolve := s.ResolveBranchHead
			if resolve == nil {
				resolve = build.LsRemote(s.Config.GitHubToken)
			}
			ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
			head, err := resolve(ctx, app.Repo, branch)
			cancel()
			if err != nil {
				log.Printf("webhook: cannot resolve %s head: %v", branch, err)
				http.Error(w, "cannot verify branch head", http.StatusBadGateway)
				return false
			}
			if head != event.After {
				log.Printf("webhook: ignoring push to %s@%s: branch head is %s", branch, event.After[:7], shortSHA(head))
				w.WriteHeader(http.StatusNoContent)
				return true
			}
			headChecked = true
		}
		matched++

		log.Printf("webhook: deploying %s from push to %s@%s", app.Name, branch, event.After[:7])

		// Start deploy in background
		go s.deployBackgroundWithSHA(app, event.After)
	}

	if matched == 0 {
		w.WriteHeader(http.StatusNoContent)
		return true
	}

	w.WriteHeader(http.StatusAccepted)
	return true
}

type pushEvent struct {
	Ref        string `json:"ref"`
	After      string `json:"after"`
	Deleted    bool   `json:"deleted"`
	Repository struct {
		HTMLURL string `json:"html_url"`
	} `json:"repository"`
}

func verifySignature(secret string, body []byte, header string) bool {
	signature, found := strings.CutPrefix(header, "sha256=")
	if !found {
		return false
	}
	given, err := hex.DecodeString(signature)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(given, mac.Sum(nil))
}

func shortSHA(sha string) string {
	sha = strings.TrimPrefix(sha, "sha256:")
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func (s *Server) appURL(app apps.App) string {
	if app.Type != apps.Web {
		return ""
	}
	return s.Config.Scheme + "://" + apps.Host(app.Name, s.Config.Domain)
}

func render(w http.ResponseWriter, r *http.Request, status int, tmpl *template.Template, data any) {
	nonce, _ := r.Context().Value(nonceKey{}).(string)
	var body bytes.Buffer
	if err := tmpl.Funcs(template.FuncMap{"nonce": func() string { return nonce }}).ExecuteTemplate(&body, "layout", data); err != nil {
		log.Printf("render %s: %v", tmpl.Name(), err)
		http.Error(w, "render failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	body.WriteTo(w)
}

func fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errBadRequest):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, apps.ErrNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, apps.ErrExists), errors.Is(err, apps.ErrNotDeployed):
		http.Error(w, err.Error(), http.StatusConflict)
	default:
		log.Printf("server error: %v", err)
		http.Error(w, "server error", http.StatusInternalServerError)
	}
}

func parseAppForm(r *http.Request) apps.App {
	port := 8080 // Default
	if portStr := r.FormValue("port"); portStr != "" {
		if p, err := strconv.Atoi(portStr); err == nil && p > 0 {
			port = p
		}
	}

	root := r.FormValue("root")
	if root == "" {
		root = "."
	}

	return apps.App{
		Name:     r.FormValue("name"),
		Repo:     apps.NormalizeRepo(r.FormValue("repo")),
		Branch:   r.FormValue("branch"),
		Type:     apps.Type(r.FormValue("type")),
		Port:     port,
		Root:     root,
		Replicas: 1,
		Hosts:    apps.ParseHosts(r.FormValue("hosts")),
		Memory:   strings.ToLower(strings.TrimSpace(r.FormValue("memory"))),
		Volumes:  apps.ParseVolumes(r.FormValue("volumes")),
		Image:    strings.TrimSpace(r.FormValue("image")),
		Project:  strings.TrimSpace(r.FormValue("project")),
	}
}
