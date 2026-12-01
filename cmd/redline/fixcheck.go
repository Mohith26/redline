// fixcheck.go validates a Fixer patch before it is deployed (Section 13
// step 2). After the edits are written to the investigation worktree and
// before the rebuild, every changed file gets a language-appropriate check
// run inside a throwaway container built from the image the target's own
// Dockerfile uses (so no toolchain is needed on the host):
//
//	.js .mjs .cjs  node --check <file>
//	.py            python -m py_compile <file>
//	.go            go vet ./... in the file's module (go.mod directory)
//
// A failing check is fed back to the Fixer verbatim for a retry. A check is
// skipped (and recorded as skipped) when no suitable image is present
// locally; the build and the startup probe still run after it. Nothing here
// depends on which target is under test.
package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// fixCheckExec runs one check command and returns its combined output.
// Tests replace it.
var fixCheckExec = func(ctx context.Context, name string, args []string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	return runCmdOutCombined(cctx, name, args)
}

// fixImagePresent reports whether a container image is available locally
// (checks never pull). Tests replace it.
var fixImagePresent = func(ctx context.Context, image string) bool {
	_, err := runCmdOutCombined(ctx, "docker", []string{"image", "inspect", "--format", "{{.Id}}", image})
	return err == nil
}

// fixCheck is one planned check.
type fixCheck struct {
	Lang  string   // js | py | go
	Dir   string   // worktree-relative directory mounted into the container
	File  string   // worktree-relative file (js/py) or module dir (go)
	Image string   // container image, "" when none is available
	Args  []string // docker arguments
	Label string   // short human form, e.g. "node --check src/back/server.js"
}

func checkLang(f string) string {
	switch strings.ToLower(filepath.Ext(f)) {
	case ".js", ".mjs", ".cjs":
		return "js"
	case ".py":
		return "py"
	case ".go":
		return "go"
	}
	return ""
}

var langImagePrefix = map[string]string{"js": "node", "py": "python", "go": "golang"}
var langFallbackImage = map[string]string{"js": "node:22-alpine", "py": "python:3.12-slim", "go": "golang:1.22-alpine"}

// dockerfileImages returns the FROM images of the nearest Dockerfile at or
// above dir (stopping at root), in file order.
func dockerfileImages(root, dir string) []string {
	root = filepath.Clean(root)
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		f, err := os.Open(filepath.Join(d, "Dockerfile"))
		if err == nil {
			var imgs []string
			sc := bufio.NewScanner(f)
			for sc.Scan() {
				fs := strings.Fields(sc.Text())
				if len(fs) < 2 || !strings.EqualFold(fs[0], "FROM") {
					continue
				}
				for _, w := range fs[1:] {
					if strings.HasPrefix(w, "--") {
						continue
					}
					imgs = append(imgs, w)
					break
				}
			}
			f.Close()
			return imgs
		}
		if d == root || !strings.HasPrefix(d, root) || d == filepath.Dir(d) {
			return nil
		}
	}
}

// pickImage chooses the check image for a language: the first FROM image of
// the nearest Dockerfile whose name starts with the language's toolchain
// image, else the default image, provided it is present locally.
func pickImage(ctx context.Context, root, dir, lang string) string {
	prefix := langImagePrefix[lang]
	var cands []string
	for _, img := range dockerfileImages(root, dir) {
		name := img
		if i := strings.LastIndex(name, "/"); i >= 0 {
			name = name[i+1:]
		}
		if strings.HasPrefix(name, prefix+":") || name == prefix || strings.HasPrefix(name, prefix+"@") {
			cands = append(cands, img)
		}
	}
	cands = append(cands, langFallbackImage[lang])
	for _, img := range cands {
		if fixImagePresent(ctx, img) {
			return img
		}
	}
	return ""
}

// goModDir returns the worktree-relative directory of the nearest go.mod at
// or above the file, or "" if none.
func goModDir(root, rel string) string {
	for d := filepath.Dir(rel); ; d = filepath.Dir(d) {
		if fileExists(filepath.Join(root, d, "go.mod")) {
			return d
		}
		if d == "." || d == "/" || d == "" {
			return ""
		}
	}
}

// planFixChecks builds the checks for the changed files (sorted, one per
// js/py file and one per Go module). Files in other languages get no check.
func planFixChecks(ctx context.Context, root string, changed []string) []fixCheck {
	files := append([]string(nil), changed...)
	sort.Strings(files)
	var out []fixCheck
	seenMod := map[string]bool{}
	for _, f := range files {
		lang := checkLang(f)
		if lang == "" {
			continue
		}
		c := fixCheck{Lang: lang, File: f}
		switch lang {
		case "js", "py":
			c.Dir = "."
			c.Image = pickImage(ctx, root, filepath.Join(root, filepath.Dir(f)), lang)
			if lang == "js" {
				c.Label = "node --check " + f
				c.Args = []string{"run", "--rm", "--network", "none", "-v", root + ":/w:ro", "-w", "/w", c.Image, "node", "--check", f}
			} else {
				c.Label = "python -m py_compile " + f
				c.Args = []string{"run", "--rm", "--network", "none", "-e", "PYTHONPYCACHEPREFIX=/tmp/pyc", "-v", root + ":/w:ro", "-w", "/w", c.Image, "python", "-m", "py_compile", f}
			}
		case "go":
			mod := goModDir(root, f)
			if mod == "" {
				mod = filepath.Dir(f)
			}
			if seenMod[mod] {
				continue
			}
			seenMod[mod] = true
			c.Dir, c.File = mod, mod
			c.Image = pickImage(ctx, root, filepath.Join(root, mod), lang)
			c.Label = "go vet ./... in " + mod
			c.Args = []string{"run", "--rm", "-e", "CGO_ENABLED=0", "-e", "GOTOOLCHAIN=local", "-e", "GOFLAGS=-buildvcs=false",
				"-v", filepath.Join(root, mod) + ":/src:ro", "-w", "/src", c.Image, "go", "vet", "./..."}
		}
		out = append(out, c)
	}
	return out
}

// runFixChecks runs the planned checks. It returns a one-line-per-check log
// and, on the first failure, an error whose text is what the Fixer is shown.
func runFixChecks(ctx context.Context, root string, changed []string) (string, error) {
	var log []string
	for _, c := range planFixChecks(ctx, root, changed) {
		if c.Image == "" {
			log = append(log, c.Label+": skipped (no "+langImagePrefix[c.Lang]+" image present locally)")
			continue
		}
		out, err := fixCheckExec(ctx, "docker", c.Args)
		if err != nil {
			msg := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(out, "/w/", ""), "/src/", c.Dir+"/"))
			if msg == "" {
				msg = err.Error()
			}
			log = append(log, c.Label+": FAILED")
			return strings.Join(log, "; "), fmt.Errorf("check failed (%s):\n%s", c.Label, tailStr(msg, 1200))
		}
		log = append(log, c.Label+": ok")
	}
	if len(log) == 0 {
		return "no language check applies", nil
	}
	return strings.Join(log, "; "), nil
}

func runCmdOutCombined(ctx context.Context, name string, args []string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}
