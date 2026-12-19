package storage

import (
	"os"
	"path/filepath"
	"testing"

	"minirail/internal/apps"
)

func TestFileStore(t *testing.T) {
	tmpDir := t.TempDir()
	store, err := NewFileStore(tmpDir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	// Test SaveApp and GetApp
	app := apps.App{
		Name:   "testapp",
		Repo:   "https://github.com/owner/repo",
		Branch: "main",
		Type:   apps.Web,
		Port:   8080,
	}

	if err := store.SaveApp(app); err != nil {
		t.Fatalf("SaveApp: %v", err)
	}

	retrieved, err := store.GetApp("testapp")
	if err != nil {
		t.Fatalf("GetApp: %v", err)
	}

	if retrieved.Name != app.Name || retrieved.Repo != app.Repo {
		t.Errorf("Retrieved app mismatch: got %+v, want %+v", retrieved, app)
	}

	// Test ListApps
	apps2 := apps.App{
		Name:   "app2",
		Repo:   "https://github.com/owner/repo2",
		Branch: "main",
		Type:   apps.Worker,
	}

	if err := store.SaveApp(apps2); err != nil {
		t.Fatalf("SaveApp app2: %v", err)
	}

	allApps, err := store.ListApps()
	if err != nil {
		t.Fatalf("ListApps: %v", err)
	}

	if len(allApps) != 2 {
		t.Errorf("ListApps: got %d apps, want 2", len(allApps))
	}

	// Test SaveEnv and GetEnv
	env := map[string]string{
		"API_KEY": "secret123",
		"DB_HOST": "localhost",
	}

	if err := store.SaveEnv("testapp", env); err != nil {
		t.Fatalf("SaveEnv: %v", err)
	}

	retrievedEnv, err := store.GetEnv("testapp")
	if err != nil {
		t.Fatalf("GetEnv: %v", err)
	}

	if retrievedEnv["API_KEY"] != "secret123" {
		t.Errorf("GetEnv: API_KEY = %q, want %q", retrievedEnv["API_KEY"], "secret123")
	}

	// Test DeleteApp
	if err := store.DeleteApp("testapp"); err != nil {
		t.Fatalf("DeleteApp: %v", err)
	}

	_, err = store.GetApp("testapp")
	if err != apps.ErrNotFound {
		t.Errorf("GetApp after delete: got error %v, want ErrNotFound", err)
	}

	// Env file should be deleted too
	envFile := filepath.Join(tmpDir, EnvDir, "testapp.json")
	if _, err := os.Stat(envFile); !os.IsNotExist(err) {
		t.Error("Env file still exists after DeleteApp")
	}
}

func TestGetEnvNonExistent(t *testing.T) {
	tmpDir := t.TempDir()
	store, err := NewFileStore(tmpDir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	env, err := store.GetEnv("nonexistent")
	if err != nil {
		t.Fatalf("GetEnv for non-existent app: %v", err)
	}

	if len(env) != 0 {
		t.Errorf("GetEnv for non-existent app: got %d vars, want 0", len(env))
	}
}

func TestUpdateExistingApp(t *testing.T) {
	tmpDir := t.TempDir()
	store, err := NewFileStore(tmpDir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	app := apps.App{
		Name:   "testapp",
		Repo:   "https://github.com/owner/repo",
		Branch: "main",
		Type:   apps.Web,
		Port:   8080,
	}

	if err := store.SaveApp(app); err != nil {
		t.Fatalf("SaveApp: %v", err)
	}

	// Update the app
	app.Port = 3000
	app.DeployedSHA = "abc123"

	if err := store.SaveApp(app); err != nil {
		t.Fatalf("SaveApp update: %v", err)
	}

	// Verify update
	retrieved, err := store.GetApp("testapp")
	if err != nil {
		t.Fatalf("GetApp: %v", err)
	}

	if retrieved.Port != 3000 || retrieved.DeployedSHA != "abc123" {
		t.Errorf("App not updated correctly: got port=%d sha=%s, want port=3000 sha=abc123",
			retrieved.Port, retrieved.DeployedSHA)
	}

	// Should still have only one app
	allApps, err := store.ListApps()
	if err != nil {
		t.Fatalf("ListApps: %v", err)
	}

	if len(allApps) != 1 {
		t.Errorf("ListApps after update: got %d apps, want 1", len(allApps))
	}
}

func TestAppsFileIsPrivate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, AppsFileName)
	if err := os.WriteFile(path, []byte("[]"), 0644); err != nil {
		t.Fatal(err)
	}
	store := &FileStore{DataDir: dir}
	if err := store.SaveApp(apps.App{Name: "x", Repo: "https://github.com/o/r", Branch: "main", Type: apps.Web, Port: 80, Root: ".", Replicas: 1}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Errorf("apps.json mode %v, want 0600", info.Mode().Perm())
	}
}

func TestFileStoreDirsArePrivateAndWritesLeaveNoTempFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	store, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveEnv("a", map[string]string{"K": "v"}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, EnvDir))
	if err != nil || info.Mode().Perm() != 0700 {
		t.Errorf("env dir mode %v err %v", info.Mode().Perm(), err)
	}
	entries, _ := os.ReadDir(filepath.Join(dir, EnvDir))
	if len(entries) != 1 {
		t.Errorf("want only the env file, got %d entries", len(entries))
	}
}
