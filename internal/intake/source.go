package intake

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Source is a target materialized as a local directory (Section 6.1).
type Source struct {
	Kind   string `json:"kind"` // local | github | image | compose
	Ref    string `json:"ref"`
	Dir    string `json:"dir"`
	Commit string `json:"commit,omitempty"`
	Subdir string `json:"subdir,omitempty"`
	// Note says what Redline generated (for example a drafted target.yaml).
	Note string `json:"note,omitempty"`
}

// GitHubRef is a parsed GitHub repo link.
type GitHubRef struct {
	CloneURL string
	Owner    string
	Repo     string
	Ref      string
	Subdir   string
}

// ParseGitHubURL parses https://github.com/<owner>/<repo>[.git][:subdir][#ref[:subdir]].
// It returns ok=false for anything that is not a github.com repo link.
func ParseGitHubURL(s string) (GitHubRef, bool) {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return GitHubRef{}, false
	}
	h := strings.ToLower(u.Host)
	if h != "github.com" && h != "www.github.com" {
		return GitHubRef{}, false
	}
	p := strings.Trim(u.Path, "/")
	var g GitHubRef
	if i := strings.Index(p, ":"); i >= 0 {
		g.Subdir = p[i+1:]
		p = p[:i]
	}
	parts := strings.Split(p, "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return GitHubRef{}, false
	}
	// Also accept .../tree/<ref>/<subdir> as copied from the browser.
	if len(parts) >= 4 && parts[2] == "tree" {
		g.Ref = parts[3]
		if len(parts) > 4 {
			g.Subdir = strings.Join(parts[4:], "/")
		}
	} else if len(parts) > 2 {
		return GitHubRef{}, false
	}
	g.Owner, g.Repo = parts[0], strings.TrimSuffix(parts[1], ".git")
	if f := u.Fragment; f != "" {
		if i := strings.Index(f, ":"); i >= 0 {
			g.Ref, g.Subdir = f[:i], f[i+1:]
		} else {
			g.Ref = f
		}
	}
	if strings.Contains(g.Subdir, "..") {
		return GitHubRef{}, false
	}
	g.Subdir = strings.Trim(filepath.Clean("/"+g.Subdir), "/")
	if g.Subdir == "." {
		g.Subdir = ""
	}
	if strings.Contains(g.Subdir, "..") || !validRefRE.MatchString(g.Ref) {
		return GitHubRef{}, false
	}
	g.CloneURL = "https://github.com/" + g.Owner + "/" + g.Repo + ".git"
	return g, true
}

var validRefRE = regexp.MustCompile(`^[A-Za-z0-9._/-]*$`)

// imageRefRE matches a container image reference (name[:tag][@digest]).
var imageRefRE = regexp.MustCompile(`^([a-z0-9]+([._-][a-z0-9]+)*(:[0-9]+)?/)*[a-z0-9]+([._-][a-z0-9]+)*(:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(@sha256:[a-f0-9]{64})?$`)

// ParseImageRef returns the image reference if s names one: either with an
// explicit "image:" or "docker://" prefix, or a bare reference that has a
// tag, digest, or registry path and is not an existing local path.
func ParseImageRef(s string) (string, bool) {
	for _, p := range []string{"image:", "docker://"} {
		if strings.HasPrefix(s, p) {
			r := strings.TrimPrefix(s, p)
			return r, imageRefRE.MatchString(r)
		}
	}
	if _, err := os.Stat(s); err == nil {
		return "", false
	}
	if strings.HasPrefix(s, ".") || strings.HasPrefix(s, "/") || strings.HasPrefix(s, "~") {
		return "", false
	}
	if !(strings.Contains(s, ":") || strings.Contains(s, "@") || strings.Contains(s, "/")) {
		return "", false
	}
	return s, imageRefRE.MatchString(s)
}

// Materialize turns a target reference into a local directory Redline can
// build: a local directory as is; a GitHub repo cloned (shallow, read-only)
// under workDir; a container image as a one-service compose project; a
// compose file path as a copy of its directory with the file as
// compose.yaml. URL-mode targets are not handled here.
func Materialize(ctx context.Context, ref, workDir string) (Source, error) {
	if g, ok := ParseGitHubURL(ref); ok {
		return materializeGitHub(ctx, g, ref, workDir)
	}
	if img, ok := ParseImageRef(ref); ok {
		return materializeImage(ctx, img, ref, workDir)
	}
	abs, err := filepath.Abs(ref)
	if err != nil {
		return Source{}, err
	}
	st, err := os.Stat(abs)
	if err != nil {
		return Source{}, fmt.Errorf("target %q: not a directory, compose file, GitHub repo URL, or image reference: %w", ref, err)
	}
	if st.IsDir() {
		return Source{Kind: "local", Ref: ref, Dir: abs}, nil
	}
	ext := strings.ToLower(filepath.Ext(abs))
	if ext != ".yaml" && ext != ".yml" {
		return Source{}, fmt.Errorf("target %q is a file but not a compose file (.yaml/.yml)", ref)
	}
	dst := filepath.Join(workDir, "compose-"+shortHash(abs))
	if err := os.RemoveAll(dst); err != nil {
		return Source{}, err
	}
	if err := copyTree(filepath.Dir(abs), dst); err != nil {
		return Source{}, err
	}
	b, err := os.ReadFile(abs)
	if err != nil {
		return Source{}, err
	}
	for _, n := range []string{"compose.yml", "docker-compose.yaml", "docker-compose.yml"} {
		os.Remove(filepath.Join(dst, n))
	}
	if err := os.WriteFile(filepath.Join(dst, "compose.yaml"), b, 0o644); err != nil {
		return Source{}, err
	}
	return Source{Kind: "compose", Ref: ref, Dir: dst, Note: "copied " + filepath.Dir(abs) + " with " + filepath.Base(abs) + " as compose.yaml"}, nil
}

