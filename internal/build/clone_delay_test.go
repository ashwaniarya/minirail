package build

import (
	"context"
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
