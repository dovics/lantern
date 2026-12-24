package api

import (
	"errors"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// staticFS is the minimal fs interface the SPA handler needs; io/fs.FS
// satisfies it.
type staticFS = fs.FS

// spaHandler serves files from the embedded frontend build and falls back to
// index.html for client-side routes (anything without a file extension).
func spaHandler(fsys fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(fsys))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		upath := path.Clean("/" + r.URL.Path)
		name := strings.TrimPrefix(upath, "/")
		if name == "" {
			name = "index.html"
		}
		if f, err := fsys.Open(name); err == nil {
			stat, statErr := f.Stat()
			f.Close()
			if statErr == nil && !stat.IsDir() {
				// Hashed Vite assets can be cached aggressively.
				if strings.HasPrefix(name, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				fileServer.ServeHTTP(w, r)
				return
			}
		}
		// SPA fallback: serve index.html so React Router paths work.
		if path.Ext(name) != "" && !strings.HasPrefix(name, "api/") {
			// Missing static asset: return 404 rather than HTML.
			http.NotFound(w, r)
			return
		}
		index, err := fsys.Open("index.html")
		if err != nil {
			http.Error(w, "frontend not built; run `npm run build` in web/", http.StatusServiceUnavailable)
			return
		}
		defer index.Close()
		data, err := fs.ReadFile(fsys, "index.html")
		if err != nil {
			http.Error(w, "frontend index unreadable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
	})
}

var _ = errors.Is
