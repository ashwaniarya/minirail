package build

import (
	"context"
	"minirail/internal/apps"
	"os"
	"path/filepath"
	"testing"
)

func TestResolveInsideRefusesEscapes(t *testing.T) {
	root := t.TempDir()
	repoDir := filepath.Join(root, "repo")
	outside := filepath.Join(root, "outside")
	for _, dir := range []string{filepath.Join(repoDir, "real"), outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(outside, "Dockerfile"), []byte("FROM scratch"), 0o644)
	os.WriteFile(filepath.Join(repoDir, "real", "Dockerfile"), []byte("FROM scratch"), 0o644)
	os.Symlink(outside, filepath.Join(repoDir, "linkroot"))
	os.Symlink(filepath.Join(outside, "Dockerfile"), filepath.Join(repoDir, "real", "Dockerfile.link"))

	if _, err := resolveInside(repoDir, "real"); err != nil {
		t.Fatalf("plain dir refused: %v", err)
	}
	if _, err := resolveInside(repoDir, "real/Dockerfile"); err != nil {
		t.Fatalf("plain file refused: %v", err)
	}
	for _, rel := range []string{"linkroot", "linkroot/Dockerfile", "real/Dockerfile.link", "../outside"} {
		if _, err := resolveInside(repoDir, rel); err == nil {
			t.Errorf("resolveInside(%q) accepted an escape", rel)
		}
	}
}

func TestBuildImageRefusesSymlinkedRoot(t *testing.T) {
	workDir := t.TempDir()
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "Dockerfile"), []byte("FROM scratch"), 0o644)
	os.MkdirAll(filepath.Join(workDir, "repo"), 0o755)
	os.Symlink(outside, filepath.Join(workDir, "repo", "app"))

	builder, err := NewBuilder("", "", "", "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := apps.App{Name: "app", Root: "app"}
	if _, _, err := builder.buildImage(context.Background(), app, "abc123", workDir); err == nil {
		t.Fatal("buildImage accepted a symlinked app root")
	}
}

func TestLsRemoteRejectsNonSHA(t *testing.T) {
	if _, err := parseLsRemote([]byte("not-a-sha\trefs/heads/main\n"), "main"); err == nil {
		t.Fatal("accepted a non-SHA")
	}
	if _, err := parseLsRemote(nil, "main"); err == nil {
		t.Fatal("accepted empty output")
	}
	sha := "0123456789abcdef0123456789abcdef01234567"
	got, err := parseLsRemote([]byte(sha+"\trefs/heads/main\n"), "main")
	if err != nil || got != sha {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestParseLsRemoteIgnoresTailMatchingImpostorBranch(t *testing.T) {
	impostor := "1111111111111111111111111111111111111111"
	real := "2222222222222222222222222222222222222222"
	output := []byte(impostor + "\trefs/heads/x/refs/heads/main\n" + real + "\trefs/heads/main\n")
	got, err := parseLsRemote(output, "main")
	if err != nil || got != real {
		t.Fatalf("got %q, %v; want %s", got, err, real)
	}
	if _, err := parseLsRemote([]byte(impostor+"\trefs/heads/x/refs/heads/main\n"), "main"); err == nil {
		t.Fatal("accepted a line whose ref is not exactly refs/heads/main")
	}
}
