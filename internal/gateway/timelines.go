package gateway

import "net/http"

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
