package web

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"minirail/internal/apps"
	"minirail/internal/build"
	"minirail/internal/caddy"
	"minirail/internal/docker"
	"minirail/internal/storage"
)

// imageAppServer stores a postgres:17 app and puts a fake docker, the only program on PATH,
// behind the server. The returned function hands over the docker calls made since the last time.
func imageAppServer(t *testing.T, pullReply string) (*Server, apps.App, func() string) {
	t.Helper()
	store, err := storage.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := apps.App{Name: "db", Image: "postgres:17", Root: ".", Type: apps.Worker, Port: 8080, Replicas: 1}
	if err := store.SaveApp(app); err != nil {
		t.Fatal(err)
	}
	caddyStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("[]")) }))
	t.Cleanup(caddyStub.Close)
	builder, err := build.NewBuilder("", "", "", "hunter2", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	binDir := t.TempDir()
	callLog := filepath.Join(binDir, "calls")
	fakeDocker := `#!/bin/sh
echo "$*" >> '` + callLog + `'
case "$*" in
pull*) ` + pullReply + ` ;;
"image inspect"*) echo '{"/var/lib/postgresql/data":{}}' ;;
*service=caddy*) echo minirail-caddy ;;
esac
`
	if err := os.WriteFile(filepath.Join(binDir, "docker"), []byte(fakeDocker), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	takeDockerCalls := func() string {
		calls, _ := os.ReadFile(callLog)
		os.Remove(callLog)
		return string(calls)
	}
	return &Server{Store: store, Builder: builder, DockerCLI: &docker.CLI{}, CaddyClient: caddy.NewClient(caddyStub.URL)}, app, takeDockerCalls
}

func detailPage(t *testing.T, server *Server, appName string) string {
	t.Helper()
	return openPage(t, server, appName, "/apps/"+appName).Body.String()
}

func openPage(t *testing.T, server *Server, appName, location string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest("GET", location, nil)
	request.SetPathValue("name", appName)
	recorder := httptest.NewRecorder()
	server.detail(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("detail page: status %d: %s", recorder.Code, recorder.Body)
	}
	return recorder
}

func postForm(handler http.HandlerFunc, appName, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest("POST", "/", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.SetPathValue("name", appName)
	recorder := httptest.NewRecorder()
	handler(recorder, request)
	return recorder
}

func waitUntil(t *testing.T, event string, happened func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !happened(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", event)
		}
	}
}

func TestImageAppDeployPullsAndPinsTheDigest(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	server, app, takeDockerCalls := imageAppServer(t, "echo 'Digest: "+digest+"'")

	server.deployBackground(app)
	calls := takeDockerCalls()
	if !strings.Contains(calls, "pull postgres:17\n") || !strings.Contains(calls, " postgres:17@"+digest) || strings.Contains(calls, "build") {
		t.Errorf("deploy must pull the tag and run the digest, docker calls:\n%s", calls)
	}
	if deployed, _ := server.Store.GetApp("db"); deployed.DeployedSHA != digest {
		t.Errorf("DeployedSHA = %q, want the digest", deployed.DeployedSHA)
	}
	if page := detailPage(t, server, "db"); !strings.Contains(page, "<td>aaaaaaa</td><td>succeeded</td>") {
		t.Errorf("app page does not list the pull: %s", page)
	}

	if saved := postForm(server.saveEnvHandler, "db", "env=A%3D1"); saved.Code != http.StatusSeeOther {
		t.Fatalf("env save: status %d: %s", saved.Code, saved.Body)
	}
	calls = takeDockerCalls()
	if strings.Contains(calls, "pull ") || !strings.Contains(calls, " postgres:17@"+digest) {
		t.Errorf("env save must reuse the deployed digest, docker calls:\n%s", calls)
	}
}

func TestCreateFormMakesAnImageAppInAProject(t *testing.T) {
	store, err := storage.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	server := &Server{Store: store, Builder: &build.Builder{}, DockerCLI: &docker.CLI{}, Config: apps.Config{Domain: "example.com"}}

	form := httptest.NewRecorder()
	server.newForm(form, httptest.NewRequest("GET", "/apps/new", nil))
	for _, field := range []string{`name="image"`, `name="project"`} {
		if !strings.Contains(form.Body.String(), field) {
			t.Errorf("create form has no %s", field)
		}
	}
	if strings.Count(form.Body.String(), " required>") != 1 {
		t.Error("only the name may be required, an image app has no repo")
	}

	create := func(body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest("POST", "/apps/new", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		recorder := httptest.NewRecorder()
		server.create(recorder, request)
		return recorder
	}
	if response := create("name=db&repo=&branch=&root=&type=worker&image=+postgres:17+&project=+shop+"); response.Code != http.StatusSeeOther {
		t.Fatalf("image app: status %d: %s", response.Code, response.Body)
	}
	app, err := store.GetApp("db")
	if err != nil {
		t.Fatal(err)
	}
	if app.Image != "postgres:17" || app.Project != "shop" || app.Repo != "" {
		t.Errorf("stored image %q, project %q, repo %q", app.Image, app.Project, app.Repo)
	}
	for _, body := range []string{
		"name=bad&type=worker",
		"name=bad&type=worker&image=--privileged",
		"name=bad&type=worker&image=postgres:17&repo=https://github.com/o/r&branch=main",
	} {
		if response := create(body); response.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", body, response.Code)
		}
	}

	page := detailPage(t, server, "db")
	if !strings.Contains(page, "worker · postgres:17") || !strings.Contains(page, "Pull and deploy") {
		t.Errorf("detail page does not describe the image app: %s", page)
	}
	if strings.Contains(page, "Auto-deploy") {
		t.Error("an image app has no repo to auto-deploy from")
	}
}

func TestImageAppKeepsTheDataOfDeclaredVolumes(t *testing.T) {
	server, app, takeDockerCalls := imageAppServer(t, "echo 'Digest: sha256:"+strings.Repeat("a", 64)+"'")
	const volume = "var-lib-postgresql-data:/var/lib/postgresql/data"

	for _, deploy := range []string{"first deploy", "redeploy"} {
		server.deployBackground(app)
		if calls := takeDockerCalls(); strings.Count(calls, "-v minirail-db-"+volume+" ") != 1 {
			t.Errorf("%s must mount the declared path once from its named volume, docker calls:\n%s", deploy, calls)
		}
		if stored, _ := server.Store.GetApp("db"); !slices.Equal(stored.Volumes, []string{volume}) {
			t.Errorf("%s stored volumes %q", deploy, stored.Volumes)
		}
	}
	if page := detailPage(t, server, "db"); !strings.Contains(page, `value="`+volume+`"`) {
		t.Errorf("app page does not show the volume: %s", page)
	}
}

func TestImageAppKeepsItsVolumeWhenAPageFromBeforeTheFirstPullIsSaved(t *testing.T) {
	server, app, takeDockerCalls := imageAppServer(t, "echo 'Digest: sha256:"+strings.Repeat("a", 64)+"'")
	const mount = "-v minirail-db-var-lib-postgresql-data:/var/lib/postgresql/data "
	server.deployBackground(app)

	saved := postForm(server.saveResourcesHandler, "db", "memory=1g&volumes=")
	if saved.Code != http.StatusSeeOther {
		t.Fatalf("memory save: status %d: %s", saved.Code, saved.Body)
	}
	if stored, _ := server.Store.GetApp("db"); stored.Memory != "1g" {
		t.Errorf("Memory = %q, want 1g", stored.Memory)
	}
	page := openPage(t, server, "db", saved.Header().Get("Location")).Body.String()
	if !strings.Contains(page, "that volume was kept") {
		t.Errorf("app page does not say that the volume was kept: %s", page)
	}

	takeDockerCalls()
	postForm(server.saveEnvHandler, "db", "env=A%3D1")
	if calls := takeDockerCalls(); strings.Count(calls, mount) != 1 {
		t.Errorf("env save must start on the same volume, docker calls:\n%s", calls)
	}
	server.deployBackground(app)
	if calls := takeDockerCalls(); strings.Count(calls, mount) != 1 {
		t.Errorf("the next deploy must start on the same volume, docker calls:\n%s", calls)
	}
}

func TestSavingVolumesOfAnImageApp(t *testing.T) {
	const needed = "pgdata:/var/lib/postgresql/data"
	for name, test := range map[string]struct {
		typed    string
		want     []string
		wantKept bool
	}{
		"needed volume removed on purpose": {"extra:/extra", []string{"extra:/extra", needed}, true},
		"other volume removed":             {needed, []string{needed}, false},
		"needed volume renamed":            {"fresh:/var/lib/postgresql/data", []string{"fresh:/var/lib/postgresql/data"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			server, app, _ := imageAppServer(t, "echo 'Digest: sha256:"+strings.Repeat("a", 64)+"'")
			app.Volumes = []string{needed, "extra:/extra"}
			if err := server.Store.SaveApp(app); err != nil {
				t.Fatal(err)
			}
			server.deployBackground(app)

			saved := postForm(server.saveResourcesHandler, "db", "volumes="+test.typed)
			if stored, _ := server.Store.GetApp("db"); !slices.Equal(stored.Volumes, test.want) {
				t.Errorf("stored volumes %q, want %q", stored.Volumes, test.want)
			}
			page := openPage(t, server, "db", saved.Header().Get("Location")).Body.String()
			if strings.Contains(page, "that volume was kept") != test.wantKept {
				t.Errorf("page says the volume was kept: want %t: %s", test.wantKept, page)
			}
		})
	}
}

func TestEveryStartOfAnImageAppMountsItsDeclaredVolumes(t *testing.T) {
	for name, start := range map[string]func(*Server, apps.App) error{
		"deploy":          func(server *Server, app apps.App) error { server.deployBackground(app); return nil },
		"env save":        func(server *Server, _ apps.App) error { postForm(server.saveEnvHandler, "db", "env="); return nil },
		"run now":         func(server *Server, app apps.App) error { return server.runCronNow(t.Context(), app) },
		"attach postgres": func(server *Server, app apps.App) error { return server.attachPostgres(t.Context(), app) },
	} {
		t.Run(name, func(t *testing.T) {
			digest := "sha256:" + strings.Repeat("a", 64)
			server, app, takeDockerCalls := imageAppServer(t, "echo 'Digest: "+digest+"'")
			server.Provision = func(context.Context, string) (string, error) { return "postgres://db", nil }
			app.Type, app.Schedule, app.DeployedSHA = apps.Cron, "0 3 * * *", digest
			if err := server.Store.SaveApp(app); err != nil {
				t.Fatal(err)
			}
			if err := start(server, app); err != nil {
				t.Fatal(err)
			}
			if calls := takeDockerCalls(); !strings.Contains(calls, "-v minirail-db-var-lib-postgresql-data:/var/lib/postgresql/data ") {
				t.Errorf("no named volume for the declared path, docker calls:\n%s", calls)
			}
		})
	}
}

func TestPageShowsTheCurrentVolumesWhenTheDeployEnds(t *testing.T) {
	pullMayEnd := filepath.Join(t.TempDir(), "pull-may-end")
	server, _, takeDockerCalls := imageAppServer(t,
		"while [ ! -e '"+pullMayEnd+"' ]; do :; done; echo 'Digest: sha256:"+strings.Repeat("a", 64)+"'")

	postForm(server.deployHandler, "db", "")
	waitUntil(t, "the pull", func() bool { return strings.Contains(takeDockerCalls(), "pull ") })
	during := openPage(t, server, "db", "/apps/db")
	if during.Header().Get("Refresh") == "" || !strings.Contains(during.Body.String(), "<fieldset disabled>") {
		t.Errorf("page during the pull must reload and lock its forms: %v %s", during.Header(), during.Body)
	}

	if err := os.WriteFile(pullMayEnd, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the deploy", func() bool { return !server.appLocks.isHeld("db") })
	after := openPage(t, server, "db", "/apps/db")
	if after.Header().Get("Refresh") != "" || strings.Contains(after.Body.String(), "<fieldset disabled>") ||
		!strings.Contains(after.Body.String(), `value="var-lib-postgresql-data:/var/lib/postgresql/data"`) {
		t.Errorf("page after the deploy must show the volume and stop reloading: %v %s", after.Header(), after.Body)
	}
}

func TestShutdownWaitsForARunningContainerRestart(t *testing.T) {
	stopMayEnd := filepath.Join(t.TempDir(), "stop-may-end")
	digest := "sha256:" + strings.Repeat("a", 64)
	server, _, takeDockerCalls := imageAppServer(t,
		"echo 'Digest: "+digest+"' ;;\nstop*) while [ ! -e '"+stopMayEnd+"' ]; do :; done")

	postForm(server.deployHandler, "db", "")
	waitUntil(t, "the stop", func() bool { return strings.Contains(takeDockerCalls(), "stop ") })
	finished := make(chan struct{})
	go func() {
		server.FinishRestarts()
		close(finished)
	}()
	select {
	case <-finished:
		t.Error("minirail may not exit while the app is down")
	case <-time.After(200 * time.Millisecond):
	}

	if err := os.WriteFile(stopMayEnd, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the shutdown", func() bool {
		select {
		case <-finished:
			return true
		default:
			return false
		}
	})
	if calls := takeDockerCalls(); !strings.Contains(calls, "start minirail-db-worker") {
		t.Errorf("the app must run again before minirail exits, docker calls:\n%s", calls)
	}
	if deployed, _ := server.Store.GetApp("db"); deployed.DeployedSHA != digest {
		t.Errorf("DeployedSHA = %q at exit, want the digest", deployed.DeployedSHA)
	}

	go postForm(server.saveEnvHandler, "db", "env=A%3D1")
	time.Sleep(200 * time.Millisecond)
	if calls := takeDockerCalls(); strings.Contains(calls, "stop ") {
		t.Errorf("no app may be stopped after the shutdown began, docker calls:\n%s", calls)
	}
}

func TestAppsNeverShareADockerVolume(t *testing.T) {
	server, app, takeDockerCalls := imageAppServer(t, "echo 'Digest: sha256:"+strings.Repeat("a", 64)+"'")
	for _, other := range []apps.App{
		{Name: "shop", Volumes: []string{"db-data:/data"}},
		{Name: "shop-api", Repo: "https://github.com/o/r", Branch: "main", Root: ".", Type: apps.Worker, Replicas: 1},
		{Name: "db-var", Volumes: []string{"lib-postgresql-data:/data"}},
	} {
		if err := server.Store.SaveApp(other); err != nil {
			t.Fatal(err)
		}
	}

	created := postForm(server.create, "", "name=shop-db&repo=https://github.com/o/r&branch=main&root=.&type=worker&volumes=data:/data")
	if created.Code != http.StatusBadRequest || !strings.Contains(created.Body.String(), "app shop,") {
		t.Errorf("create: status %d: %s", created.Code, created.Body)
	}
	if err := server.Store.SaveApp(apps.App{Name: "shop-api-x", Volumes: []string{"data:/data"}}); err != nil {
		t.Fatal(err)
	}
	edited := postForm(server.saveResourcesHandler, "shop-api", "volumes=x-data:/data")
	if edited.Code != http.StatusBadRequest || !strings.Contains(edited.Body.String(), "app shop-api-x,") {
		t.Errorf("edit: status %d: %s", edited.Code, edited.Body)
	}

	server.deployBackground(app)
	const derived = "var-lib-postgresql-data-2:/var/lib/postgresql/data"
	if calls := takeDockerCalls(); !strings.Contains(calls, "-v minirail-db-"+derived+" ") {
		t.Errorf("deploy must take the next free volume name, docker calls:\n%s", calls)
	}
}

func TestAppsThatAlreadyShareAVolumeStillDeploy(t *testing.T) {
	server, app, takeDockerCalls := imageAppServer(t, "echo 'Digest: sha256:"+strings.Repeat("a", 64)+"'")
	app.Volumes = []string{"var-data:/data"}
	for _, stored := range []apps.App{app, {Name: "db-var", Volumes: []string{"data:/data"}}} {
		if err := server.Store.SaveApp(stored); err != nil {
			t.Fatal(err)
		}
	}
	server.deployBackground(app)
	if calls := takeDockerCalls(); !strings.Contains(calls, "-v minirail-db-var-data:/data ") || !strings.Contains(calls, "start minirail-db-worker") {
		t.Errorf("a stored app must keep its volume and deploy, docker calls:\n%s", calls)
	}
}

func TestPullFailureIsShownWithoutCredentials(t *testing.T) {
	server, app, takeDockerCalls := imageAppServer(t,
		`echo 'manifest unknown, sent hunter2 to https://robot:swordfish@registry.example/v2 and https://cdn.example/blob?X-Signature=opensesame'; exit 1`)

	var serverLog bytes.Buffer
	log.SetOutput(&serverLog)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	server.deployBackground(app)
	if calls := takeDockerCalls(); strings.Contains(calls, "create") {
		t.Errorf("a failed pull must not touch the running app, docker calls:\n%s", calls)
	}
	page := detailPage(t, server, "db")
	if !strings.Contains(page, "<td>failed</td>") || !strings.Contains(page, "manifest unknown") {
		t.Errorf("app page does not show the pull failure: %s", page)
	}
	if !strings.Contains(serverLog.String(), "manifest unknown") {
		t.Errorf("server log does not show the pull failure: %s", &serverLog)
	}
	for _, secret := range []string{"hunter2", "robot", "swordfish", "opensesame"} {
		if strings.Contains(page, secret) || strings.Contains(serverLog.String(), secret) {
			t.Errorf("the credential %q is on the app page or in the server log", secret)
		}
	}
}

func TestDeployFailureAfterThePullIsShown(t *testing.T) {
	server, app, _ := imageAppServer(t, "echo 'Digest: sha256:"+strings.Repeat("a", 64)+"'")
	if err := server.Store.SaveEnv("db", map[string]string{"DOCKER_HOST": "two\nlines"}); err != nil {
		t.Fatal(err)
	}
	server.deployBackground(app)
	if page := detailPage(t, server, "db"); !strings.Contains(page, "<td>failed</td>") || !strings.Contains(page, "DOCKER_HOST is reserved") {
		t.Errorf("app page does not show why the container was not created: %s", page)
	}
}

func TestShortSHAShowsTheDigestItself(t *testing.T) {
	for sha, want := range map[string]string{"": "", "abcdef0123": "abcdef0", "sha256:1234567890": "1234567"} {
		if got := shortSHA(sha); got != want {
			t.Errorf("shortSHA(%q) = %q, want %q", sha, got, want)
		}
	}
}
