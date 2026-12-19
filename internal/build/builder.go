package build

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"minirail/internal/apps"
)

// Status represents build status.
type BuildStatus string

const (
	StatusPending   BuildStatus = "pending"
	StatusRunning   BuildStatus = "running"
	StatusSucceeded BuildStatus = "succeeded"
	StatusFailed    BuildStatus = "failed"
)

// BuildRecord tracks a build attempt.
type BuildRecord struct {
	AppName    string
	SHA        string
	Status     BuildStatus
	StartedAt  time.Time
	FinishedAt time.Time
	Error      string
	ImageRef   string
	Log        string
}

const (
	maxBuildsPerApp    = 20
	maxBuildOutputByte = 256 * 1024
)

// Builder handles building container images from git repositories.
type Builder struct {
	GitHubToken  string
	Registry     string
	RegistryUser string
	RegistryPass string
	BuildDir     string

	mu     sync.RWMutex
	builds map[string]*BuildRecord // key: appName-sha
}

// NewBuilder creates a Docker-based builder.
func NewBuilder(githubToken, registry, registryUser, registryPass, buildDir string) (*Builder, error) {
	if err := os.MkdirAll(buildDir, 0700); err != nil {
		return nil, fmt.Errorf("create build dir: %w", err)
	}
	// MkdirAll leaves the mode of a directory created by an older release untouched.
	if err := os.Chmod(buildDir, 0700); err != nil {
		return nil, fmt.Errorf("restrict build dir: %w", err)
	}

	return &Builder{
		GitHubToken:  githubToken,
		Registry:     registry,
		RegistryUser: registryUser,
		RegistryPass: registryPass,
		BuildDir:     buildDir,
		builds:       make(map[string]*BuildRecord),
	}, nil
}

const BuildTimeout = 30 * time.Minute

// TriggerBuild starts a build for an app at a specific commit.
func (b *Builder) TriggerBuild(ctx context.Context, app apps.App, sha string) error {
	buildKey := buildKey(app.Name, sha)

	b.mu.Lock()
	if existing, ok := b.builds[buildKey]; ok {
		if existing.Status == StatusRunning || existing.Status == StatusPending {
			b.mu.Unlock()
			return fmt.Errorf("build already in progress")
		}
	}

	record := &BuildRecord{
		AppName:   app.Name,
		SHA:       sha,
		Status:    StatusPending,
		StartedAt: time.Now(),
	}
	b.builds[buildKey] = record
	b.pruneBuilds(app.Name)
	b.mu.Unlock()

	// Build on a background context. The HTTP request must not own this work:
	// a real clone plus image build often takes longer than any request timeout.
	go func() {
		buildCtx, cancel := context.WithTimeout(context.Background(), BuildTimeout)
		defer cancel()
		if err := b.executeBuild(buildCtx, app, sha, record); err != nil {
			log.Printf("build %s@%s failed: %v", app.Name, shortSHA(sha), err)
		}
	}()

	return nil
}

// GetBuildStatus returns the status of a build.
func (b *Builder) GetBuildStatus(appName, sha string) *BuildRecord {
	b.mu.RLock()
	defer b.mu.RUnlock()

	key := buildKey(appName, sha)
	if record, ok := b.builds[key]; ok {
		recordCopy := *record
		return &recordCopy
	}

	return nil
}

// ListBuilds returns all builds for an app, newest first.
func (b *Builder) ListBuilds(appName string) []*BuildRecord {
	b.mu.RLock()
	defer b.mu.RUnlock()

	var builds []*BuildRecord
	for _, record := range b.builds {
		if record.AppName == appName {
			recordCopy := *record
			builds = append(builds, &recordCopy)
		}
	}

	sort.Slice(builds, func(i, j int) bool { return builds[i].StartedAt.After(builds[j].StartedAt) })

	return builds
}

// pruneBuilds drops the oldest finished records of an app beyond maxBuildsPerApp.
// Caller holds b.mu.
func (b *Builder) pruneBuilds(appName string) {
	var records []*BuildRecord
	for _, record := range b.builds {
		if record.AppName == appName {
			records = append(records, record)
		}
	}
	if len(records) <= maxBuildsPerApp {
		return
	}
	sort.Slice(records, func(i, j int) bool { return records[i].StartedAt.After(records[j].StartedAt) })
	for _, record := range records[maxBuildsPerApp:] {
		if record.Status == StatusRunning || record.Status == StatusPending {
			continue
		}
		delete(b.builds, buildKey(record.AppName, record.SHA))
	}
}

