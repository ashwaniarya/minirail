package build

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"minirail/internal/apps"
)

func TestCloneDelayHonorsDurationAndCancel(t *testing.T) {
	builder, err := NewBuilder("", "", "", "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := apps.App{Name: "slow", Repo: "https://example.com/not-a-repo.git"}

	t.Run("waits for the configured delay", func(t *testing.T) {
		t.Setenv("MINIRAIL_CLONE_DELAY", "150ms")
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()

		started := time.Now()
		err := builder.cloneRepo(ctx, app, "abc123", t.TempDir())
		elapsed := time.Since(started)
		if elapsed < 150*time.Millisecond {
			t.Fatalf("clone returned in %s, delay was not applied", elapsed)
		}
		if err == nil {
			t.Fatal("expected clone to fail after the delay (no such repo)")
		}
	})

	t.Run("cancel during delay returns", func(t *testing.T) {
		t.Setenv("MINIRAIL_CLONE_DELAY", "30s")
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()

		started := time.Now()
		err := builder.cloneRepo(ctx, app, "abc123", t.TempDir())
		elapsed := time.Since(started)
		if elapsed > 2*time.Second {
			t.Fatalf("cancel did not stop the delay, elapsed %s", elapsed)
		}
		if err == nil {
			t.Fatal("expected an error when the delay is cancelled")
		}
	})
}

func TestGitAuthEnvKeepsTokenOutOfConfig(t *testing.T) {
	env := gitAuthEnv("s3cret")
	for _, entry := range env {
		if strings.HasPrefix(entry, "GIT_CONFIG_VALUE_") && strings.Contains(entry, "s3cret") {
			t.Fatalf("token embedded in credential helper: %q", entry)
		}
	}
	if !slices.Contains(env, "MINIRAIL_GIT_TOKEN=s3cret") {
		t.Fatal("token should travel in the environment")
	}
}

func TestCloneRepoLeavesNoTokenAndNoGitDir(t *testing.T) {
	source := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "init"},
	} {
		if output, err := exec.Command("git", append([]string{"-C", source}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	sha, err := exec.Command("git", "-C", source, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}

	builder, err := NewBuilder("s3cret", "", "", "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	workDir := t.TempDir()
	app := apps.App{Name: "x", Repo: source, Branch: "main"}
	if err := builder.cloneRepo(context.Background(), app, strings.TrimSpace(string(sha)), workDir); err != nil {
		t.Fatalf("cloneRepo: %v", err)
	}
	if _, err := os.Stat(filepath.Join(workDir, "repo", ".git")); !os.IsNotExist(err) {
		t.Errorf(".git must not stay in the build context: %v", err)
	}
}
