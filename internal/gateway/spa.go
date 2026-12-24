package gateway

import (
	"bytes"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	webassets "github.com/theesfeld/tersewire/web"
)

type spaHandler struct {
	dir     string
	embedFS fs.FS
}

func newSPAHandler(staticDir string) *spaHandler {
	trimmed := strings.TrimSpace(staticDir)
	var cleanDir string
	if trimmed != "" {
		if abs, err := filepath.Abs(filepath.Clean(trimmed)); err == nil {
			cleanDir = abs
		} else {
			cleanDir = filepath.Clean(trimmed)
		}
		if info, err := os.Stat(filepath.Join(cleanDir, "index.html")); err == nil && !info.IsDir() {
			return &spaHandler{dir: cleanDir}
		}
	}

	if fsys, ok := webassets.DistFS(); ok && fsys != nil {
		return &spaHandler{embedFS: fsys}
	}

	return &spaHandler{dir: cleanDir}
}

func (s *spaHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path

	// Never intercept API, GraphQL, RSS, or media namespaces.
	if p == "/api" || strings.HasPrefix(p, "/api/") ||
		p == "/graphql" || strings.HasPrefix(p, "/graphql/") ||
		p == "/rss" || strings.HasPrefix(p, "/rss/") ||
		p == "/media" || strings.HasPrefix(p, "/media/") {
		http.NotFound(w, r)
		return
	}

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.NotFound(w, r)
		return
	}

	cleanURLPath := path.Clean("/" + p)
	relPath := strings.TrimPrefix(cleanURLPath, "/")

	if s.embedFS != nil {
		s.serveEmbedded(w, r, cleanURLPath, relPath)
		return
	}

	if s.dir == "" {
		http.NotFound(w, r)
		return
	}

	// Try serving an exact static file if it exists inside staticDir.
	if relPath != "" && relPath != "." {
		candidate := filepath.Join(s.dir, filepath.FromSlash(relPath))
		if isWithinDir(s.dir, candidate) {
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				if strings.HasPrefix(cleanURLPath, "/assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				} else {
					w.Header().Set("Cache-Control", "public, max-age=3600")
				}
				http.ServeFile(w, r, candidate)
				return
			}
		}

		// Missing files under /assets/* should 404 rather than return index.html.
		if strings.HasPrefix(cleanURLPath, "/assets/") {
			http.NotFound(w, r)
			return
		}
	}

	// SPA client-side route fallback -> index.html.
	indexPath := filepath.Join(s.dir, "index.html")
	if info, err := os.Stat(indexPath); err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Cache-Control", "no-cache")
	http.ServeFile(w, r, indexPath)
}

func (s *spaHandler) serveEmbedded(w http.ResponseWriter, r *http.Request, cleanURLPath, relPath string) {
	// Try serving an exact static asset from embedded memory FS.
	if relPath != "" && relPath != "." {
		if serveFSFile(w, r, s.embedFS, relPath, cleanURLPath) {
			return
		}
		// Missing files under /assets/* should 404 rather than return index.html.
		if strings.HasPrefix(cleanURLPath, "/assets/") {
			http.NotFound(w, r)
			return
		}
	}

	// SPA client-side route fallback -> embedded index.html.
	w.Header().Set("Cache-Control", "no-cache")
	if !serveFSFile(w, r, s.embedFS, "index.html", "/index.html") {
		http.NotFound(w, r)
	}
}

func serveFSFile(w http.ResponseWriter, r *http.Request, fsys fs.FS, relPath, cleanURLPath string) bool {
	if !fs.ValidPath(relPath) {
		return false
	}
	f, err := fsys.Open(relPath)
	if err != nil {
		return false
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		return false
	}

	if cleanURLPath != "/index.html" {
		if strings.HasPrefix(cleanURLPath, "/assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=3600")
		}
	}

	modTime := info.ModTime()
	if rs, ok := f.(io.ReadSeeker); ok {
		http.ServeContent(w, r, info.Name(), modTime, rs)
		return true
	}

	data, err := io.ReadAll(f)
	if err != nil {
		return false
	}
	http.ServeContent(w, r, info.Name(), time.Time{}, bytes.NewReader(data))
	return true
}

func isWithinDir(baseDir, targetPath string) bool {
	rel, err := filepath.Rel(baseDir, targetPath)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
