package gateway

import (
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

type spaHandler struct {
	dir string
}

func newSPAHandler(staticDir string) *spaHandler {
	cleanDir, err := filepath.Abs(filepath.Clean(staticDir))
	if err != nil {
		cleanDir = filepath.Clean(staticDir)
	}
	return &spaHandler{dir: cleanDir}
}

func (s *spaHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path

	// Never intercept API, GraphQL, or media namespaces.
	if p == "/api" || strings.HasPrefix(p, "/api/") ||
		p == "/graphql" || strings.HasPrefix(p, "/graphql/") ||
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

func isWithinDir(baseDir, targetPath string) bool {
	rel, err := filepath.Rel(baseDir, targetPath)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
