package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode"

	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/snowflake"
	"github.com/theesfeld/tersewire/internal/tweetypie"
)

const (
	maxGQLDepth           = 16
	maxGQLExpandedFields  = 200
	maxGQLExpandSteps     = 500
	maxGQLQueryRootFields = 10
	maxGQLMutRootFields   = 5
)

type graphqlRequest struct {
	Query         string         `json:"query"`
	OperationName string         `json:"operationName"`
	Variables     map[string]any `json:"variables"`
}

type graphqlError struct {
	Message    string         `json:"message"`
	Path       []any          `json:"path,omitempty"`
	Extensions map[string]any `json:"extensions,omitempty"`
}

type graphqlResponse struct {
	Data   any            `json:"data,omitempty"`
	Errors []graphqlError `json:"errors,omitempty"`
}

func writeGraphQLBadRequest(w http.ResponseWriter, msg string) {
	writeJSON(w, http.StatusBadRequest, graphqlResponse{
		Errors: []graphqlError{toGraphQLError(model.NewAppError(http.StatusBadRequest, model.ErrCodeValidationError, msg), nil)},
	})
}

func (g *gateway) handleGraphQL(w http.ResponseWriter, r *http.Request) {
	var req graphqlRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	if strings.TrimSpace(req.Query) == "" {
		writeGraphQLBadRequest(w, "GraphQL query is required")
		return
	}

	doc, err := parseGQLDocument(req.Query)
	if err != nil {
		writeGraphQLBadRequest(w, err.Error())
		return
	}

	op, err := selectGQLOperation(doc, req.OperationName)
	if err != nil {
		writeGraphQLBadRequest(w, err.Error())
		return
	}

	fields, err := validateGQLOperation(op, doc.Fragments)
	if err != nil {
		writeGraphQLBadRequest(w, err.Error())
		return
	}

	vars := resolveGQLVariables(op, req.Variables)
	data := make(map[string]any, len(fields))
	var gqlErrors []graphqlError

	for _, field := range fields {
		alias := field.Alias
		if alias == "" {
			alias = field.Name
		}

		if field.Name == "__typename" {
			if op.OpType == "mutation" {
				data[alias] = "Mutation"
			} else {
				data[alias] = "Query"
			}
			continue
		}

		args := evalGQLArgs(field.Args, vars)
		rawVal, typeName, execErr := g.execGQLRootField(r.Context(), op.OpType, field.Name, args)
		if execErr != nil {
			gqlErrors = append(gqlErrors, toGraphQLError(execErr, []any{alias}))
			data[alias] = nil
			continue
		}

		if rawVal == nil {
			data[alias] = nil
			continue
		}

		projected, projErr := projectGQLValue(rawVal, typeName, field.Selections, doc.Fragments)
		if projErr != nil {
			gqlErrors = append(gqlErrors, toGraphQLError(projErr, []any{alias}))
			data[alias] = nil
			continue
		}
		data[alias] = projected
	}

	resp := graphqlResponse{
		Data:   data,
		Errors: gqlErrors,
	}
	writeJSON(w, http.StatusOK, resp)
}

func toGraphQLError(err error, path []any) graphqlError {
	var appErr *model.AppError
	if errors.As(err, &appErr) {
		return graphqlError{
			Message: appErr.Message,
			Path:    path,
			Extensions: map[string]any{
				"code":   string(appErr.Code),
				"status": appErr.Status,
			},
		}
	}
	return graphqlError{
		Message: "Internal server error",
		Path:    path,
		Extensions: map[string]any{
			"code":   string(model.ErrCodeInternal),
			"status": http.StatusInternalServerError,
		},
	}
}

