package gateway

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/theesfeld/tersewire/internal/engagement"
	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/snowflake"
	"github.com/theesfeld/tersewire/internal/tweetypie"
)

type createPostRequest struct {
	Body            string                 `json:"body"`
	MediaIDs        []string               `json:"media_ids"`
	InReplyToPostID *string                `json:"in_reply_to_post_id"`
	QuoteOfID       *string                `json:"quote_of_id"`
	Poll            *model.CreatePollInput `json:"poll,omitempty"`
}

type postResponse struct {
	Post *model.Post `json:"post"`
}

type likeResponse struct {
	Liked     bool `json:"liked"`
	LikeCount int  `json:"like_count"`
}

type repostResponse struct {
	Reposted    bool        `json:"reposted"`
	RepostCount int         `json:"repost_count"`
	Repost      *model.Post `json:"repost,omitempty"`
}

type bookmarkResponse struct {
	Bookmarked    bool `json:"bookmarked"`
	BookmarkCount int  `json:"bookmark_count"`
}

type recordViewsRequest struct {
	PostIDs []string `json:"post_ids"`
}

type recordViewsResponse struct {
	Accepted int `json:"accepted"`
}

func (g *gateway) handleCreatePost(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	var req createPostRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	input := tweetypie.CreatePostInput{
		Body: req.Body,
	}

	if req.Poll != nil {
		if g.svc.Instance != nil && !g.svc.Instance.Policies().EnablePolls {
			writeError(w, model.ErrForbidden("Polls are disabled on this instance"))
			return
		}
		input.Poll = req.Poll
	}

	if len(req.MediaIDs) > 0 {
		input.MediaIDs = make([]int64, 0, len(req.MediaIDs))
		for _, raw := range req.MediaIDs {
			mid, err := snowflake.ParseID(strings.TrimSpace(raw))
			if err != nil {
				writeError(w, model.ErrValidation("Invalid media_id"))
				return
			}
			input.MediaIDs = append(input.MediaIDs, mid)
		}
	}

	if req.InReplyToPostID != nil && strings.TrimSpace(*req.InReplyToPostID) != "" {
		pid, err := snowflake.ParseID(strings.TrimSpace(*req.InReplyToPostID))
		if err != nil {
			writeError(w, model.ErrValidation("Invalid in_reply_to_post_id"))
			return
		}
		input.InReplyToPostID = &pid
	}

	if req.QuoteOfID != nil && strings.TrimSpace(*req.QuoteOfID) != "" {
		qid, err := snowflake.ParseID(strings.TrimSpace(*req.QuoteOfID))
		if err != nil {
			writeError(w, model.ErrValidation("Invalid quote_of_id"))
			return
		}
		input.QuoteOfID = &qid
	}

	post, err := g.svc.Tweetypie.CreatePost(r.Context(), viewer.ID, input)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusCreated, postResponse{Post: post})
}

func (g *gateway) handleGetPost(w http.ResponseWriter, r *http.Request) {
	postID, err := parseSnowflakeParam(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}

	cursor, limit, err := parseCursorAndLimit(r, defaultPageLimit)
	if err != nil {
		writeError(w, err)
		return
	}

	thread, err := g.svc.Tweetypie.GetThread(r.Context(), postID, viewerIDFromContext(r.Context()), cursor, limit)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, thread)
}

func (g *gateway) handleDeletePost(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	postID, err := parseSnowflakeParam(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}

	if err := g.svc.Tweetypie.DeletePost(r.Context(), viewer.ID, postID); err != nil {
		writeError(w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (g *gateway) handleLikePost(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	postID, err := parseSnowflakeParam(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}

	liked, count, err := g.svc.Engagement.Like(r.Context(), viewer.ID, postID)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, likeResponse{
		Liked:     liked,
		LikeCount: count,
	})
}

func (g *gateway) handleUnlikePost(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	postID, err := parseSnowflakeParam(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}

	liked, count, err := g.svc.Engagement.Unlike(r.Context(), viewer.ID, postID)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, likeResponse{
		Liked:     liked,
		LikeCount: count,
	})
}

func (g *gateway) handleRepost(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	postID, err := parseSnowflakeParam(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}

	repost, err := g.svc.Tweetypie.Repost(r.Context(), viewer.ID, postID)
	if err != nil {
		writeError(w, err)
		return
	}

	count := 0
	if repost != nil && repost.RepostOf != nil {
		count = repost.RepostOf.RepostCount
	} else {
		targetID := postID
		if repost != nil && repost.RepostOfID != nil {
			targetID = *repost.RepostOfID
		}
		if orig, getErr := g.svc.Tweetypie.GetPost(r.Context(), targetID, &viewer.ID); getErr == nil && orig != nil {
			count = orig.RepostCount
		}
	}

	writeJSON(w, http.StatusOK, repostResponse{
		Reposted:    true,
		RepostCount: count,
		Repost:      repost,
	})
}

func (g *gateway) handleUnrepost(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	postID, err := parseSnowflakeParam(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}

	if err := g.svc.Tweetypie.Unrepost(r.Context(), viewer.ID, postID); err != nil {
		writeError(w, err)
		return
	}

	count := 0
	if post, getErr := g.svc.Tweetypie.GetPost(r.Context(), postID, &viewer.ID); getErr == nil && post != nil {
		if post.RepostOf != nil {
			count = post.RepostOf.RepostCount
		} else {
			count = post.RepostCount
		}
	}

	writeJSON(w, http.StatusOK, repostResponse{
		Reposted:    false,
		RepostCount: count,
	})
}

func (g *gateway) handleBookmark(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	postID, err := parseSnowflakeParam(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}

	bookmarked, count, err := g.svc.Engagement.Bookmark(r.Context(), viewer.ID, postID)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, bookmarkResponse{
		Bookmarked:    bookmarked,
		BookmarkCount: count,
	})
}

