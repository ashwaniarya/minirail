package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"minirail/internal/apps"
	"minirail/internal/storage"
)

func TestSIGTERMWaitsForARunningContainerRestart(t *testing.T) {
	dataDir, binDir := t.TempDir(), t.TempDir()
	store, err := storage.NewFileStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveApp(apps.App{Name: "db", Image: "postgres:17", Root: ".", Type: apps.Worker, Port: 8080, Replicas: 1}); err != nil {
		t.Fatal(err)
	}

	callLog, stopHangs := filepath.Join(binDir, "calls"), filepath.Join(binDir, "stop-hangs")
	fakeDocker := `#!/bin/sh
echo "$*" >> '` + callLog + `'
case "$*" in
pull*) echo 'Digest: sha256:` + strings.Repeat("a", 64) + `' ;;
"image inspect"*) echo '{}' ;;
*service=caddy*) echo minirail-caddy ;;
stop*) while [ -e '` + stopHangs + `' ]; do :; done ;;
esac
`
	if err := os.WriteFile(filepath.Join(binDir, "docker"), []byte(fakeDocker), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stopHangs, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	dockerCalled := func(call string) bool {
		calls, _ := os.ReadFile(callLog)
		return strings.Contains(string(calls), "\n"+call)
	}

	caddyStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("[]")) }))
	defer caddyStub.Close()
	freePort, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := freePort.Addr().String()
	freePort.Close()
	password := strings.Repeat("test-only-", 4)
	for key, value := range map[string]string{
		"PATH": binDir, "DATA_DIR": dataDir, "BUILD_DIR": t.TempDir(), "ADDR": address, "DOMAIN": "example.com",
		"ADMIN_PASSWORD": password, "WEBHOOK_SECRET": password, "CADDY_ADMIN_URL": caddyStub.URL, "PG_ADMIN_URL": "",
	} {
		t.Setenv(key, value)
	}
	waitUntil := func(event string, happened func() bool) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); !happened(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", event)
			}
		}
	}

	exited := make(chan error, 1)
	go func() { exited <- run() }()
	waitUntil("the deploy request", func() bool {
		request, _ := http.NewRequest("POST", "http://"+address+"/apps/db/deploy", nil)
		request.SetBasicAuth("admin", password)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return false
		}
		response.Body.Close()
		return response.StatusCode == http.StatusOK
	})
	waitUntil("the stop", func() bool { return dockerCalled("stop ") })

	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		t.Fatalf("minirail exited while the app is down: %v", err)
	case <-time.After(300 * time.Millisecond):
	}

	if err := os.Remove(stopHangs); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		if err != nil || !dockerCalled("start minirail-db-worker") {
			t.Errorf("minirail must exit cleanly with the app running again: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("minirail did not exit after the restart")
	}
}
