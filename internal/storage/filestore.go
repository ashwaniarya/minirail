package storage

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"minirail/internal/apps"
)

const (
	AppsFileName = "apps.json"
	EnvDir       = "env"
)

// FileStore stores app configuration and env vars as JSON files.
type FileStore struct {
	DataDir string
	mu      sync.RWMutex
}

// NewFileStore creates a file-based storage backend.
func NewFileStore(dataDir string) (*FileStore, error) {
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}

	envDir := filepath.Join(dataDir, EnvDir)
	if err := os.MkdirAll(envDir, 0700); err != nil {
		return nil, fmt.Errorf("create env dir: %w", err)
	}

	for _, dir := range []string{dataDir, envDir} {
		if err := os.Chmod(dir, 0700); err != nil {
			return nil, fmt.Errorf("chmod data dir: %w", err)
		}
	}

	return &FileStore{
		DataDir: dataDir,
	}, nil
}

// SaveApp saves an app configuration.
func (s *FileStore) SaveApp(app apps.App) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	allApps, err := s.loadAppsUnlocked()
	if err != nil && !os.IsNotExist(err) {
		return err
	}

	// Update or add app
	found := false
	for i, existing := range allApps {
		if existing.Name == app.Name {
			allApps[i] = app
			found = true
			break
		}
	}

	if !found {
		allApps = append(allApps, app)
	}

	return s.saveAppsUnlocked(allApps)
}

// GetApp retrieves an app by name.
func (s *FileStore) GetApp(name string) (apps.App, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	allApps, err := s.loadAppsUnlocked()
	if err != nil {
		return apps.App{}, err
	}

	for _, app := range allApps {
		if app.Name == name {
			return app, nil
		}
	}

	return apps.App{}, apps.ErrNotFound
}

// ListApps returns all apps.
func (s *FileStore) ListApps() ([]apps.App, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.loadAppsUnlocked()
}

// DeleteApp removes an app.
func (s *FileStore) DeleteApp(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	allApps, err := s.loadAppsUnlocked()
	if err != nil {
		return err
	}

	filtered := make([]apps.App, 0, len(allApps))
	found := false
	for _, app := range allApps {
		if app.Name != name {
			filtered = append(filtered, app)
		} else {
			found = true
		}
	}

	if !found {
		return apps.ErrNotFound
	}

	// Delete env file
	envFile := filepath.Join(s.DataDir, EnvDir, name+".json")
	os.Remove(envFile) // Ignore error if file doesn't exist

	return s.saveAppsUnlocked(filtered)
}

// SaveEnv saves environment variables for an app.
func (s *FileStore) SaveEnv(appName string, env map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	envFile := filepath.Join(s.DataDir, EnvDir, appName+".json")
	data, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal env: %w", err)
	}

	if err := writeFileAtomic(envFile, data); err != nil {
		return fmt.Errorf("write env: %w", err)
	}

	return nil
}

// GetEnv retrieves environment variables for an app.
func (s *FileStore) GetEnv(appName string) (map[string]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	envFile := filepath.Join(s.DataDir, EnvDir, appName+".json")
	data, err := os.ReadFile(envFile)
	if err != nil {
		if os.IsNotExist(err) {
			return make(map[string]string), nil
		}
		return nil, fmt.Errorf("read env: %w", err)
	}

	var env map[string]string
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, fmt.Errorf("unmarshal env: %w", err)
	}

	return env, nil
}

func (s *FileStore) loadAppsUnlocked() ([]apps.App, error) {
	appsFile := filepath.Join(s.DataDir, AppsFileName)
	data, err := os.ReadFile(appsFile)
	if err != nil {
		if os.IsNotExist(err) {
			return []apps.App{}, nil
		}
		return nil, fmt.Errorf("read apps: %w", err)
	}

	var allApps []apps.App
	if err := json.Unmarshal(data, &allApps); err != nil {
		return nil, fmt.Errorf("unmarshal apps: %w", err)
	}

	return allApps, nil
}

func (s *FileStore) saveAppsUnlocked(allApps []apps.App) error {
	appsFile := filepath.Join(s.DataDir, AppsFileName)
	data, err := json.MarshalIndent(allApps, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal apps: %w", err)
	}

	if err := writeFileAtomic(appsFile, data); err != nil {
		return fmt.Errorf("write apps: %w", err)
	}

	return nil
}

func writeFileAtomic(path string, data []byte) error {
	temp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(temp.Name(), path)
}
