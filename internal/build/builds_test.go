package build

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"minirail/internal/apps"
)

func TestTailBufferKeepsOnlyTheEnd(t *testing.T) {
	tail := &tailBuffer{max: 10}
	for i := 0; i < 50; i++ {
		fmt.Fprintf(tail, "line%02d\n", i)
	}
	got := tail.String()
	if len(got) > 10 || !strings.HasSuffix(got, "line49\n") {
		t.Fatalf("got %q", got)
	}
	if len(tail.data) > 2*tail.max {
		t.Fatalf("retained %d bytes, want at most %d", len(tail.data), 2*tail.max)
	}
}

func TestPruneBuildsKeepsNewestAndRunning(t *testing.T) {
	builder, err := NewBuilder("", "", "", "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for i := 0; i < maxBuildsPerApp+5; i++ {
		sha := fmt.Sprintf("sha%02d", i)
		status := StatusSucceeded
		if i == 0 {
			status = StatusRunning
		}
		builder.builds[buildKey("web", sha)] = &BuildRecord{AppName: "web", SHA: sha, Status: status, StartedAt: start.Add(time.Duration(i) * time.Second)}
	}
	builder.builds[buildKey("other", "x")] = &BuildRecord{AppName: "other", SHA: "x", StartedAt: start}

	builder.pruneBuilds("web")

	if got := len(builder.ListBuilds("web")); got != maxBuildsPerApp+1 {
		t.Fatalf("web builds = %d, want %d (20 newest + old running)", got, maxBuildsPerApp+1)
	}
	if builder.GetBuildStatus("web", "sha00") == nil || builder.GetBuildStatus("web", "sha01") != nil {
		t.Fatal("running record must survive, oldest finished must go")
	}
	if len(builder.ListBuilds("other")) != 1 {
		t.Fatal("other app touched")
	}
	if first := builder.ListBuilds("web")[0]; first.SHA != fmt.Sprintf("sha%02d", maxBuildsPerApp+4) {
		t.Fatalf("not newest first: %s", first.SHA)
	}
}

func TestBuildDirsArePrivate(t *testing.T) {
	buildDir := filepath.Join(t.TempDir(), "builds")
	if err := os.Mkdir(buildDir, 0755); err != nil {
		t.Fatal(err)
	}
	builder, err := NewBuilder("", "", "", "", buildDir)
	if err != nil {
		t.Fatal(err)
	}
	assertPrivate := func(dir string) {
		t.Helper()
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode().Perm(); mode != 0700 {
			t.Errorf("%s has mode %o, want 700", dir, mode)
		}
	}
	assertPrivate(buildDir)

	t.Setenv("MINIRAIL_CLONE_DELAY", "30s")
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		builder.executeBuild(ctx, apps.App{Name: "site"}, "abc123", &BuildRecord{})
	}()
	workDir := filepath.Join(buildDir, buildKey("site", "abc123"))
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(workDir); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("work dir never created")
		}
		time.Sleep(5 * time.Millisecond)
	}
	assertPrivate(workDir)
	cancel()
	<-finished
}

func TestBuildTimeoutFitsSlowBuilds(t *testing.T) {
	if BuildTimeout != 30*time.Minute {
		t.Fatalf("BuildTimeout = %s, want 30m", BuildTimeout)
	}
}
