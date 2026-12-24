package gateway

import (
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/theesfeld/tersewire/internal/media"
	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/snowflake"
)

const maxMultipartOverheadBytes = 1 << 20 // 1 MiB for multipart headers + alt_text

type mediaUploadResponse struct {
	Media *model.Media `json:"media"`
}

func (g *gateway) handleUploadMedia(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	if g.svc.Media == nil {
		writeError(w, model.NewAppError(http.StatusServiceUnavailable, model.ErrCodeInternal, "Media service unavailable"))
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, media.MaxUploadBytes+maxMultipartOverheadBytes)
	if err := r.ParseMultipartForm(media.MaxUploadBytes + maxMultipartOverheadBytes); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			writeError(w, model.NewAppError(
				http.StatusRequestEntityTooLarge,
				model.ErrCodeValidationError,
				"Media upload exceeds maximum size of 10MB",
			))
			return
		}
		writeError(w, model.ErrValidation("Invalid multipart form upload"))
		return
	}
	if r.MultipartForm != nil {
		defer func() { _ = r.MultipartForm.RemoveAll() }()
	}

	file, _, err := r.FormFile("file")
	if err != nil {
		writeError(w, model.ErrValidation("Missing required 'file' field"))
		return
	}
	defer file.Close()

	altText := strings.TrimSpace(r.FormValue("alt_text"))

	uploaded, err := g.svc.Media.Upload(r.Context(), viewer.ID, file, altText)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusCreated, mediaUploadResponse{Media: uploaded})
}

func (g *gateway) handleServeMedia(w http.ResponseWriter, r *http.Request) {
	if g.svc.Media == nil {
		http.NotFound(w, r)
		return
	}

	// Support both /media/{id}.{ext} (direct local-disk fast path) and bare /media/{id}.
	filename := chi.URLParam(r, "filename")
	if filename != "" && !strings.Contains(filename, ".") {
		if id, err := snowflake.ParseID(filename); err == nil {
			if m, getErr := g.svc.Media.GetByID(r.Context(), id); getErr == nil && m != nil && m.URL != "" {
				r2 := r.Clone(r.Context())
				r2.URL.Path = m.URL
				r2.URL.RawPath = ""
				g.svc.Media.ServeHTTP(w, r2)
				return
			}
		}
	}

	g.svc.Media.ServeHTTP(w, r)
}
