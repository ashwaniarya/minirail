package build

import "testing"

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