func (g *gateway) handleUnbookmark(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	postID, err := parseSnowflakeParam(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}

	bookmarked, count, err := g.svc.Engagement.Unbookmark(r.Context(), viewer.ID, postID)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, bookmarkResponse{
		Bookmarked:    bookmarked,
		BookmarkCount: count,
	})
}

func (g *gateway) handleListBookmarks(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	cursor, limit, err := parseCursorAndLimit(r, defaultPageLimit)
	if err != nil {
		writeError(w, err)
		return
	}

	qParams := r.URL.Query()
	folderIDRaw := strings.TrimSpace(qParams.Get("folder_id"))
	searchQuery := strings.TrimSpace(qParams.Get("q"))

	var (
		ids        []int64
		nextCursor int64
		hasMore    bool
	)

	if g.svc.Power != nil && (folderIDRaw != "" || searchQuery != "") {
		var folderIDPtr *int64
		if folderIDRaw != "" {
			if strings.EqualFold(folderIDRaw, "unfiled") || folderIDRaw == "0" {
				zero := int64(0)
				folderIDPtr = &zero
			} else {
				fid, parseErr := snowflake.ParseID(folderIDRaw)
				if parseErr != nil {
					writeError(w, model.ErrValidation("Invalid folder_id parameter"))
					return
				}
				folderIDPtr = &fid
			}
		}
		ids, nextCursor, hasMore, err = g.svc.Power.SearchBookmarkPostIDs(r.Context(), viewer.ID, folderIDPtr, searchQuery, cursor, limit)
	} else {
		ids, nextCursor, hasMore, err = g.svc.Engagement.ListBookmarkPostIDs(r.Context(), viewer.ID, cursor, limit)
	}
	if err != nil {
		writeError(w, err)
		return
	}

	items := []model.Post{}
	if len(ids) > 0 {
		hydrated, hydErr := g.svc.Tweetypie.HydrateOrdered(r.Context(), ids, &viewer.ID)
		if hydErr != nil {
			writeError(w, hydErr)
			return
		}
		if hydrated != nil {
			items = hydrated
		}
	}

	if g.svc.Power != nil && len(items) > 0 {
		postIDs := make([]int64, len(items))
		for i := range items {
			postIDs[i] = items[i].ID
		}
		if folderMap, fErr := g.svc.Power.GetBookmarkFolderMap(r.Context(), viewer.ID, postIDs); fErr == nil {
			for i := range items {
				if folderID, ok := folderMap[items[i].ID]; ok {
					items[i].BookmarkFolderID = folderID
				}
			}
		}
	}

	page := model.CursorPage[model.Post]{
		Items:   items,
		HasMore: hasMore,
	}
	if hasMore && nextCursor > 0 {
		page.NextCursor = strconv.FormatInt(nextCursor, 10)
	}
	writeJSON(w, http.StatusOK, page)
}

func (g *gateway) handleClearBookmarks(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	if err := g.svc.Engagement.ClearBookmarks(r.Context(), viewer.ID); err != nil {
		writeError(w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (g *gateway) handleRecordViews(w http.ResponseWriter, r *http.Request) {
	if g.svc.Instance != nil && !g.svc.Instance.Policies().EnableViewCounters {
		writeJSON(w, http.StatusAccepted, recordViewsResponse{Accepted: 0})
		return
	}

	var req recordViewsRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	if len(req.PostIDs) > engagement.MaxViewsBatch {
		writeError(w, model.ErrValidation("At most 50 post_ids may be submitted per batch"))
		return
	}

	ids := make([]int64, 0, len(req.PostIDs))
	for _, raw := range req.PostIDs {
		pid, err := snowflake.ParseID(strings.TrimSpace(raw))
		if err != nil {
			writeError(w, model.ErrValidation("Invalid post_id in post_ids"))
			return
		}
		ids = append(ids, pid)
	}

	var viewerKey string
	if viewer := viewerFromContext(r.Context()); viewer != nil {
		viewerKey = engagement.ViewerKeyForUser(viewer.ID)
	} else {
		viewerKey = engagement.ViewerKeyForAnon(clientIP(r), r.UserAgent())
	}

	accepted, err := g.svc.Engagement.RecordViews(r.Context(), ids, viewerKey)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusAccepted, recordViewsResponse{Accepted: accepted})
}
