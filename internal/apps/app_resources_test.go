package apps

import (
	"reflect"
	"strings"
	"testing"
)

func TestValidateMemoryAndVolumes(t *testing.T) {
	base := App{Name: "x", Repo: "https://github.com/o/r", Branch: "main", Type: Web, Port: 8080, Root: ".", Replicas: 1}
	for _, good := range []string{"", "512m", "3g", "8g"} {
		base.Memory = good
		if err := base.Validate(); err != nil {
			t.Errorf("memory %q rejected: %v", good, err)
		}
	}
	for _, bad := range []string{"3", "9g", "32m", "1.5g", "-1g", "3G"} {
		base.Memory = bad
		if err := base.Validate(); err == nil {
			t.Errorf("memory %q should be rejected", bad)
		}
	}
	base.Memory = ""
	base.Volumes = []string{"data:/data", "cache:/var/cache/app"}
	if err := base.Validate(); err != nil {
		t.Fatalf("valid volumes rejected: %v", err)
	}
	for _, bad := range [][]string{{"data"}, {"Data:/data"}, {"data:relative"}, {"data:/"}, {"data:/a/../b"}, {"/host:/data"}, {"a:/data", "a:/other"}, {"a:/data", "b:/data"}} {
		base.Volumes = bad
		if err := base.Validate(); err == nil {
			t.Errorf("volumes %v should be rejected", bad)
		}
	}
}

func TestParseVolumesAndNames(t *testing.T) {
	got := ParseVolumes(" data:/data, cache:/cache\ndata:/data ")
	if want := []string{"data:/data", "cache:/cache"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if MemoryMB("3g") != 3072 || MemoryMB("512m") != 512 {
		t.Fatal("MemoryMB")
	}
	if VolumeName("bot", "data") != "minirail-bot-data" {
		t.Fatal("VolumeName")
	}
}

func TestValidateImage(t *testing.T) {
	digest := "@sha256:" + strings.Repeat("a", 64)
	base := App{Name: "db", Type: Worker, Port: 8080, Root: ".", Replicas: 1}
	for _, good := range []string{"postgres", "postgres:17", "pgvector/pgvector:pg17", "ghcr.io/owner/my_app__x:v1.2-rc.1", "localhost:5000/x", "redis:8" + digest, "redis" + digest} {
		base.Image = good
		if err := base.Validate(); err != nil {
			t.Errorf("image %q rejected: %v", good, err)
		}
	}
	for _, bad := range []string{"-v", "--privileged", "-v/x:1", "a b", "postgres:17 --privileged", "postgres:17\n", "Postgres:17", "a/../b", "/abs", "a//b", "x:", "x:-1", "x@sha256:abc", "https://docker.io/x", "$(id)", strings.Repeat("a", 256)} {
		base.Image = bad
		if err := base.Validate(); err == nil {
			t.Errorf("image %q should be rejected", bad)
		}
	}
}

func TestValidateNeedsExactlyOneOfRepoAndImage(t *testing.T) {
	base := App{Name: "x", Branch: "main", Type: Web, Port: 8080, Root: ".", Replicas: 1}
	if err := base.Validate(); err == nil {
		t.Error("an app with no repo and no image should be rejected")
	}
	base.Repo = "https://github.com/o/r"
	if err := base.Validate(); err != nil {
		t.Errorf("repo app rejected: %v", err)
	}
	base.Image = "postgres:17"
	if err := base.Validate(); err == nil {
		t.Error("an app with a repo and an image should be rejected")
	}
}

func TestValidateProjectUsesAppNameRules(t *testing.T) {
	base := App{Name: "x", Repo: "https://github.com/o/r", Branch: "main", Type: Web, Port: 8080, Root: ".", Replicas: 1}
	for _, good := range []string{"", "shop", "angel-2"} {
		base.Project = good
		if err := base.Validate(); err != nil {
			t.Errorf("project %q rejected: %v", good, err)
		}
	}
	for _, bad := range []string{"Shop", "2shop", "shop-", "a_b", "a b", "minirail", "console", "a/../b", strings.Repeat("a", 31)} {
		base.Project = bad
		if err := base.Validate(); err == nil {
			t.Errorf("project %q should be rejected", bad)
		}
	}
}

func TestWithVolumesForNamesEveryNewPath(t *testing.T) {
	app := App{Name: "x", Volumes: []string{"data:/srv/", "logs:/var/log"}}
	paths := []string{"/srv", "/data", "/DATA/", "/2024", "/var/lib/a-very-long-directory-name/data", "/var/lib/a-very-long-directory-name/logs"}
	want := []string{
		"data:/srv/", "logs:/var/log", "data-2:/data", "data-3:/DATA", "data-4:/2024",
		"var-lib-a-very-long-direct:/var/lib/a-very-long-directory-name/data",
		"var-lib-a-very-long-direct-2:/var/lib/a-very-long-directory-name/logs",
	}
	got := app.WithVolumesFor(paths, nil)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if err := validateVolumes(got); err != nil {
		t.Error(err)
	}
	app.Volumes = got
	if again := app.WithVolumesFor(paths, nil); !reflect.DeepEqual(again, want) {
		t.Errorf("a second deploy changed the volumes: %q", again)
	}
}

func TestWithSavedVolumesForPutsBackOnlyNeededPaths(t *testing.T) {
	saved := []string{"data:/data/", "logs:/logs", "cache:/cache"}
	app := App{Name: "x", Volumes: []string{"fresh:/cache/"}}
	got := app.WithSavedVolumesFor([]string{"/data", "/cache", "/never-saved"}, saved)
	if want := []string{"fresh:/cache/", "data:/data/"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestVolumesOfOtherAppsAreNotReused(t *testing.T) {
	existing := []App{{Name: "shop", Volumes: []string{"db-data:/data"}}}

	typed := App{Name: "shop-db", Volumes: []string{"logs:/logs", "data:/data"}}
	if err := typed.CheckVolumesFree(existing); err == nil || !strings.Contains(err.Error(), `"data:/data"`) || !strings.Contains(err.Error(), "app shop,") {
		t.Errorf("a typed volume that belongs to shop must be rejected by name, got %v", err)
	}
	if err := typed.CheckVolumesFree(append(existing, typed)); err != nil {
		t.Errorf("a clash that is already stored must not block its app: %v", err)
	}
	if err := existing[0].CheckVolumesFree(existing); err != nil {
		t.Errorf("an app clashes with itself: %v", err)
	}

	derived := App{Name: "shop-db"}.WithVolumesFor([]string{"/data"}, existing)
	if !reflect.DeepEqual(derived, []string{"data-2:/data"}) {
		t.Errorf("a derived volume must take the next free name, got %q", derived)
	}
}