// tailBuffer keeps only the last max bytes written, so a runaway build log
// cannot exhaust control-plane memory.
type tailBuffer struct {
	mu   sync.Mutex
	data []byte
	max  int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.data = append(t.data, p...)
	if len(t.data) > 2*t.max {
		t.data = append([]byte(nil), t.data[len(t.data)-t.max:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.data) > t.max {
		return string(t.data[len(t.data)-t.max:])
	}
	return string(t.data)
}

func (b *Builder) executeBuild(ctx context.Context, app apps.App, sha string, record *BuildRecord) error {
	buildKey := buildKey(app.Name, sha)

	b.mu.Lock()
	record.Status = StatusRunning
	b.mu.Unlock()

	defer func() {
		b.mu.Lock()
		record.FinishedAt = time.Now()
		if record.Status == StatusRunning {
			record.Status = StatusSucceeded
		}
		b.mu.Unlock()
	}()

	// Create build workspace
	workDir := filepath.Join(b.BuildDir, buildKey)
	if err := os.MkdirAll(workDir, 0700); err != nil {
		return b.markFailed(record, fmt.Errorf("create work dir: %w", err))
	}
	defer os.RemoveAll(workDir)

	// Clone repository
	if err := b.cloneRepo(ctx, app, sha, workDir); err != nil {
		return b.markFailed(record, fmt.Errorf("clone: %w", err))
	}

	// Build image
	imageRef, buildLog, err := b.buildImage(ctx, app, sha, workDir)
	b.mu.Lock()
	record.Log = trimBuildLog(buildLog)
	b.mu.Unlock()
	if err != nil {
		return b.markFailed(record, fmt.Errorf("build: %w", err))
	}

	b.mu.Lock()
	record.ImageRef = imageRef
	record.Status = StatusSucceeded
	b.mu.Unlock()

	log.Printf("build %s@%s succeeded: %s", app.Name, shortSHA(sha), imageRef)
	return nil
}

func (b *Builder) cloneRepo(ctx context.Context, app apps.App, sha, workDir string) error {
	if delay := cloneDelay(); delay > 0 {
		log.Printf("clone delay %s before fetching %s (MINIRAIL_CLONE_DELAY)", delay, app.Name)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("clone delay: %w", ctx.Err())
		case <-timer.C:
		}
	}

	repoDir := filepath.Join(workDir, "repo")

	cmd := exec.CommandContext(ctx, "git", "init", repoDir)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git init: %w: %s", err, output)
	}

	cmd = exec.CommandContext(ctx, "git", "-C", repoDir, "remote", "add", "origin", app.Repo)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git remote: %w: %s", err, output)
	}

	cmd = exec.CommandContext(ctx, "git", "-C", repoDir, "fetch", "--depth", "1", "origin", sha)
	cmd.Env = append(os.Environ(), gitAuthEnv(b.GitHubToken)...)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git fetch: %w: %s", err, output)
	}

	cmd = exec.CommandContext(ctx, "git", "-C", repoDir, "checkout", "FETCH_HEAD")
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git checkout: %w: %s", err, output)
	}

	if err := os.RemoveAll(filepath.Join(repoDir, ".git")); err != nil {
		return fmt.Errorf("remove .git: %w", err)
	}

	return nil
}

// resolveInside follows symlinks and refuses any path that leaves repoDir.
func resolveInside(repoDir, rel string) (string, error) {
	base, err := filepath.EvalSymlinks(repoDir)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(base, rel))
	if err != nil {
		return "", err
	}
	if resolved != base && !strings.HasPrefix(resolved, base+string(filepath.Separator)) {
		return "", fmt.Errorf("%q resolves outside the repository", rel)
	}
	return resolved, nil
}

func (b *Builder) buildImage(ctx context.Context, app apps.App, sha, workDir string) (string, string, error) {
	repoDir := filepath.Join(workDir, "repo")
	contextDir, err := resolveInside(repoDir, app.Root)
	if err != nil {
		return "", "", fmt.Errorf("app root: %w", err)
	}

	imageTag := ImageRef(b.Registry, app.Name, sha)

	// Check for Dockerfile
	dockerfilePath := filepath.Join(contextDir, "Dockerfile")
	if _, err := os.Lstat(dockerfilePath); os.IsNotExist(err) {
		return "", "", fmt.Errorf("no Dockerfile found in %s (Railpack auto-detect not yet implemented)", app.Root)
	}
	if dockerfilePath, err = resolveInside(repoDir, filepath.Join(app.Root, "Dockerfile")); err != nil {
		return "", "", fmt.Errorf("dockerfile: %w", err)
	}

	// Build image using Docker CLI
	log.Printf("Building image %s from %s", imageTag, contextDir)
	buildOutput := &tailBuffer{max: maxBuildOutputByte}
	cmd := exec.CommandContext(ctx, "docker", "build",
		"--shm-size", "256m",
		"--ulimit", "nproc=4096:4096",
		"-t", imageTag,
		"-f", dockerfilePath,
		contextDir,
	)

	cmd.Stdout = io.MultiWriter(os.Stdout, buildOutput)
	cmd.Stderr = io.MultiWriter(os.Stderr, buildOutput)

	if err := cmd.Run(); err != nil {
		return "", buildOutput.String(), fmt.Errorf("docker build: %w", err)
	}

	// Push only when the tag names a real registry. Local tags stay on this host.
	if b.Registry != "" && b.Registry != localRegistry {
		log.Printf("Pushing image to registry %s", b.Registry)

		// Login to registry
		if b.RegistryUser != "" && b.RegistryPass != "" {
			loginCmd := exec.CommandContext(ctx, "docker", "login",
				"-u", b.RegistryUser,
				"--password-stdin",
				b.Registry,
			)
			loginCmd.Stdin = bytes.NewReader([]byte(b.RegistryPass))
			if output, err := loginCmd.CombinedOutput(); err != nil {
				return "", buildOutput.String(), fmt.Errorf("docker login: %w: %s", err, output)
			}
		}

		pushCmd := exec.CommandContext(ctx, "docker", "push", imageTag)
		pushCmd.Stdout = io.MultiWriter(os.Stdout, buildOutput)
		pushCmd.Stderr = io.MultiWriter(os.Stderr, buildOutput)

		if err := pushCmd.Run(); err != nil {
			return "", buildOutput.String(), fmt.Errorf("docker push: %w", err)
		}

		log.Printf("Image pushed successfully")
	} else {
		log.Printf("Local mode: skipping registry push (image stays local)")
	}

	return imageTag, buildOutput.String(), nil
}

