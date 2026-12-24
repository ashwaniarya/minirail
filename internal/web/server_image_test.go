package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
	request := httptest.NewRequest("GET", "/apps/"+appName, nil)
	request.SetPathValue("name", appName)
	recorder := httptest.NewRecorder()
	server.detail(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("detail page: status %d: %s", recorder.Code, recorder.Body)
	}
	return recorder.Body.String()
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

	request := httptest.NewRequest("POST", "/apps/db/env", strings.NewReader("env=A%3D1"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.SetPathValue("name", "db")
	recorder := httptest.NewRecorder()
	server.saveEnvHandler(recorder, request)
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("env save: status %d: %s", recorder.Code, recorder.Body)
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
	post := func(handler http.HandlerFunc, appName, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest("POST", "/", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.SetPathValue("name", appName)
		recorder := httptest.NewRecorder()
		handler(recorder, request)
		return recorder
	}

	created := post(server.create, "", "name=shop-db&repo=https://github.com/o/r&branch=main&root=.&type=worker&volumes=data:/data")
	if created.Code != http.StatusBadRequest || !strings.Contains(created.Body.String(), "app shop,") {
		t.Errorf("create: status %d: %s", created.Code, created.Body)
	}
	if err := server.Store.SaveApp(apps.App{Name: "shop-api-x", Volumes: []string{"data:/data"}}); err != nil {
		t.Fatal(err)
	}
	edited := post(server.saveResourcesHandler, "shop-api", "volumes=x-data:/data")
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

	server.deployBackground(app)
	if calls := takeDockerCalls(); strings.Contains(calls, "create") {
		t.Errorf("a failed pull must not touch the running app, docker calls:\n%s", calls)
	}
	page := detailPage(t, server, "db")
	if !strings.Contains(page, "<td>failed</td>") || !strings.Contains(page, "manifest unknown") {
		t.Errorf("app page does not show the pull failure: %s", page)
	}
	for _, secret := range []string{"hunter2", "robot", "swordfish", "opensesame"} {
		if strings.Contains(page, secret) {
			t.Errorf("app page shows the credential %q", secret)
		}
	}
}

func TestShortSHAShowsTheDigestItself(t *testing.T) {
	for sha, want := range map[string]string{"": "", "abcdef0123": "abcdef0", "sha256:1234567890": "1234567"} {
		if got := shortSHA(sha); got != want {
			t.Errorf("shortSHA(%q) = %q, want %q", sha, got, want)
		}
	}
}