func (g *gateway) execGQLRootField(ctx context.Context, opType, name string, args map[string]any) (any, string, error) {
	viewer := viewerFromContext(ctx)
	var viewerID *int64
	if viewer != nil {
		id := viewer.ID
		viewerID = &id
	}

	if opType == "mutation" {
		if viewer == nil {
			return nil, "", model.ErrUnauthorized("Authentication required")
		}
		switch name {
		case "createPost":
			body, _ := gqlStringArg(args, "body")
			mediaRaw, err := gqlStringSliceArg(args, "mediaIds", "media_ids")
			if err != nil {
				return nil, "", err
			}
			var mediaIDs []int64
			for _, raw := range mediaRaw {
				mid, parseErr := snowflake.ParseID(strings.TrimSpace(raw))
				if parseErr != nil {
					return nil, "", model.ErrValidation("Invalid mediaIds element")
				}
				mediaIDs = append(mediaIDs, mid)
			}
			replyID, err := gqlOptionalIDArg(args, "inReplyToPostId", "in_reply_to_post_id")
			if err != nil {
				return nil, "", err
			}
			quoteID, err := gqlOptionalIDArg(args, "quoteOfId", "quote_of_id")
			if err != nil {
				return nil, "", err
			}
			post, err := g.svc.Tweetypie.CreatePost(ctx, viewer.ID, tweetypie.CreatePostInput{
				Body:            body,
				MediaIDs:        mediaIDs,
				InReplyToPostID: replyID,
				QuoteOfID:       quoteID,
			})
			return post, "Post", err

		case "deletePost":
			postID, err := gqlRequiredIDArg(args, "id")
			if err != nil {
				return nil, "", err
			}
			if err := g.svc.Tweetypie.DeletePost(ctx, viewer.ID, postID); err != nil {
				return nil, "", err
			}
			return true, "", nil

		case "toggleLike":
			postID, err := gqlRequiredIDArg(args, "postId", "post_id", "id")
			if err != nil {
				return nil, "", err
			}
			post, err := g.svc.Tweetypie.GetPost(ctx, postID, viewerID)
			if err != nil {
				return nil, "", err
			}
			var liked bool
			var count int
			if post.Liked {
				liked, count, err = g.svc.Engagement.Unlike(ctx, viewer.ID, postID)
			} else {
				liked, count, err = g.svc.Engagement.Like(ctx, viewer.ID, postID)
			}
			if err != nil {
				return nil, "", err
			}
			return map[string]any{
				"liked":      liked,
				"like_count": count,
			}, "ToggleLikeResult", nil

		case "toggleRepost":
			postID, err := gqlRequiredIDArg(args, "postId", "post_id", "id")
			if err != nil {
				return nil, "", err
			}
			post, err := g.svc.Tweetypie.GetPost(ctx, postID, viewerID)
			if err != nil {
				return nil, "", err
			}
			if post.Reposted {
				if err := g.svc.Tweetypie.Unrepost(ctx, viewer.ID, postID); err != nil {
					return nil, "", err
				}
				count := 0
				if updated, getErr := g.svc.Tweetypie.GetPost(ctx, postID, viewerID); getErr == nil && updated != nil {
					if updated.RepostOf != nil {
						count = updated.RepostOf.RepostCount
					} else {
						count = updated.RepostCount
					}
				}
				return map[string]any{
					"reposted":     false,
					"repost_count": count,
					"repost":       nil,
				}, "ToggleRepostResult", nil
			}
			repost, err := g.svc.Tweetypie.Repost(ctx, viewer.ID, postID)
			if err != nil {
				return nil, "", err
			}
			count := 0
			if repost != nil && repost.RepostOf != nil {
				count = repost.RepostOf.RepostCount
			} else if updated, getErr := g.svc.Tweetypie.GetPost(ctx, postID, viewerID); getErr == nil && updated != nil {
				count = updated.RepostCount
			}
			return map[string]any{
				"reposted":     true,
				"repost_count": count,
				"repost":       repost,
			}, "ToggleRepostResult", nil

		case "toggleBookmark":
			postID, err := gqlRequiredIDArg(args, "postId", "post_id", "id")
			if err != nil {
				return nil, "", err
			}
			post, err := g.svc.Tweetypie.GetPost(ctx, postID, viewerID)
			if err != nil {
				return nil, "", err
			}
			var bookmarked bool
			var count int
			if post.Bookmarked {
				bookmarked, count, err = g.svc.Engagement.Unbookmark(ctx, viewer.ID, postID)
			} else {
				bookmarked, count, err = g.svc.Engagement.Bookmark(ctx, viewer.ID, postID)
			}
			if err != nil {
				return nil, "", err
			}
			return map[string]any{
				"bookmarked":     bookmarked,
				"bookmark_count": count,
			}, "ToggleBookmarkResult", nil

		case "toggleFollow":
			handle, ok := gqlStringArg(args, "handle")
			if !ok || strings.TrimSpace(handle) == "" {
				return nil, "", model.ErrValidation("handle is required")
			}
			target, err := g.svc.Gizmoduck.GetByHandle(ctx, handle)
			if err != nil {
				return nil, "", err
			}
			if g.svc.Flock != nil {
				_ = g.svc.Flock.AnnotateUsers(ctx, viewerID, []*model.User{target})
			}
			alreadyFollowing := target.IsFollowing != nil && *target.IsFollowing
			if alreadyFollowing || target.FollowRequestPending {
				if alreadyFollowing {
					removed, err := g.svc.Flock.Unfollow(ctx, viewer.ID, target.ID)
					if err != nil {
						return nil, "", err
					}
					if removed && g.svc.Timeline != nil {
						_ = g.svc.Timeline.OnUnfollow(ctx, viewer.ID, target.ID)
					}
				}
				if target.FollowRequestPending {
					if err := g.svc.Flock.CancelFollowRequest(ctx, viewer.ID, target.ID); err != nil {
						return nil, "", err
					}
				} else if viewer.ID != target.ID {
					_ = g.svc.Flock.CancelFollowRequest(ctx, viewer.ID, target.ID)
				}
				return map[string]any{"following": false, "requested": false}, "ToggleFollowResult", nil
			}
			if target.IsProtected && g.isProtectedAccountsEnabled() && target.ID != viewer.ID {
				already, fErr := g.svc.Flock.IsFollowing(ctx, viewer.ID, target.ID)
				if fErr != nil {
					return nil, "", fErr
				}
				if already {
					return map[string]any{"following": true, "requested": false}, "ToggleFollowResult", nil
				}
				created, reqErr := g.svc.Flock.RequestFollow(ctx, viewer.ID, target.ID)
				if reqErr != nil {
					return nil, "", reqErr
				}
				if created && g.svc.Notifications != nil {
					_ = g.svc.Notifications.Notify(ctx, target.ID, viewer.ID, string(model.NotificationFollowRequest), nil)
				}
				return map[string]any{"following": false, "requested": true}, "ToggleFollowResult", nil
			}
			created, err := g.svc.Flock.Follow(ctx, viewer.ID, target.ID)
			if err != nil {
				return nil, "", err
			}
			if created {
				if g.svc.Timeline != nil {
					_ = g.svc.Timeline.OnFollow(ctx, viewer.ID, target.ID)
				}
				if g.svc.Notifications != nil {
					_ = g.svc.Notifications.Notify(ctx, target.ID, viewer.ID, string(model.NotificationFollow), nil)
				}
			}
			return map[string]any{"following": true, "requested": false}, "ToggleFollowResult", nil

		default:
			return nil, "", model.ErrValidation(fmt.Sprintf("Unknown mutation field %q", name))
		}
	}

	// Queries
	switch name {
	case "serverConfig":
		return g.serverConfig(), "ServerConfig", nil

	case "homeTimeline":
		if viewer == nil {
			return nil, "", model.ErrUnauthorized("Authentication required")
		}
		cursor, err := gqlCursorArg(args)
		if err != nil {
			return nil, "", err
		}
		limit, err := gqlLimitArg(args, defaultPageLimit)
		if err != nil {
			return nil, "", err
		}
		page, err := g.svc.Timeline.GetFollowingTimeline(ctx, viewer.ID, cursor, limit)
		if err == nil && page != nil && g.svc.Power != nil && len(page.Items) > 0 {
			if filtered, fErr := g.svc.Power.FilterPosts(ctx, viewer.ID, page.Items, model.MutedWordScopeTimelines); fErr == nil {
				page.Items = filtered
			}
		}
		return page, "PostPage", err

	case "latestTimeline":
		if g.svc.Instance != nil && !g.svc.Instance.Policies().EnableGlobalLatestTab {
			return nil, "", model.ErrForbidden("Global latest timeline is disabled on this instance")
		}
		cursor, err := gqlCursorArg(args)
		if err != nil {
			return nil, "", err
		}
		limit, err := gqlLimitArg(args, defaultPageLimit)
		if err != nil {
			return nil, "", err
		}
		page, err := g.svc.Timeline.GetLatestTimeline(ctx, viewerID, cursor, limit)
		if err == nil && page != nil && viewer != nil && g.svc.Power != nil && len(page.Items) > 0 {
			if filtered, fErr := g.svc.Power.FilterPosts(ctx, viewer.ID, page.Items, model.MutedWordScopeTimelines); fErr == nil {
				page.Items = filtered
			}
		}
		return page, "PostPage", err

	case "postDetail":
		postID, err := gqlRequiredIDArg(args, "id")
		if err != nil {
			return nil, "", err
		}
		cursor, err := gqlCursorArg(args)
		if err != nil {
			return nil, "", err
		}
		limit, err := gqlLimitArg(args, defaultPageLimit)
		if err != nil {
			return nil, "", err
		}
		thread, err := g.svc.Tweetypie.GetThread(ctx, postID, viewerID, cursor, limit)
		return thread, "ThreadResponse", err

	case "userByHandle":
		handle, ok := gqlStringArg(args, "handle")
		if !ok || strings.TrimSpace(handle) == "" {
			return nil, "", model.ErrValidation("handle is required")
		}
		user, err := g.svc.Gizmoduck.GetByHandle(ctx, handle)
		if err != nil {
			var appErr *model.AppError
			if errors.As(err, &appErr) && appErr.Code == model.ErrCodeNotFound {
				return nil, "User", nil
			}
			return nil, "", err
		}
		pub := user.PublicCopy()
		if viewerID != nil && g.svc.Flock != nil {
			_ = g.svc.Flock.AnnotateUsers(ctx, viewerID, []*model.User{pub})
		}
		return pub, "User", nil

	case "searchPosts":
		q, _ := gqlStringArg(args, "query", "q")
		cursor, err := gqlCursorArg(args)
		if err != nil {
			return nil, "", err
		}
		limit, err := gqlLimitArg(args, defaultPageLimit)
		if err != nil {
			return nil, "", err
		}
		page, err := g.svc.Earlybird.SearchPosts(ctx, q, viewerID, cursor, limit)
		return page, "PostPage", err

	case "activeTags":
		limit, err := gqlLimitArg(args, 10)
		if err != nil {
			return nil, "", err
		}
		tags, err := g.svc.Earlybird.GetActiveTags(ctx, limit)
		if tags == nil {
			tags = []model.ActiveTag{}
		}
		return tags, "ActiveTag", err

	default:
		return nil, "", model.ErrValidation(fmt.Sprintf("Unknown query field %q", name))
	}
}

