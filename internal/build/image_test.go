package build

import (
	"testing"

	"minirail/internal/apps"
)

func TestImageRef(t *testing.T) {
	if got := ImageRef("", "hello", "abc"); got != "minirail/hello:abc" {
		t.Fatalf("empty registry = %q", got)
	}
	if got := ImageRef("localhost:5000", "hello", "abc"); got != "minirail/hello:abc" {
		t.Fatalf("local registry = %q", got)
	}
	if got := ImageRef("ghcr.io/acme", "hello", "abc"); got != "ghcr.io/acme/hello:abc" {
		t.Fatalf("remote registry = %q", got)
	}
}

func TestDeployedImageRef(t *testing.T) {
	for _, test := range []struct{ image, version, want string }{
		{"", "abc", "ghcr.io/acme/db:abc"},
		{"postgres:17", "sha256:new", "postgres:17@sha256:new"},
		{"localhost:5000/x", "sha256:new", "localhost:5000/x@sha256:new"},
		{"postgres:17@sha256:old", "sha256:old", "postgres:17@sha256:old"},
	} {
		if got := DeployedImageRef("ghcr.io/acme", apps.App{Name: "db", Image: test.image}, test.version); got != test.want {
			t.Errorf("image %q: got %q, want %q", test.image, got, test.want)
		}
	}
}