// cloneDelay is a test hook. MINIRAIL_CLONE_DELAY (Go duration, such as 70s)
// pauses before git fetch so a slow clone can be reproduced on a fast network.
func cloneDelay() time.Duration {
	raw := os.Getenv("MINIRAIL_CLONE_DELAY")
	if raw == "" {
		return 0
	}
	delay, err := time.ParseDuration(raw)
	if err != nil || delay < 0 {
		return 0
	}
	return delay
}

func trimBuildLog(logText string) string {
	const maxBuildLogBytes = 8000
	if len(logText) <= maxBuildLogBytes {
		return logText
	}
	return logText[len(logText)-maxBuildLogBytes:]
}

func (b *Builder) markFailed(record *BuildRecord, err error) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	record.Status = StatusFailed
	record.Error = err.Error()
	record.FinishedAt = time.Now()

	return err
}

func buildKey(appName, sha string) string {
	return fmt.Sprintf("%s-%s", appName, sha)
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// CreateTarArchive creates a tar archive from a directory.
func CreateTarArchive(srcDir string) (io.Reader, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	defer tw.Close()

	err := filepath.Walk(srcDir, func(file string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		header, err := tar.FileInfoHeader(fi, file)
		if err != nil {
			return err
		}

		relPath, err := filepath.Rel(srcDir, file)
		if err != nil {
			return err
		}
		header.Name = relPath

		if err := tw.WriteHeader(header); err != nil {
			return err
		}

		if !fi.IsDir() {
			data, err := os.Open(file)
			if err != nil {
				return err
			}
			defer data.Close()

			if _, err := io.Copy(tw, data); err != nil {
				return err
			}
		}

		return nil
	})

	if err != nil {
		return nil, err
	}

	return &buf, nil
}

// gitAuthEnv hands the token to git through the environment, so it never reaches argv or .git/config.
func gitAuthEnv(token string) []string {
	return []string{
		"MINIRAIL_GIT_TOKEN=" + token,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=credential.helper",
		`GIT_CONFIG_VALUE_0=!f() { echo username=x-access-token; echo "password=$MINIRAIL_GIT_TOKEN"; }; f`,
	}
}

// LsRemote resolves a branch to a commit SHA using git ls-remote.
func LsRemote(githubToken string) func(ctx context.Context, repo, branch string) (string, error) {
	return func(ctx context.Context, repo, branch string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", "ls-remote", repo, "refs/heads/"+branch)
		cmd.Env = append(os.Environ(), gitAuthEnv(githubToken)...)

		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		output, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("git ls-remote: %w: %s", err, stderr.Bytes())
		}
		return parseLsRemote(output, branch)
	}
}

// parseLsRemote takes only the line whose ref is exactly refs/heads/<branch> and accepts only a full SHA.
func parseLsRemote(output []byte, branch string) (string, error) {
	for _, line := range bytes.Split(output, []byte("\n")) {
		parts := bytes.Fields(line)
		if len(parts) != 2 || string(parts[1]) != "refs/heads/"+branch {
			continue
		}
		if !apps.ValidSHA(string(parts[0])) {
			return "", fmt.Errorf("ls-remote returned an invalid commit for branch %s", branch)
		}
		return string(parts[0]), nil
	}
	return "", fmt.Errorf("no commit found for branch %s", branch)
}

// Status returns a human-readable build status.
func Status(record *BuildRecord) string {
	if record == nil {
		return "unknown"
	}
	return string(record.Status)
}
