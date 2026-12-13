package build

import (
	"fmt"
	"strings"
	"testing"
	"time"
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
