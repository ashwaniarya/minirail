package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"time"

	"minirail/internal/apps"
	"minirail/internal/build"
	"minirail/internal/caddy"
	"minirail/internal/docker"
	"minirail/internal/storage"
)

const maxBodyBytes = 1 << 20

var errBadRequest = errors.New("bad request")

//go:embed templates
var templateFiles embed.FS

var templateFuncs = template.FuncMap{
	"short": func(sha string) string {
		if len(sha) > 7 {
			return sha[:7]
		}
		return sha
	},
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
	Provision   func(ctx context.Context, appName string) (string, error)
}

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler {
	dashboard := http.NewServeMux()
	dashboard.HandleFunc("GET /{$}", s.index)
	dashboard.HandleFunc("GET /apps/new", s.newForm)
	dashboard.HandleFunc("POST /apps/new", s.create)
	dashboard.HandleFunc("GET /apps/{name}", s.detail)
	dashboard.HandleFunc("POST /apps/{name}/env", s.appAction(s.saveEnv))
	dashboard.HandleFunc("POST /apps/{name}/deploy", s.appAction(s.deploy))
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
		user, password, _ := r.BasicAuth()
		got := sha256.Sum256([]byte(user + ":" + password))
		if subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="minirail", charset="UTF-8"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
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

	render(w, http.StatusOK, page("index"), map[string]interface{}{
		"Apps": rows,
	})
}

func (s *Server) newForm(w http.ResponseWriter, r *http.Request) {
	render(w, http.StatusOK, page("new"), nil)
}

func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		fail(w, fmt.Errorf("%w: %v", errBadRequest, err))
		return
	}

	app := parseAppForm(r)
	if err := app.Validate(); err != nil {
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

	render(w, http.StatusOK, page("detail"), map[string]interface{}{
		"App":        app,
		"Env":        apps.FormatEnv(env),
		"URL":        s.appURL(app),
		"Builds":     builds,
		"WebhookURL": fmt.Sprintf("%s://%s/webhook/github", s.Config.Scheme, "console."+s.Config.Domain),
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

func (s *Server) saveEnv(ctx context.Context, app apps.App) error {
	// This would be called from a form POST
	return nil
}

func (s *Server) deploy(ctx context.Context, app apps.App) error {
	// Resolve branch to SHA
	resolveSHA := build.LsRemote(s.Config.GitHubToken)
	sha, err := resolveSHA(ctx, app.Repo, app.Branch)
	if err != nil {
		return fmt.Errorf("resolve branch: %w", err)
	}

	// Trigger build
	if err := s.Builder.TriggerBuild(ctx, app, sha); err != nil {
		return fmt.Errorf("trigger build: %w", err)
	}

	// Wait for build to complete (with timeout)
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	timeout := time.After(5 * time.Minute)

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timeout:
			return fmt.Errorf("build timeout")
		case <-ticker.C:
			record := s.Builder.GetBuildStatus(app.Name, sha)
			if record == nil {
				continue
			}

			switch record.Status {
			case build.StatusSucceeded:
				// Deploy the built image
				return s.deployImage(ctx, app, record.ImageRef, sha)
			case build.StatusFailed:
				return fmt.Errorf("build failed: %s", record.Error)
			}
		}
	}
}

func (s *Server) deployImage(ctx context.Context, app apps.App, imageRef, sha string) error {
	env, err := s.Store.GetEnv(app.Name)
	if err != nil {
		return err
	}

	// Create/update container
	containerID, err := s.DockerCLI.CreateContainer(ctx, app, imageRef, sha, env)
	if err != nil {
		return fmt.Errorf("create container: %w", err)
	}

	// Update Caddy route for web apps
	if app.Type == apps.Web {
		containerIP, err := s.DockerCLI.GetContainerIP(ctx, containerID)
		if err != nil {
			return fmt.Errorf("get container IP: %w", err)
		}

		if err := s.CaddyClient.AddRoute(ctx, app, s.Config.Domain, containerIP, app.Port); err != nil {
			log.Printf("Warning: failed to update Caddy route: %v", err)
		}
	}

	// Update app with deployed SHA
	app.DeployedSHA = sha
	return s.Store.SaveApp(app)
}

func (s *Server) attachPostgres(ctx context.Context, app apps.App) error {
	if s.Provision == nil {
		return fmt.Errorf("postgres provisioning not configured")
	}

	dbURL, err := s.Provision(ctx, app.Name)
	if err != nil {
		return err
	}

	env, err := s.Store.GetEnv(app.Name)
	if err != nil {
		return err
	}

	env["DATABASE_URL"] = dbURL
	return s.Store.SaveEnv(app.Name, env)
}

func (s *Server) remove(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	// Remove containers
	if err := s.DockerCLI.DeleteAllAppContainers(ctx, name); err != nil {
		log.Printf("Warning: failed to delete containers: %v", err)
	}

	// Remove Caddy route
	if err := s.CaddyClient.RemoveRoute(ctx, name); err != nil {
		log.Printf("Warning: failed to remove Caddy route: %v", err)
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
	// GitHub webhook handler - simplified for now
	w.WriteHeader(http.StatusOK)
}

func (s *Server) appURL(app apps.App) string {
	if app.Type != apps.Web {
		return ""
	}
	return s.Config.Scheme + "://" + apps.Host(app.Name, s.Config.Domain)
}

func render(w http.ResponseWriter, status int, tmpl *template.Template, data any) {
	var body bytes.Buffer
	if err := tmpl.ExecuteTemplate(&body, "layout", data); err != nil {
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
		http.Error(w, "server error: "+err.Error(), http.StatusInternalServerError)
	}
}

func parseAppForm(r *http.Request) apps.App {
	return apps.App{
		Name:     r.FormValue("name"),
		Repo:     apps.NormalizeRepo(r.FormValue("repo")),
		Branch:   r.FormValue("branch"),
		Type:     apps.Type(r.FormValue("type")),
		Port:     8080, // Default
		Root:     ".",
		Replicas: 1,
	}
}
