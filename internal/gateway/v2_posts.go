package gateway

import (
	"net/http"
	"strconv"

	"github.com/theesfeld/tersewire/internal/model"
)

type editPostRequest struct {
	Body string `json:"body"`
}

type postHistoryResponse struct {
	Edits []model.PostEdit `json:"edits"`
}

type votePollRequest struct {
	OptionPosition *int `json:"option_position"`
}

type pollResponse struct {
	Poll *model.Poll `json:"poll"`
}

type pinPostResponse struct {
	PinnedPostID string `json:"pinned_post_id"`
}

func (g *gateway) handleEditPost(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	if g.svc.Instance != nil && !g.svc.Instance.Policies().EnablePostEditing {
		writeError(w, model.ErrForbidden("Post editing is disabled on this instance"))
		return
	}

	postID, err := parseSnowflakeParam(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}

	var req editPostRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	editWindowMin := 15
	if g.svc.Instance != nil {
		editWindowMin = g.svc.Instance.PostEditWindowMin()
	}

	post, err := g.svc.Tweetypie.EditPost(r.Context(), viewer.ID, postID, req.Body, editWindowMin)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, postResponse{Post: post})
}

func (g *gateway) handlePostEditHistory(w http.ResponseWriter, r *http.Request) {
	postID, err := parseSnowflakeParam(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}

	edits, err := g.svc.Tweetypie.GetEditHistory(r.Context(), postID, viewerIDFromContext(r.Context()))
	if err != nil {
		writeError(w, err)
		return
	}
	if edits == nil {
		edits = []model.PostEdit{}
	}

	writeJSON(w, http.StatusOK, postHistoryResponse{Edits: edits})
}

func (g *gateway) handleVotePoll(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	if g.svc.Instance != nil && !g.svc.Instance.Policies().EnablePolls {
		writeError(w, model.ErrForbidden("Polls are disabled on this instance"))
		return
	}

	postID, err := parseSnowflakeParam(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}

	var req votePollRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	if req.OptionPosition == nil {
		writeError(w, model.ErrValidation("option_position is required"))
		return
	}

	poll, err := g.svc.Tweetypie.VotePoll(r.Context(), viewer.ID, postID, *req.OptionPosition)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, pollResponse{Poll: poll})
}

func (g *gateway) handlePinPost(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	postID, err := parseSnowflakeParam(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}

	if err := g.svc.Gizmoduck.PinPost(r.Context(), viewer.ID, postID); err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, pinPostResponse{
		PinnedPostID: strconv.FormatInt(postID, 10),
	})
}

func (g *gateway) handleUnpinPost(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	if _, err := parseSnowflakeParam(r, "id"); err != nil {
		writeError(w, err)
		return
	}

	if err := g.svc.Gizmoduck.UnpinPost(r.Context(), viewer.ID); err != nil {
		writeError(w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}