func materializeGitHub(ctx context.Context, g GitHubRef, ref, workDir string) (Source, error) {
	if _, err := exec.LookPath("git"); err != nil {
		return Source{}, errors.New("GitHub targets need git on PATH")
	}
	dst := filepath.Join(workDir, "github-"+shortHash(g.CloneURL+"#"+g.Ref))
	if _, err := os.Stat(filepath.Join(dst, ".git")); err != nil {
		os.RemoveAll(dst)
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			return Source{}, err
		}
		cctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		args := []string{"clone", "--depth", "1", "--quiet"}
		if g.Ref != "" && !isHexSHA(g.Ref) {
			args = append(args, "--branch", g.Ref)
		}
		args = append(args, g.CloneURL, dst)
		cmd := exec.CommandContext(cctx, "git", args...)
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			return Source{}, fmt.Errorf("git clone %s: %v: %s", g.CloneURL, err, strings.TrimSpace(string(out)))
		}
		if isHexSHA(g.Ref) {
			for _, a := range [][]string{{"fetch", "--depth", "1", "--quiet", "origin", g.Ref}, {"checkout", "--quiet", g.Ref}} {
				c := exec.CommandContext(cctx, "git", a...)
				c.Dir = dst
				c.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
				if out, err := c.CombinedOutput(); err != nil {
					return Source{}, fmt.Errorf("git %s: %v: %s", a[0], err, strings.TrimSpace(string(out)))
				}
			}
		}
		// Read-only: the investigation works on its own worktree copy.
		_ = filepath.Walk(dst, func(p string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
				_ = os.Chmod(p, info.Mode().Perm()&^0o222)
			}
			return nil
		})
	}
	c := exec.CommandContext(ctx, "git", "rev-parse", "HEAD")
	c.Dir = dst
	out, _ := c.Output()
	dir := dst
	if g.Subdir != "" {
		dir = filepath.Join(dst, filepath.FromSlash(g.Subdir))
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			return Source{}, fmt.Errorf("subdir %q not found in %s", g.Subdir, g.CloneURL)
		}
	}
	return Source{Kind: "github", Ref: ref, Dir: dir, Commit: strings.TrimSpace(string(out)), Subdir: g.Subdir}, nil
}

func isHexSHA(s string) bool {
	if len(s) < 7 || len(s) > 40 {
		return false
	}
	_, err := hex.DecodeString(s + strings.Repeat("0", len(s)%2))
	return err == nil && strings.ToLower(s) == s
}

func materializeImage(ctx context.Context, img, ref, workDir string) (Source, error) {
	dst := filepath.Join(workDir, "image-"+shortHash(img))
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return Source{}, err
	}
	port := imageExposedPort(ctx, img)
	note := fmt.Sprintf("generated a one-service compose project for image %s; entry port %d", img, port)
	compose := fmt.Sprintf("services:\n  app:\n    image: %q\n    ports: [\"%d\"]\n", img, port)
	ty := fmt.Sprintf("name: %s\nentry: app\nport: %d\nreplicas: 1\ntraffic:\n  baseline_rps: 50\n  slo_ms: 500\n", sanitizeName(img), port)
	if err := os.WriteFile(filepath.Join(dst, "compose.yaml"), []byte(compose), 0o644); err != nil {
		return Source{}, err
	}
	if err := os.WriteFile(filepath.Join(dst, "target.yaml"), []byte(ty), 0o644); err != nil {
		return Source{}, err
	}
	return Source{Kind: "image", Ref: ref, Dir: dst, Note: note}, nil
}

// imageExposedPort returns the lowest TCP port the image EXPOSEs, pulling
// metadata with docker image inspect (after a pull if needed); 8080 if none.
func imageExposedPort(ctx context.Context, img string) int {
	inspect := func() []byte {
		c, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		out, err := exec.CommandContext(c, "docker", "image", "inspect", img, "--format", "{{json .Config.ExposedPorts}}").Output()
		if err != nil {
			return nil
		}
		return out
	}
	out := inspect()
	if out == nil {
		c, cancel := context.WithTimeout(ctx, 10*time.Minute)
		_ = exec.CommandContext(c, "docker", "pull", "--quiet", img).Run()
		cancel()
		out = inspect()
	}
	var m map[string]any
	if json.Unmarshal(out, &m) == nil {
		var ports []int
		for k := range m {
			if p, proto, ok := strings.Cut(k, "/"); ok && proto == "tcp" {
				if n, err := strconv.Atoi(p); err == nil {
					ports = append(ports, n)
				}
			}
		}
		sort.Ints(ports)
		if len(ports) > 0 {
			return ports[0]
		}
	}
	return 8080
}

