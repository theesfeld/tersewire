package gateway

import (
	"net/http"

	"github.com/theesfeld/tersewire/internal/model"
)

func (g *gateway) handleFollowingTimeline(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	cursor, limit, err := parseCursorAndLimit(r, defaultPageLimit)
	if err != nil {
		writeError(w, err)
		return
	}

	page, err := g.svc.Timeline.GetFollowingTimeline(r.Context(), viewer.ID, cursor, limit)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, page)
}

func (g *gateway) handleLatestTimeline(w http.ResponseWriter, r *http.Request) {
	if g.svc.Instance != nil && !g.svc.Instance.Policies().EnableGlobalLatestTab {
		writeError(w, model.ErrForbidden("Global latest timeline is disabled on this instance"))
		return
	}

	cursor, limit, err := parseCursorAndLimit(r, defaultPageLimit)
	if err != nil {
		writeError(w, err)
		return
	}

	page, err := g.svc.Timeline.GetLatestTimeline(r.Context(), viewerIDFromContext(r.Context()), cursor, limit)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, page)
}
