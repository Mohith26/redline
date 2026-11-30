package intake

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
)

// PrivateListFile is the per-target file in which a benchmark marks extra
// paths private (one glob per line, '#' comments, matched against the
// slash-separated path relative to the target root and against the base
// name). Private files never enter an investigation's worktree, never feed
// the deterministic extractor, and are never shown to an agent. The list file
// itself is private.
const PrivateListFile = ".redline-private"

// defaultPrivateNames are always private, case-insensitive base names: the
// bench answer key, calibration notes, the reference fix fixture, and the
// private list itself.
var defaultPrivateNames = map[string]bool{
	"truth" + ".yaml": true,
	"truth" + ".yml":  true,
	"calibration.md":  true,
	"fix.patch":       true,
	PrivateListFile:   true,
}

// IsPrivateName reports whether a path's base name is one of the default
// private names. It needs no target root, so it is safe to call on any path.
func IsPrivateName(p string) bool {
	return defaultPrivateNames[strings.ToLower(filepath.Base(p))]
}

// PrivateFilter decides which paths of one target are private.
type PrivateFilter struct {
	globs []string
}

// LoadPrivate reads <root>/.redline-private if present. A missing file means
// only the default private names apply.
func LoadPrivate(root string) *PrivateFilter {
	f := &PrivateFilter{}
	fh, err := os.Open(filepath.Join(root, PrivateListFile))
	if err != nil {
		return f
	}
	defer fh.Close()
	sc := bufio.NewScanner(fh)
	for sc.Scan() {
		line := sc.Text()
		if i := strings.Index(line, "#"); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		line = strings.TrimPrefix(line, "./")
		line = strings.TrimSuffix(line, "/")
		if line != "" {
			f.globs = append(f.globs, filepath.ToSlash(line))
		}
	}
	return f
}

// IsPrivate reports whether rel (relative to the target root) is private:
// a default private name, or a match of any glob in .redline-private against
// the relative path, any of its parent directories, or its base name.
func (f *PrivateFilter) IsPrivate(rel string) bool {
	if IsPrivateName(rel) {
		return true
	}
	if f == nil || len(f.globs) == 0 {
		return false
	}
	r := filepath.ToSlash(filepath.Clean(rel))
	base := filepath.Base(r)
	for _, g := range f.globs {
		if ok, _ := filepath.Match(g, base); ok {
			return true
		}
		// The path itself and every ancestor directory.
		for p := r; p != "." && p != "/" && p != ""; p = filepath.ToSlash(filepath.Dir(p)) {
			if ok, _ := filepath.Match(g, p); ok {
				return true
			}
		}
	}
	return false
}

// FindTargetRoot walks up from path to the nearest directory holding a
// target.yaml or a .redline-private file. It returns "" if none is found.
func FindTargetRoot(path string) string {
	d, err := filepath.Abs(path)
	if err != nil {
		return ""
	}
	if st, err := os.Stat(d); err == nil && !st.IsDir() {
		d = filepath.Dir(d)
	}
	for {
		for _, n := range []string{"target.yaml", PrivateListFile} {
			if _, err := os.Stat(filepath.Join(d, n)); err == nil {
				return d
			}
		}
		parent := filepath.Dir(d)
		if parent == d {
			return ""
		}
		d = parent
	}
}

// IsPrivatePath reports whether an absolute or relative file path is private
// for the target that contains it (found with FindTargetRoot).
func IsPrivatePath(path string) bool {
	if IsPrivateName(path) {
		return true
	}
	root := FindTargetRoot(path)
	if root == "" {
		return false
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || strings.HasPrefix(rel, "..") {
		return false
	}
	return LoadPrivate(root).IsPrivate(rel)
}