/* ============================================================================
 * GraphQL Argument Helpers
 * ============================================================================ */

func gqlLookupArg(args map[string]any, keys ...string) (any, bool) {
	for _, k := range keys {
		if v, ok := args[k]; ok && v != nil {
			return v, true
		}
	}
	return nil, false
}

func gqlStringArg(args map[string]any, keys ...string) (string, bool) {
	v, ok := gqlLookupArg(args, keys...)
	if !ok {
		return "", false
	}
	switch t := v.(type) {
	case string:
		return t, true
	case float64:
		return strconv.FormatInt(int64(t), 10), true
	case int64:
		return strconv.FormatInt(t, 10), true
	case int:
		return strconv.Itoa(t), true
	case json.Number:
		return t.String(), true
	default:
		return fmt.Sprint(t), true
	}
}

func gqlRequiredIDArg(args map[string]any, keys ...string) (int64, error) {
	raw, ok := gqlStringArg(args, keys...)
	if !ok || strings.TrimSpace(raw) == "" {
		return 0, model.ErrValidation(keys[0] + " is required")
	}
	id, err := snowflake.ParseID(strings.TrimSpace(raw))
	if err != nil {
		return 0, model.ErrValidation("Invalid " + keys[0])
	}
	return id, nil
}

func gqlOptionalIDArg(args map[string]any, keys ...string) (*int64, error) {
	raw, ok := gqlStringArg(args, keys...)
	if !ok || strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	id, err := snowflake.ParseID(strings.TrimSpace(raw))
	if err != nil {
		return nil, model.ErrValidation("Invalid " + keys[0])
	}
	return &id, nil
}