var nameRE = regexp.MustCompile(`[^a-z0-9-]+`)

func sanitizeName(s string) string {
	s = strings.ToLower(s)
	if i := strings.LastIndex(s, "/"); i >= 0 {
		s = s[i+1:]
	}
	s = nameRE.ReplaceAllString(s, "-")
	return strings.Trim(s, "-")
}

func shortHash(s string) string {
	h := sha1.Sum([]byte(s))
	return hex.EncodeToString(h[:6])
}

// copyTree copies src into dst, skipping private files and .git, and gives
// the owner write access so the copy can be patched.
func copyTree(src, dst string) error {
	priv := LoadPrivate(src)
	return filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if rel != "." && (priv.IsPrivate(rel) || filepath.Base(p) == ".git") {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		t := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(t, info.Mode().Perm()|0o700)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(t, os.O_RDWR|os.O_CREATE|os.O_TRUNC, info.Mode().Perm()|0o200)
		if err != nil {
			return err
		}
		defer out.Close()
		_, err = io.Copy(out, in)
		return err
	})
}

// DraftTargetYAML drafts a target.yaml for a directory that has none
// (Section 6.2): the entry is the compose service that publishes a port
// (first one), or the Dockerfile's EXPOSE port for a single-Dockerfile
// repo. It returns an error when neither gives an entry, so the caller can
// ask for .redline/target.yaml.
func DraftTargetYAML(dir string) (string, error) {
	name := sanitizeName(filepath.Base(dir))
	for _, n := range []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"} {
		b, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			continue
		}
		svcs := composePorts(string(b))
		if len(svcs) == 0 {
			break
		}
		entry, port := "", 0
		var deps []string
		for _, s := range svcs {
			if entry == "" && s.port > 0 {
				entry, port = s.name, s.port
			}
		}
		if entry == "" {
			return "", fmt.Errorf("%s: no service publishes a port; add .redline/target.yaml with entry and port", n)
		}
		for _, s := range svcs {
			if s.name != entry {
				deps = append(deps, s.name)
			}
		}
		return fmt.Sprintf("name: %s\nentry: %s\nport: %d\nreplicas: 1\ndependencies: [%s]\ntraffic:\n  baseline_rps: 50\n  slo_ms: 500\n",
			name, entry, port, strings.Join(deps, ", ")), nil
	}
	if b, err := os.ReadFile(filepath.Join(dir, "Dockerfile")); err == nil {
		port := 8080
		if m := exposeRE.FindStringSubmatch(string(b)); m != nil {
			port, _ = strconv.Atoi(m[1])
		}
		return fmt.Sprintf("name: %s\nentry: %s\nport: %d\nreplicas: 1\ntraffic:\n  baseline_rps: 50\n  slo_ms: 500\n", name, name, port), nil
	}
	return "", errors.New("no compose file or Dockerfile found; add .redline/target.yaml (Section 6.4)")
}

var exposeRE = regexp.MustCompile(`(?mi)^\s*EXPOSE\s+(\d+)`)

type composeSvcPort struct {
	name string
	port int
}

var (
	reSvcLine  = regexp.MustCompile(`^  ([A-Za-z0-9_.-]+):\s*$`)
	rePortPair = regexp.MustCompile(`"?(?:[0-9.]+:)?(\d+):(\d+)(?:/tcp)?"?|"(\d+)"`)
)

// composePorts lists services and the container port of their first
// ports: entry (short syntax, inline or block list).
func composePorts(s string) []composeSvcPort {
	var out []composeSvcPort
	in, inPorts := false, false
	for _, line := range strings.Split(s, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if !strings.HasPrefix(line, " ") {
			in = strings.HasPrefix(line, "services:")
			continue
		}
		if !in {
			continue
		}
		if m := reSvcLine.FindStringSubmatch(line); m != nil {
			out = append(out, composeSvcPort{name: m[1]})
			inPorts = false
			continue
		}
		if len(out) == 0 {
			continue
		}
		cur := &out[len(out)-1]
		if strings.HasPrefix(t, "ports:") {
			inPorts = true
			t = strings.TrimPrefix(t, "ports:")
		} else if inPorts && !strings.HasPrefix(t, "-") {
			inPorts = false
		}
		if inPorts && cur.port == 0 {
			if m := rePortPair.FindStringSubmatch(t); m != nil {
				p := m[2]
				if p == "" {
					p = m[3]
				}
				cur.port, _ = strconv.Atoi(p)
			}
		}
	}
	return out
}
