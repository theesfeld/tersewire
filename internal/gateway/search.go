package gateway

import (
	"net/http"
	"strings"

	"github.com/theesfeld/tersewire/internal/model"
)

type activeTagsResponse struct {
	Tags []model.ActiveTag `json:"tags"`
}

func (g *gateway) handleSearch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	searchType := strings.TrimSpace(strings.ToLower(r.URL.Query().Get("type")))
	if searchType == "" {
		searchType = "latest"
	}

	cursor, limit, err := parseCursorAndLimit(r, defaultPageLimit)
	if err != nil {
		writeError(w, err)
		return
	}

	viewerID := viewerIDFromContext(r.Context())

	switch searchType {
	case "latest":
		page, err := g.svc.Earlybird.SearchPosts(r.Context(), q, viewerID, cursor, limit)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, page)

	case "people":
		page, err := g.svc.Earlybird.SearchPeople(r.Context(), q, viewerID, cursor, limit)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, page)

	default:
		writeError(w, model.ErrValidation("Search type must be 'latest' or 'people'"))
	}
}

func (g *gateway) handleActiveTags(w http.ResponseWriter, r *http.Request) {
	_, limit, err := parseCursorAndLimit(r, 10)
	if err != nil {
		writeError(w, err)
		return
	}

	tags, err := g.svc.Earlybird.GetActiveTags(r.Context(), limit)
	if err != nil {
		writeError(w, err)
		return
	}
	if tags == nil {
		tags = []model.ActiveTag{}
	}

	writeJSON(w, http.StatusOK, activeTagsResponse{Tags: tags})
}
