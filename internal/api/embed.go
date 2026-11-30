package api

import (
	"embed"
	"io/fs"
)

// webFS embeds the built Vite output.
// The real build pipeline runs `pnpm --prefix web build` which writes
// web/dist, and the Makefile `web` target copies that tree into
// internal/api/dist before `go build`. A placeholder index.html is
// checked in at internal/api/dist/index.html so //go:embed is always
// satisfied even on a fresh clone with no node installed.
//
//go:embed all:dist
var webFS embed.FS

// WebDist returns the sub-filesystem rooted at dist/.
func WebDist() fs.FS {
	sub, err := fs.Sub(webFS, "dist")
	if err != nil {
		// embed guarantees this works.
		panic(err)
	}
	return sub
}
