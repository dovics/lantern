// Package web embeds the built frontend (web/dist) so LANtern ships as a
// single binary. The directory is populated by `npm run build` in web/ and by
// the multi-stage Dockerfile before `go build`.
package web

import (
	"embed"
	"io/fs"
)

// dist holds the Vite build output. The placeholder file keeps the embed
// directive valid in a fresh checkout before the frontend has been built.
//
//go:embed all:dist
var dist embed.FS

// DistFS returns the embedded build output rooted at the dist directory.
func DistFS() (fs.FS, error) {
	return fs.Sub(dist, "dist")
}
