// imagecache.go reuses built images across investigations (Section 6.2:
// "Image cache reused across runs by content hash").
//
// For every compose service with a build section, Redline hashes the build
// context (file paths, modes, and contents, minus .git), the Dockerfile
// path, the build args, and the target stage, and tags the image
// rl-img-<service>-<sha12> with the label redline.managed=true. A third
// compose override pins each service to that tag; BUILD only builds
// services whose tag does not exist yet. A FIX that edits the worktree
// changes the hash, so the fixed code always gets a fresh image.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func (rc *runCtx) imageOverridePath() string {
	return filepath.Join(rc.runsDir, "compose.images.yaml")
}

type composeBuild struct {
	Context    string            `json:"context"`
	Dockerfile string            `json:"dockerfile"`
	Args       map[string]string `json:"args"`
	Target     string            `json:"target"`
}

// contextHash hashes a build context directory plus the build settings.
func contextHash(b composeBuild) (string, error) {
	h := sha256.New()
	var files []string
	err := filepath.Walk(b.Context, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() && info.Name() == ".git" {
			return filepath.SkipDir
		}
		if info.Mode().IsRegular() {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(files)
	for _, p := range files {
		rel, _ := filepath.Rel(b.Context, p)
		st, err := os.Stat(p)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s\x00%o\x00", filepath.ToSlash(rel), st.Mode().Perm())
		f, err := os.Open(p)
		if err != nil {
			return "", err
		}
		_, err = io.Copy(h, f)
		f.Close()
		if err != nil {
			return "", err
		}
		h.Write([]byte{0})
	}
	keys := make([]string, 0, len(b.Args))
	for k := range b.Args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	fmt.Fprintf(h, "dockerfile=%s\x00target=%s\x00", b.Dockerfile, b.Target)
	for _, k := range keys {
		fmt.Fprintf(h, "arg %s=%s\x00", k, b.Args[k])
	}
	return hex.EncodeToString(h.Sum(nil))[:12], nil
}

// cachedImageTag is the content-addressed tag for one service build.
func cachedImageTag(svc, hash string) string {
	n := strings.ToLower(svc)
	n = strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			return r
		}
		return '-'
	}, n)
	return "rl-img-" + n + "-" + hash
}

// prepareImageCache writes the image override and returns the services that
// still need a build (their tag does not exist yet).
func (rc *runCtx) prepareImageCache(ctx context.Context) (toBuild []string, err error) {
	path := rc.imageOverridePath()
	os.Remove(path)
	out, err := runCmdOut(ctx, "docker", rc.composeArgs("config", "--format", "json"), 60*time.Second)
	if err != nil {
		return nil, fmt.Errorf("compose config: %w", err)
	}
	var cfg struct {
		Services map[string]struct {
			Build *composeBuild `json:"build"`
		} `json:"services"`
	}
	if err := json.Unmarshal([]byte(out), &cfg); err != nil {
		return nil, fmt.Errorf("compose config json: %w", err)
	}
	names := make([]string, 0, len(cfg.Services))
	for n := range cfg.Services {
		names = append(names, n)
	}
	sort.Strings(names)
	var sb strings.Builder
	sb.WriteString("services:\n")
	any := false
	for _, n := range names {
		b := cfg.Services[n].Build
		if b == nil || b.Context == "" {
			continue
		}
		hash, err := contextHash(*b)
		if err != nil {
			return nil, fmt.Errorf("hash build context of %s: %w", n, err)
		}
		tag := cachedImageTag(n, hash)
		any = true
		sb.WriteString("  " + n + ":\n")
		sb.WriteString("    image: " + tag + "\n")
		sb.WriteString("    build:\n      labels:\n        redline.managed: \"true\"\n        redline.content_hash: \"" + hash + "\"\n")
		if exec.CommandContext(ctx, "docker", "image", "inspect", tag).Run() != nil {
			toBuild = append(toBuild, n)
		}
	}
	if !any {
		return nil, nil
	}
	if err := os.WriteFile(path, []byte(sb.String()), 0o644); err != nil {
		return nil, err
	}
	return toBuild, nil
}
