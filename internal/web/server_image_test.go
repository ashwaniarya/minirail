package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"minirail/internal/apps"
	"minirail/internal/caddy"
	"minirail/internal/docker"
	"minirail/internal/storage"
)

func TestImageAppDeployPullsAndPinsTheDigest(t *testing.T) {
	store, err := storage.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := apps.App{Name: "db", Image: "postgres:17", Root: ".", Type: apps.Worker, Port: 8080, Replicas: 1}
	if err := store.SaveApp(app); err != nil {
		t.Fatal(err)
	}
	caddyStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("[]")) }))
	defer caddyStub.Close()

	digest := "sha256:" + strings.Repeat("a", 64)
	binDir := t.TempDir()
	callLog := filepath.Join(binDir, "calls")
	fakeDocker := `#!/bin/sh
echo "$*" >> '` + callLog + `'
case "$*" in
pull*) echo 'Digest: ` + digest + `' ;;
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
	// The nil Builder makes any attempt to build panic.
	server := &Server{Store: store, DockerCLI: &docker.CLI{}, CaddyClient: caddy.NewClient(caddyStub.URL)}

	server.deployBackground(app)
	calls := takeDockerCalls()
	if !strings.Contains(calls, "pull postgres:17\n") || !strings.Contains(calls, " postgres:17@"+digest) {
		t.Errorf("deploy must pull the tag and run the digest, docker calls:\n%s", calls)
	}
	if deployed, _ := store.GetApp("db"); deployed.DeployedSHA != digest {
		t.Errorf("DeployedSHA = %q, want the digest", deployed.DeployedSHA)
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

func TestShortSHAShowsTheDigestItself(t *testing.T) {
	for sha, want := range map[string]string{"": "", "abcdef0123": "abcdef0", "sha256:1234567890": "1234567"} {
		if got := shortSHA(sha); got != want {
			t.Errorf("shortSHA(%q) = %q, want %q", sha, got, want)
		}
	}
}
