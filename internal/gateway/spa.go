package gateway

import (
	"bytes"
	"fmt"
	"html"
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
	dir      string
	embedFS  fs.FS
	basePath string
}

func normalizeSPABasePath(raw string) string {
	bp := strings.TrimRight(strings.TrimSpace(raw), "/")
	if bp != "" && !strings.HasPrefix(bp, "/") {
		bp = "/" + bp
	}
	return bp
}

func newSPAHandler(staticDir, basePath string) *spaHandler {
	bp := normalizeSPABasePath(basePath)
	trimmed := strings.TrimSpace(staticDir)
	var cleanDir string
	if trimmed != "" {
		if abs, err := filepath.Abs(filepath.Clean(trimmed)); err == nil {
			cleanDir = abs
		} else {
			cleanDir = filepath.Clean(trimmed)
		}
		if info, err := os.Stat(filepath.Join(cleanDir, "index.html")); err == nil && !info.IsDir() {
			return &spaHandler{dir: cleanDir, basePath: bp}
		}
	}

	if fsys, ok := webassets.DistFS(); ok && fsys != nil {
		return &spaHandler{embedFS: fsys, basePath: bp}
	}

	return &spaHandler{dir: cleanDir, basePath: bp}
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

	// Try serving an exact static file (excluding index.html so meta/base-path injection always runs).
	if relPath != "" && relPath != "." && relPath != "index.html" {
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

	// SPA client-side route fallback -> index.html with base-path injection.
	indexPath := filepath.Join(s.dir, "index.html")
	info, err := os.Stat(indexPath)
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}
	raw, err := os.ReadFile(indexPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	s.serveTransformedIndex(w, r, raw, info.ModTime())
}

func (s *spaHandler) serveEmbedded(w http.ResponseWriter, r *http.Request, cleanURLPath, relPath string) {
	// Try serving an exact static asset from embedded memory FS (excluding index.html).
	if relPath != "" && relPath != "." && relPath != "index.html" {
		if serveFSFile(w, r, s.embedFS, relPath, cleanURLPath) {
			return
		}
		// Missing files under /assets/* should 404 rather than return index.html.
		if strings.HasPrefix(cleanURLPath, "/assets/") {
			http.NotFound(w, r)
			return
		}
	}

	// SPA client-side route fallback -> embedded index.html with base-path injection.
	f, err := s.embedFS.Open("index.html")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	s.serveTransformedIndex(w, r, raw, info.ModTime())
}

func (s *spaHandler) serveTransformedIndex(w http.ResponseWriter, r *http.Request, raw []byte, modTime time.Time) {
	transformed := transformIndexHTML(raw, s.basePath)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, "index.html", modTime, bytes.NewReader(transformed))
}

func transformIndexHTML(raw []byte, basePath string) []byte {
	src := string(raw)
	escapedBP := html.EscapeString(basePath)
	metaTag := fmt.Sprintf(`<meta name="tersewire-base-path" content="%s" />`, escapedBP)

	if basePath != "" {
		src = strings.ReplaceAll(src, `href="/assets/`, `href="`+escapedBP+`/assets/`)
		src = strings.ReplaceAll(src, `src="/assets/`, `src="`+escapedBP+`/assets/`)
		src = strings.ReplaceAll(src, `href="/brand/`, `href="`+escapedBP+`/brand/`)
		src = strings.ReplaceAll(src, `content="/brand/`, `content="`+escapedBP+`/brand/`)
	}

	lower := strings.ToLower(src)
	if idx := strings.Index(lower, "<head>"); idx >= 0 {
		insertAt := idx + len("<head>")
		src = src[:insertAt] + "\n    " + metaTag + src[insertAt:]
	} else if idx := strings.Index(lower, "<head "); idx >= 0 {
		if closeRel := strings.IndexByte(lower[idx:], '>'); closeRel >= 0 {
			insertAt := idx + closeRel + 1
			src = src[:insertAt] + "\n    " + metaTag + src[insertAt:]
		}
	} else if idx := strings.Index(lower, "</head>"); idx >= 0 {
		src = src[:idx] + metaTag + src[idx:]
	} else if idx := strings.Index(lower, "<body"); idx >= 0 {
		src = src[:idx] + "<head>" + metaTag + "</head>" + src[idx:]
	} else {
		src = metaTag + src
	}

	return []byte(src)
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
