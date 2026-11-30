package intake

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseGitHubURL(t *testing.T) {
	cases := map[string]GitHubRef{
		"https://github.com/o/r":              {Owner: "o", Repo: "r"},
		"https://github.com/o/r.git":          {Owner: "o", Repo: "r"},
		"https://github.com/o/r#v1.2":         {Owner: "o", Repo: "r", Ref: "v1.2"},
		"https://github.com/o/r#main:svc/api": {Owner: "o", Repo: "r", Ref: "main", Subdir: "svc/api"},
		"https://github.com/o/r:deploy":       {Owner: "o", Repo: "r", Subdir: "deploy"},
		"https://github.com/o/r/tree/dev/x/y": {Owner: "o", Repo: "r", Ref: "dev", Subdir: "x/y"},
		"https://www.github.com/o/r#abc1234":  {Owner: "o", Repo: "r", Ref: "abc1234"},
	}
	for in, want := range cases {
		g, ok := ParseGitHubURL(in)
		if !ok || g.Owner != want.Owner || g.Repo != want.Repo || g.Ref != want.Ref || g.Subdir != want.Subdir || g.CloneURL != "https://github.com/o/r.git" {
			t.Errorf("%s -> %+v %v", in, g, ok)
		}
	}
	for _, bad := range []string{"https://example.com/o/r", "https://github.com/o", "https://github.com/o/r/issues/3", "https://github.com/o/r#x:../../etc", "github.com/o/r", "https://github.com/o/r#a;rm"} {
		if _, ok := ParseGitHubURL(bad); ok {
			t.Errorf("%s should not parse", bad)
		}
	}
}

func TestParseImageRef(t *testing.T) {
	for _, in := range []string{"nginx:alpine", "ghcr.io/o/app:1.2", "image:nginx", "docker://redis:7", "registry.local:5000/team/svc@sha256:" + strings.Repeat("a", 64)} {
		if _, ok := ParseImageRef(in); !ok {
			t.Errorf("%s should be an image ref", in)
		}
	}
	dir := t.TempDir()
	for _, in := range []string{dir, "./x", "nginx", "Bad:Name", "../a/b"} {
		if _, ok := ParseImageRef(in); ok {
			t.Errorf("%s should not be an image ref", in)
		}
	}
}

func TestMaterializeComposeFileAndDraft(t *testing.T) {
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "stack.yml"), []byte("services:\n  web:\n    build: .\n    ports: [\"9000:8000\"]\n    depends_on: [db]\n  db:\n    image: postgres:16-alpine\n"), 0o644)
	os.WriteFile(filepath.Join(src, "truth"+".yaml"), []byte("secret\n"), 0o644)
	os.WriteFile(filepath.Join(src, "Dockerfile"), []byte("FROM scratch\nEXPOSE 8000\n"), 0o644)
	s, err := Materialize(context.Background(), filepath.Join(src, "stack.yml"), t.TempDir())
	if err != nil || s.Kind != "compose" {
		t.Fatalf("%+v %v", s, err)
	}
	if _, err := os.Stat(filepath.Join(s.Dir, "compose.yaml")); err != nil {
		t.Fatal("compose.yaml missing")
	}
	if _, err := os.Stat(filepath.Join(s.Dir, "truth"+".yaml")); err == nil {
		t.Fatal("private file copied")
	}
	d, err := DraftTargetYAML(s.Dir)
	if err != nil || !strings.Contains(d, "entry: web\nport: 8000") || !strings.Contains(d, "dependencies: [db]") {
		t.Fatalf("draft: %q %v", d, err)
	}
	// Dockerfile-only.
	only := t.TempDir()
	os.WriteFile(filepath.Join(only, "Dockerfile"), []byte("FROM scratch\nEXPOSE 7000\n"), 0o644)
	if d, err := DraftTargetYAML(only); err != nil || !strings.Contains(d, "port: 7000") {
		t.Fatalf("dockerfile draft: %q %v", d, err)
	}
	if _, err := DraftTargetYAML(t.TempDir()); err == nil {
		t.Fatal("empty dir must ask for target.yaml")
	}
	// Local dir passes through.
	if s, err := Materialize(context.Background(), only, t.TempDir()); err != nil || s.Kind != "local" || s.Dir != only {
		t.Fatalf("local: %+v %v", s, err)
	}
}

// TestMaterializeGitHubClone clones a tiny public repo read-only.
func TestMaterializeGitHubClone(t *testing.T) {
	if testing.Short() {
		t.Skip("network")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	if c, err := net.DialTimeout("tcp", "github.com:443", 3*time.Second); err != nil {
		t.Skip("no network")
	} else {
		c.Close()
	}
	work := t.TempDir()
	s, err := Materialize(context.Background(), "https://github.com/octocat/Hello-World#master", work)
	if err != nil {
		t.Fatal(err)
	}
	if s.Kind != "github" || len(s.Commit) != 40 {
		t.Fatalf("%+v", s)
	}
	st, err := os.Stat(filepath.Join(s.Dir, "README"))
	if err != nil || st.Mode().Perm()&0o222 != 0 {
		t.Fatalf("clone should be read-only: %v %v", st, err)
	}
	// A second call reuses the clone.
	if s2, err := Materialize(context.Background(), "https://github.com/octocat/Hello-World#master", work); err != nil || s2.Dir != s.Dir {
		t.Fatalf("reuse: %+v %v", s2, err)
	}
	filepath.Walk(work, func(p string, info os.FileInfo, err error) error {
		if err == nil {
			os.Chmod(p, info.Mode().Perm()|0o700)
		}
		return nil
	})
}