func gqlCursorArg(args map[string]any) (int64, error) {
	raw, ok := gqlStringArg(args, "cursor")
	if !ok || strings.TrimSpace(raw) == "" {
		return 0, nil
	}
	id, err := snowflake.ParseID(strings.TrimSpace(raw))
	if err != nil {
		return 0, model.ErrValidation("Invalid cursor")
	}
	return id, nil
}

func gqlLimitArg(args map[string]any, defaultLim int) (int, error) {
	v, ok := gqlLookupArg(args, "limit")
	if !ok {
		return defaultLim, nil
	}
	var n int
	switch t := v.(type) {
	case int:
		n = t
	case int64:
		n = int(t)
	case float64:
		n = int(t)
	case string:
		parsed, err := strconv.Atoi(strings.TrimSpace(t))
		if err != nil {
			return 0, model.ErrValidation("Invalid limit")
		}
		n = parsed
	default:
		return 0, model.ErrValidation("Invalid limit")
	}
	if n <= 0 {
		return 0, model.ErrValidation("limit must be positive")
	}
	if n > maxPageLimit {
		n = maxPageLimit
	}
	return n, nil
}

func gqlStringSliceArg(args map[string]any, keys ...string) ([]string, error) {
	v, ok := gqlLookupArg(args, keys...)
	if !ok {
		return nil, nil
	}
	switch arr := v.(type) {
	case []any:
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			if item == nil {
				continue
			}
			out = append(out, fmt.Sprint(item))
		}
		return out, nil
	case []string:
		return arr, nil
	default:
		return nil, model.ErrValidation("Expected list of strings for " + keys[0])
	}
}

/* ============================================================================
 * GraphQL Field Selection Projection (supports both camelCase and snake_case)
 * ============================================================================ */

func projectGQLValue(val any, typeName string, selections []gqlSelection, fragments map[string]*gqlFragment) (any, error) {
	rawBytes, err := json.Marshal(val)
	if err != nil {
		return nil, err
	}
	var generic any
	if err := json.Unmarshal(rawBytes, &generic); err != nil {
		return nil, err
	}
	if len(selections) == 0 {
		return generic, nil
	}
	return projectGQLNode(generic, typeName, selections, fragments, 0)
}

func projectGQLNode(node any, typeName string, selections []gqlSelection, fragments map[string]*gqlFragment, depth int) (any, error) {
	if node == nil || len(selections) == 0 {
		return node, nil
	}
	if depth > maxGQLDepth {
		return nil, model.ErrValidation(fmt.Sprintf("GraphQL selection depth exceeds maximum of %d", maxGQLDepth))
	}

	switch typed := node.(type) {
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			projected, err := projectGQLNode(item, typeName, selections, fragments, depth)
			if err != nil {
				return nil, err
			}
			out[i] = projected
		}
		return out, nil

	case map[string]any:
		state := &gqlExpandState{}
		fields, err := expandGQLSelections(selections, fragments, 0, state)
		if err != nil {
			return nil, model.ErrValidation(err.Error())
		}
		out := make(map[string]any, len(fields))
		for _, f := range fields {
			outKey := f.Alias
			if outKey == "" {
				outKey = f.Name
			}
			if f.Name == "__typename" {
				out[outKey] = typeName
				continue
			}

			val, found := lookupFieldFlexible(typed, f.Name)
			if !found {
				out[outKey] = nil
				continue
			}
			if len(f.Selections) > 0 && val != nil {
				projected, err := projectGQLNode(val, "", f.Selections, fragments, depth+1)
				if err != nil {
					return nil, err
				}
				out[outKey] = projected
			} else {
				out[outKey] = val
			}
		}
		return out, nil

	default:
		return node, nil
	}
}

