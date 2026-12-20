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