func lookupFieldFlexible(m map[string]any, name string) (any, bool) {
	if v, ok := m[name]; ok {
		return v, true
	}
	snake := camelToSnake(name)
	if v, ok := m[snake]; ok {
		return v, true
	}
	camel := snakeToCamel(name)
	if v, ok := m[camel]; ok {
		return v, true
	}
	return nil, false
}

func camelToSnake(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 4)
	runes := []rune(s)
	for i, r := range runes {
		if unicode.IsUpper(r) {
			if i > 0 && (unicode.IsLower(runes[i-1]) || unicode.IsDigit(runes[i-1]) ||
				(i+1 < len(runes) && unicode.IsLower(runes[i+1]))) {
				b.WriteByte('_')
			}
			b.WriteRune(unicode.ToLower(r))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func snakeToCamel(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	upperNext := false
	for _, r := range s {
		if r == '_' {
			upperNext = true
			continue
		}
		if upperNext {
			b.WriteRune(unicode.ToUpper(r))
			upperNext = false
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

/* ============================================================================
 * Minimal Recursive-Descent GraphQL Parser (Zero External Dependencies)
 * ============================================================================ */

type gqlDocument struct {
	Operations []*gqlOperation
	Fragments  map[string]*gqlFragment
}

type gqlOperation struct {
	OpType     string // "query" or "mutation"
	Name       string
	VarDefs    []gqlVarDef
	Selections []gqlSelection
}

type gqlVarDef struct {
	Name       string
	HasDefault bool
	DefaultVal any
}

type gqlFragment struct {
	Name       string
	TypeCond   string
	Selections []gqlSelection
}

type gqlSelection struct {
	IsSpread   bool
	SpreadName string
	Alias      string
	Name       string
	Args       map[string]gqlValue
	Selections []gqlSelection
}

type gqlValueKind uint8

const (
	gqlValLiteral gqlValueKind = iota
	gqlValVariable
	gqlValList
	gqlValObject
)

type gqlValue struct {
	Kind    gqlValueKind
	Literal any
	VarName string
	List    []gqlValue
	Object  map[string]gqlValue
}

func selectGQLOperation(doc *gqlDocument, opName string) (*gqlOperation, error) {
	if len(doc.Operations) == 0 {
		return nil, errors.New("GraphQL document contains no operations")
	}
	if opName == "" {
		if len(doc.Operations) == 1 {
			return doc.Operations[0], nil
		}
		return nil, errors.New("operationName is required when document has multiple operations")
	}
	for _, op := range doc.Operations {
		if op.Name == opName {
			return op, nil
		}
	}
	return nil, fmt.Errorf("unknown operation %q", opName)
}

func resolveGQLVariables(op *gqlOperation, provided map[string]any) map[string]any {
	out := make(map[string]any, len(provided)+len(op.VarDefs))
	for _, vd := range op.VarDefs {
		if vd.HasDefault {
			out[vd.Name] = vd.DefaultVal
		}
	}
	for k, v := range provided {
		out[k] = v
	}
	return out
}

func evalGQLArgs(args map[string]gqlValue, vars map[string]any) map[string]any {
	if len(args) == 0 {
		return nil
	}
	out := make(map[string]any, len(args))
	for k, v := range args {
		out[k] = evalGQLValue(v, vars)
	}
	return out
}

func evalGQLValue(v gqlValue, vars map[string]any) any {
	switch v.Kind {
	case gqlValVariable:
		return vars[v.VarName]
	case gqlValList:
		out := make([]any, len(v.List))
		for i, item := range v.List {
			out[i] = evalGQLValue(item, vars)
		}
		return out
	case gqlValObject:
		out := make(map[string]any, len(v.Object))
		for k, item := range v.Object {
			out[k] = evalGQLValue(item, vars)
		}
		return out
	default:
		return v.Literal
	}
}

type gqlExpandState struct {
	fields int
	steps  int
}

func validateGQLOperation(op *gqlOperation, fragments map[string]*gqlFragment) ([]gqlSelection, error) {
	state := &gqlExpandState{}
	rootFields, err := expandGQLSelections(op.Selections, fragments, 0, state)
	if err != nil {
		return nil, err
	}

	maxRoot := maxGQLQueryRootFields
	if op.OpType == "mutation" {
		maxRoot = maxGQLMutRootFields
	}
	if len(rootFields) > maxRoot {
		return nil, fmt.Errorf("GraphQL %s exceeds maximum of %d root fields", op.OpType, maxRoot)
	}

	if err := validateGQLNestedSelections(rootFields, fragments, 1, state); err != nil {
		return nil, err
	}
	return rootFields, nil
}

func validateGQLNestedSelections(fields []gqlSelection, fragments map[string]*gqlFragment, depth int, state *gqlExpandState) error {
	if depth > maxGQLDepth {
		return fmt.Errorf("GraphQL selection depth exceeds maximum of %d", maxGQLDepth)
	}
	for _, f := range fields {
		if len(f.Selections) == 0 {
			continue
		}
		expanded, err := expandGQLSelections(f.Selections, fragments, depth, state)
		if err != nil {
			return err
		}
		if err := validateGQLNestedSelections(expanded, fragments, depth+1, state); err != nil {
			return err
		}
	}
	return nil
}

func expandGQLSelections(sels []gqlSelection, fragments map[string]*gqlFragment, depth int, state *gqlExpandState) ([]gqlSelection, error) {
	if depth > maxGQLDepth {
		return nil, fmt.Errorf("GraphQL selection depth exceeds maximum of %d", maxGQLDepth)
	}
	if state == nil {
		state = &gqlExpandState{}
	}
	out := make([]gqlSelection, 0, len(sels))
	for _, s := range sels {
		if s.IsSpread {
			state.steps++
			if state.steps > maxGQLExpandSteps {
				return nil, fmt.Errorf("GraphQL query exceeds maximum of %d expanded fields", maxGQLExpandedFields)
			}
			if s.SpreadName != "" {
				if frag, ok := fragments[s.SpreadName]; ok {
					expanded, err := expandGQLSelections(frag.Selections, fragments, depth+1, state)
					if err != nil {
						return nil, err
					}
					out = append(out, expanded...)
				}
			} else if len(s.Selections) > 0 {
				expanded, err := expandGQLSelections(s.Selections, fragments, depth+1, state)
				if err != nil {
					return nil, err
				}
				out = append(out, expanded...)
			}
			continue
		}
		state.fields++
		if state.fields > maxGQLExpandedFields {
			return nil, fmt.Errorf("GraphQL query exceeds maximum of %d expanded fields", maxGQLExpandedFields)
		}
		out = append(out, s)
	}
	return out, nil
}

type gqlParser struct {
	src   string
	pos   int
	depth int
}

func (p *gqlParser) enterDepth() error {
	p.depth++
	if p.depth > maxGQLDepth {
		return fmt.Errorf("GraphQL query exceeds maximum nesting depth of %d", maxGQLDepth)
	}
	return nil
}

func (p *gqlParser) leaveDepth() {
	p.depth--
}

func parseGQLDocument(src string) (*gqlDocument, error) {
	p := &gqlParser{src: src}
	doc := &gqlDocument{
		Fragments: make(map[string]*gqlFragment),
	}

	for {
		p.skipIgnored()
		if p.eof() {
			break
		}
		switch p.peek() {
		case '{':
			sels, err := p.parseSelectionSet()
			if err != nil {
				return nil, err
			}
			doc.Operations = append(doc.Operations, &gqlOperation{
				OpType:     "query",
				Selections: sels,
			})
		default:
			kw, err := p.parseName()
			if err != nil {
				return nil, err
			}
			switch kw {
			case "query", "mutation":
				op, err := p.parseOperation(kw)
				if err != nil {
					return nil, err
				}
				doc.Operations = append(doc.Operations, op)
			case "fragment":
				frag, err := p.parseFragment()
				if err != nil {
					return nil, err
				}
				doc.Fragments[frag.Name] = frag
			default:
				return nil, fmt.Errorf("unexpected token %q in GraphQL document", kw)
			}
		}
	}
	return doc, nil
}

func (p *gqlParser) parseOperation(opType string) (*gqlOperation, error) {
	op := &gqlOperation{OpType: opType}
	p.skipIgnored()
	if !p.eof() && isGQLNameStart(p.peek()) {
		name, err := p.parseName()
		if err != nil {
			return nil, err
		}
		op.Name = name
	}

	p.skipIgnored()
	if !p.eof() && p.peek() == '(' {
		defs, err := p.parseVarDefs()
		if err != nil {
			return nil, err
		}
		op.VarDefs = defs
	}

	p.skipIgnored()
	sels, err := p.parseSelectionSet()
	if err != nil {
		return nil, err
	}
	op.Selections = sels
	return op, nil
}

func (p *gqlParser) parseFragment() (*gqlFragment, error) {
	p.skipIgnored()
	name, err := p.parseName()
	if err != nil {
		return nil, err
	}
	p.skipIgnored()
	onKw, err := p.parseName()
	if err != nil || onKw != "on" {
		return nil, errors.New("expected 'on' in fragment definition")
	}
	p.skipIgnored()
	typeCond, err := p.parseName()
	if err != nil {
		return nil, err
	}
	p.skipIgnored()
	sels, err := p.parseSelectionSet()
	if err != nil {
		return nil, err
	}
	return &gqlFragment{Name: name, TypeCond: typeCond, Selections: sels}, nil
}

func (p *gqlParser) parseVarDefs() ([]gqlVarDef, error) {
	if err := p.expect('('); err != nil {
		return nil, err
	}
	var defs []gqlVarDef
	for {
		p.skipIgnored()
		if p.eof() {
			return nil, errors.New("unterminated variable definitions")
		}
		if p.peek() == ')' {
			p.pos++
			break
		}
		if err := p.expect('$'); err != nil {
			return nil, err
		}
		name, err := p.parseName()
		if err != nil {
			return nil, err
		}
		p.skipIgnored()
		if err := p.expect(':'); err != nil {
			return nil, err
		}
		if err := p.skipTypeRef(); err != nil {
			return nil, err
		}
		vd := gqlVarDef{Name: name}
		p.skipIgnored()
		if !p.eof() && p.peek() == '=' {
			p.pos++
			val, err := p.parseValue()
			if err != nil {
				return nil, err
			}
			vd.HasDefault = true
			vd.DefaultVal = evalGQLValue(val, nil)
		}
		defs = append(defs, vd)
	}
	return defs, nil
}

func (p *gqlParser) skipTypeRef() error {
	if err := p.enterDepth(); err != nil {
		return err
	}
	defer p.leaveDepth()

	p.skipIgnored()
	if p.eof() {
		return errors.New("unexpected end of input while parsing type")
	}
	if p.peek() == '[' {
		p.pos++
		if err := p.skipTypeRef(); err != nil {
			return err
		}
		p.skipIgnored()
		if err := p.expect(']'); err != nil {
			return err
		}
	} else {
		if _, err := p.parseName(); err != nil {
			return err
		}
	}
	p.skipIgnored()
	if !p.eof() && p.peek() == '!' {
		p.pos++
	}
	return nil
}

func (p *gqlParser) parseSelectionSet() ([]gqlSelection, error) {
	if err := p.enterDepth(); err != nil {
		return nil, err
	}
	defer p.leaveDepth()

	if err := p.expect('{'); err != nil {
		return nil, err
	}
	var sels []gqlSelection
	for {
		p.skipIgnored()
		if p.eof() {
			return nil, errors.New("unterminated selection set")
		}
		if p.peek() == '}' {
			p.pos++
			break
		}
		if strings.HasPrefix(p.src[p.pos:], "...") {
			p.pos += 3
			p.skipIgnored()
			if !p.eof() && p.peek() == '{' {
				sub, err := p.parseSelectionSet()
				if err != nil {
					return nil, err
				}
				sels = append(sels, gqlSelection{IsSpread: true, Selections: sub})
				continue
			}
			word, err := p.parseName()
			if err != nil {
				return nil, err
			}
			if word == "on" {
				p.skipIgnored()
				if _, err := p.parseName(); err != nil {
					return nil, err
				}
				p.skipIgnored()
				sub, err := p.parseSelectionSet()
				if err != nil {
					return nil, err
				}
				sels = append(sels, gqlSelection{IsSpread: true, Selections: sub})
			} else {
				sels = append(sels, gqlSelection{IsSpread: true, SpreadName: word})
			}
			continue
		}

		first, err := p.parseName()
		if err != nil {
			return nil, err
		}
		sel := gqlSelection{Name: first}
		p.skipIgnored()
		if !p.eof() && p.peek() == ':' {
			p.pos++
			p.skipIgnored()
			actual, err := p.parseName()
			if err != nil {
				return nil, err
			}
			sel.Alias = first
			sel.Name = actual
		}
		p.skipIgnored()
		if !p.eof() && p.peek() == '(' {
			args, err := p.parseArgs()
			if err != nil {
				return nil, err
			}
			sel.Args = args
		}
		// Skip any directives like @include(...) gracefully.
		for {
			p.skipIgnored()
			if !p.eof() && p.peek() == '@' {
				p.pos++
				if _, err := p.parseName(); err != nil {
					return nil, err
				}
				p.skipIgnored()
				if !p.eof() && p.peek() == '(' {
					if _, err := p.parseArgs(); err != nil {
						return nil, err
					}
				}
				continue
			}
			break
		}
		p.skipIgnored()
		if !p.eof() && p.peek() == '{' {
			sub, err := p.parseSelectionSet()
			if err != nil {
				return nil, err
			}
			sel.Selections = sub
		}
		sels = append(sels, sel)
	}
	return sels, nil
}

func (p *gqlParser) parseArgs() (map[string]gqlValue, error) {
	if err := p.expect('('); err != nil {
		return nil, err
	}
	args := make(map[string]gqlValue)
	for {
		p.skipIgnored()
		if p.eof() {
			return nil, errors.New("unterminated argument list")
		}
		if p.peek() == ')' {
			p.pos++
			break
		}
		name, err := p.parseName()
		if err != nil {
			return nil, err
		}
		p.skipIgnored()
		if err := p.expect(':'); err != nil {
			return nil, err
		}
		val, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		args[name] = val
	}
	return args, nil
}

func (p *gqlParser) parseValue() (gqlValue, error) {
	if err := p.enterDepth(); err != nil {
		return gqlValue{}, err
	}
	defer p.leaveDepth()

	p.skipIgnored()
	if p.eof() {
		return gqlValue{}, errors.New("unexpected end of input while parsing value")
	}

	switch ch := p.peek(); {
	case ch == '$':
		p.pos++
		name, err := p.parseName()
		if err != nil {
			return gqlValue{}, err
		}
		return gqlValue{Kind: gqlValVariable, VarName: name}, nil

	case ch == '"':
		s, err := p.parseString()
		if err != nil {
			return gqlValue{}, err
		}
		return gqlValue{Kind: gqlValLiteral, Literal: s}, nil

	case ch == '[':
		p.pos++
		var items []gqlValue
		for {
			p.skipIgnored()
			if p.eof() {
				return gqlValue{}, errors.New("unterminated list value")
			}
			if p.peek() == ']' {
				p.pos++
				break
			}
			item, err := p.parseValue()
			if err != nil {
				return gqlValue{}, err
			}
			items = append(items, item)
		}
		return gqlValue{Kind: gqlValList, List: items}, nil

	case ch == '{':
		p.pos++
		obj := make(map[string]gqlValue)
		for {
			p.skipIgnored()
			if p.eof() {
				return gqlValue{}, errors.New("unterminated object value")
			}
			if p.peek() == '}' {
				p.pos++
				break
			}
			key, err := p.parseName()
			if err != nil {
				return gqlValue{}, err
			}
			p.skipIgnored()
			if err := p.expect(':'); err != nil {
				return gqlValue{}, err
			}
			val, err := p.parseValue()
			if err != nil {
				return gqlValue{}, err
			}
			obj[key] = val
		}
		return gqlValue{Kind: gqlValObject, Object: obj}, nil

	case ch == '-' || (ch >= '0' && ch <= '9'):
		num, err := p.parseNumber()
		if err != nil {
			return gqlValue{}, err
		}
		return gqlValue{Kind: gqlValLiteral, Literal: num}, nil

	case isGQLNameStart(ch):
		word, err := p.parseName()
		if err != nil {
			return gqlValue{}, err
		}
		switch word {
		case "true":
			return gqlValue{Kind: gqlValLiteral, Literal: true}, nil
		case "false":
			return gqlValue{Kind: gqlValLiteral, Literal: false}, nil
		case "null":
			return gqlValue{Kind: gqlValLiteral, Literal: nil}, nil
		default:
			return gqlValue{Kind: gqlValLiteral, Literal: word}, nil
		}

	default:
		return gqlValue{}, fmt.Errorf("unexpected character %q in GraphQL value", ch)
	}
}

func (p *gqlParser) parseString() (string, error) {
	if strings.HasPrefix(p.src[p.pos:], `"""`) {
		p.pos += 3
		end := strings.Index(p.src[p.pos:], `"""`)
		if end < 0 {
			return "", errors.New("unterminated block string")
		}
		s := p.src[p.pos : p.pos+end]
		p.pos += end + 3
		return s, nil
	}

	if err := p.expect('"'); err != nil {
		return "", err
	}
	var b strings.Builder
	for !p.eof() {
		ch := p.src[p.pos]
		p.pos++
		if ch == '"' {
			return b.String(), nil
		}
		if ch == '\\' {
			if p.eof() {
				return "", errors.New("unterminated escape sequence in string")
			}
			esc := p.src[p.pos]
			p.pos++
			switch esc {
			case '"', '\\', '/':
				b.WriteByte(esc)
			case 'b':
				b.WriteByte('\b')
			case 'f':
				b.WriteByte('\f')
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case 'u':
				if p.pos+4 > len(p.src) {
					return "", errors.New("invalid unicode escape in string")
				}
				code, err := strconv.ParseUint(p.src[p.pos:p.pos+4], 16, 16)
				if err != nil {
					return "", errors.New("invalid unicode escape in string")
				}
				b.WriteRune(rune(code))
				p.pos += 4
			default:
				return "", fmt.Errorf("unknown escape \\%c in string", esc)
			}
			continue
		}
		b.WriteByte(ch)
	}
	return "", errors.New("unterminated string literal")
}

func (p *gqlParser) parseNumber() (any, error) {
	start := p.pos
	if p.src[p.pos] == '-' {
		p.pos++
	}
	isFloat := false
	for !p.eof() {
		ch := p.src[p.pos]
		if ch >= '0' && ch <= '9' {
			p.pos++
		} else if ch == '.' || ch == 'e' || ch == 'E' || ch == '+' || (ch == '-' && p.pos > start && (p.src[p.pos-1] == 'e' || p.src[p.pos-1] == 'E')) {
			isFloat = true
			p.pos++
		} else {
			break
		}
	}
	raw := p.src[start:p.pos]
	if isFloat {
		f, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid float %q", raw)
		}
		return f, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("invalid integer %q", raw)
	}
	return n, nil
}

func (p *gqlParser) parseName() (string, error) {
	p.skipIgnored()
	if p.eof() || !isGQLNameStart(p.peek()) {
		return "", errors.New("expected GraphQL identifier")
	}
	start := p.pos
	p.pos++
	for !p.eof() && isGQLNamePart(p.src[p.pos]) {
		p.pos++
	}
	return p.src[start:p.pos], nil
}

func (p *gqlParser) skipIgnored() {
	for !p.eof() {
		ch := p.src[p.pos]
		if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' || ch == ',' {
			p.pos++
			continue
		}
		if ch == '#' {
			for !p.eof() && p.src[p.pos] != '\n' {
				p.pos++
			}
			continue
		}
		break
	}
}

func (p *gqlParser) expect(ch byte) error {
	p.skipIgnored()
	if p.eof() || p.src[p.pos] != ch {
		return fmt.Errorf("expected %q in GraphQL query", ch)
	}
	p.pos++
	return nil
}

func (p *gqlParser) eof() bool {
	return p.pos >= len(p.src)
}

func (p *gqlParser) peek() byte {
	return p.src[p.pos]
}

func isGQLNameStart(ch byte) bool {
	return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_'
}

func isGQLNamePart(ch byte) bool {
	return isGQLNameStart(ch) || (ch >= '0' && ch <= '9')
}
