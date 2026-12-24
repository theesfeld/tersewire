package rss

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/theesfeld/tersewire/internal/model"
)

const (
	feedItemLimit    = 30
	maxTitleRunes    = 80
	atomNamespaceURL = "http://www.w3.org/2005/Atom"
	rssMimeType      = "application/rss+xml"
)

// Service generates strictly self-hosted, pure-Go RSS 2.0 XML feeds for public
// user timelines, hashtags, and public curated lists.
type Service struct {
	db *pgxpool.Pool
}

// New constructs a pure-Go RSS 2.0 feed generator backed by PostgreSQL.
func New(db *pgxpool.Pool) *Service {
	return &Service{db: db}
}

type rssDocument struct {
	XMLName xml.Name   `xml:"rss"`
	Version string     `xml:"version,attr"`
	AtomNS  string     `xml:"xmlns:atom,attr"`
	Channel rssChannel `xml:"channel"`
}

type rssChannel struct {
	Title         string      `xml:"title"`
	AtomLink      rssAtomLink `xml:"atom:link"`
	Link          string      `xml:"link"`
	Description   string      `xml:"description"`
	Language      string      `xml:"language,omitempty"`
	LastBuildDate string      `xml:"lastBuildDate,omitempty"`
	Items         []rssItem   `xml:"item"`
}

type rssAtomLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr"`
	Type string `xml:"type,attr"`
}

type rssItem struct {
	Title       string         `xml:"title"`
	Link        string         `xml:"link"`
	GUID        rssGUID        `xml:"guid"`
	PubDate     string         `xml:"pubDate"`
	Description string         `xml:"description"`
	Enclosures  []rssEnclosure `xml:"enclosure,omitempty"`
}

type rssGUID struct {
	IsPermaLink bool   `xml:"isPermaLink,attr"`
	Value       string `xml:",chardata"`
}

type rssEnclosure struct {
	URL    string `xml:"url,attr"`
	Length int64  `xml:"length,attr"`
	Type   string `xml:"type,attr"`
}

type feedPostRow struct {
	id          int64
	body        string
	createdAt   time.Time
	authorHandle string
	authorName  string
}

type feedMediaRow struct {
	storageKey string
	mimeType   string
	sizeBytes  int64
}

// RenderUserFeed renders an RSS 2.0 XML document containing the latest 30 public,
// non-reply, non-repost, non-deleted posts for handle.
// Suspended, missing, or protected accounts return 404 NOT_FOUND.
func (s *Service) RenderUserFeed(ctx context.Context, baseURL, instanceName, handle string) ([]byte, error) {
	base, inst := normalizeSiteMeta(baseURL, instanceName)
	cleanHandle := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(handle), "@"))
	if cleanHandle == "" {
		return nil, model.ErrNotFound("RSS feed unavailable")
	}

	var userID int64
	var canonicalHandle, displayName, bio string
	var isProtected bool
	var suspendedAt *time.Time

	err := s.db.QueryRow(ctx, `
		SELECT id, handle, display_name, bio, is_protected, suspended_at
		FROM users
		WHERE handle_lower = $1
	`, cleanHandle).Scan(&userID, &canonicalHandle, &displayName, &bio, &isProtected, &suspendedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, model.ErrNotFound("RSS feed unavailable")
		}
		return nil, fmt.Errorf("lookup rss user: %w", err)
	}
	if suspendedAt != nil || isProtected {
		return nil, model.ErrNotFound("RSS feed unavailable")
	}

	rows, err := s.db.Query(ctx, `
		SELECT p.id, p.body, p.created_at
		FROM posts p
		WHERE p.author_id = $1
		  AND p.deleted_at IS NULL
		  AND p.in_reply_to_post_id IS NULL
		  AND p.repost_of_id IS NULL
		ORDER BY p.id DESC
		LIMIT $2
	`, userID, feedItemLimit)
	if err != nil {
		return nil, fmt.Errorf("query user rss posts: %w", err)
	}
	defer rows.Close()

	posts := make([]feedPostRow, 0, feedItemLimit)
	for rows.Next() {
		var r feedPostRow
		if scanErr := rows.Scan(&r.id, &r.body, &r.createdAt); scanErr != nil {
			return nil, fmt.Errorf("scan user rss post: %w", scanErr)
		}
		r.authorHandle = canonicalHandle
		r.authorName = displayName
		posts = append(posts, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate user rss posts: %w", err)
	}

	title := fmt.Sprintf("@%s — %s", canonicalHandle, inst)
	if strings.TrimSpace(displayName) != "" {
		title = fmt.Sprintf("%s (@%s) — %s", strings.TrimSpace(displayName), canonicalHandle, inst)
	}
	desc := strings.TrimSpace(bio)
	if desc == "" {
		desc = fmt.Sprintf("Latest posts from @%s on %s", canonicalHandle, inst)
	}

	return s.buildRSS(
		ctx,
		base,
		title,
		fmt.Sprintf("%s/%s", base, url.PathEscape(canonicalHandle)),
		desc,
		fmt.Sprintf("%s/rss/users/%s.xml", base, url.PathEscape(canonicalHandle)),
		posts,
		false,
	)
}

// RenderTagFeed renders an RSS 2.0 XML document containing the latest 30 public posts
// tagged with #tag, excluding deleted posts as well as suspended and protected authors.
func (s *Service) RenderTagFeed(ctx context.Context, baseURL, instanceName, tag string) ([]byte, error) {
	base, inst := normalizeSiteMeta(baseURL, instanceName)
	cleanTag := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(tag), "#"))
	if cleanTag == "" {
		return nil, model.ErrNotFound("RSS feed unavailable")
	}

	rows, err := s.db.Query(ctx, `
		SELECT p.id, p.body, p.created_at, u.handle, u.display_name
		FROM post_hashtags ph
		JOIN posts p ON p.id = ph.post_id
		JOIN users u ON u.id = p.author_id
		WHERE ph.tag = $1
		  AND p.deleted_at IS NULL
		  AND p.repost_of_id IS NULL
		  AND u.suspended_at IS NULL
		  AND u.is_protected = FALSE
		ORDER BY p.id DESC
		LIMIT $2
	`, cleanTag, feedItemLimit)
	if err != nil {
		return nil, fmt.Errorf("query tag rss posts: %w", err)
	}
	defer rows.Close()

	posts := make([]feedPostRow, 0, feedItemLimit)
	for rows.Next() {
		var r feedPostRow
		if scanErr := rows.Scan(&r.id, &r.body, &r.createdAt, &r.authorHandle, &r.authorName); scanErr != nil {
			return nil, fmt.Errorf("scan tag rss post: %w", scanErr)
		}
		posts = append(posts, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate tag rss posts: %w", err)
	}

	return s.buildRSS(
		ctx,
		base,
		fmt.Sprintf("#%s — %s", cleanTag, inst),
		fmt.Sprintf("%s/explore?q=%%23%s", base, url.QueryEscape(cleanTag)),
		fmt.Sprintf("Latest public posts tagged #%s on %s", cleanTag, inst),
		fmt.Sprintf("%s/rss/tags/%s.xml", base, url.PathEscape(cleanTag)),
		posts,
		true,
	)
}

// RenderListFeed renders an RSS 2.0 XML document containing the latest 30 non-reply posts
// from non-protected, non-suspended members of a public curated list.
// Missing or private lists (or lists owned by suspended accounts) return 404 NOT_FOUND.
func (s *Service) RenderListFeed(ctx context.Context, baseURL, instanceName string, listID int64) ([]byte, error) {
	base, inst := normalizeSiteMeta(baseURL, instanceName)
	if listID <= 0 {
		return nil, model.ErrNotFound("RSS feed unavailable")
	}

	var listName, listDesc, ownerHandle string
	var isPrivate bool
	var ownerSuspendedAt *time.Time

	err := s.db.QueryRow(ctx, `
		SELECT l.name, l.description, l.is_private, u.handle, u.suspended_at
		FROM lists l
		JOIN users u ON u.id = l.owner_id
		WHERE l.id = $1
	`, listID).Scan(&listName, &listDesc, &isPrivate, &ownerHandle, &ownerSuspendedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, model.ErrNotFound("RSS feed unavailable")
		}
		return nil, fmt.Errorf("lookup rss list: %w", err)
	}
	if isPrivate || ownerSuspendedAt != nil {
		return nil, model.ErrNotFound("RSS feed unavailable")
	}

	rows, err := s.db.Query(ctx, `
		SELECT p.id, p.body, p.created_at, u.handle, u.display_name
		FROM list_members lm
		JOIN users u ON u.id = lm.user_id
		JOIN posts p ON p.author_id = u.id
		WHERE lm.list_id = $1
		  AND p.deleted_at IS NULL
		  AND p.in_reply_to_post_id IS NULL
		  AND p.repost_of_id IS NULL
		  AND u.suspended_at IS NULL
		  AND u.is_protected = FALSE
		ORDER BY p.id DESC
		LIMIT $2
	`, listID, feedItemLimit)
	if err != nil {
		return nil, fmt.Errorf("query list rss posts: %w", err)
	}
	defer rows.Close()

	posts := make([]feedPostRow, 0, feedItemLimit)
	for rows.Next() {
		var r feedPostRow
		if scanErr := rows.Scan(&r.id, &r.body, &r.createdAt, &r.authorHandle, &r.authorName); scanErr != nil {
			return nil, fmt.Errorf("scan list rss post: %w", scanErr)
		}
		posts = append(posts, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate list rss posts: %w", err)
	}

	desc := strings.TrimSpace(listDesc)
	if desc == "" {
		desc = fmt.Sprintf("Curated list %q by @%s on %s", strings.TrimSpace(listName), ownerHandle, inst)
	}

	return s.buildRSS(
		ctx,
		base,
		fmt.Sprintf("%s — %s", strings.TrimSpace(listName), inst),
		fmt.Sprintf("%s/lists/%d", base, listID),
		desc,
		fmt.Sprintf("%s/rss/lists/%d.xml", base, listID),
		posts,
		true,
	)
}

func (s *Service) buildRSS(
	ctx context.Context,
	baseURL string,
	title string,
	link string,
	description string,
	selfURL string,
	posts []feedPostRow,
	prefixAuthor bool,
) ([]byte, error) {
	postIDs := make([]int64, len(posts))
	for i, p := range posts {
		postIDs[i] = p.id
	}

	mediaByPost, err := s.batchLoadMedia(ctx, postIDs)
	if err != nil {
		return nil, err
	}

	lastBuild := time.Now().UTC()
	if len(posts) > 0 {
		lastBuild = posts[0].createdAt.UTC()
	}

	items := make([]rssItem, 0, len(posts))
	for _, p := range posts {
		permalink := fmt.Sprintf("%s/%s/status/%s", baseURL, url.PathEscape(p.authorHandle), strconv.FormatInt(p.id, 10))
		cleanBody := sanitizeXMLText(p.body)
		itemTitle := buildItemTitle(p.authorHandle, cleanBody, prefixAuthor, len(mediaByPost[p.id]) > 0)

		var enclosures []rssEnclosure
		for _, m := range mediaByPost[p.id] {
			enclosures = append(enclosures, rssEnclosure{
				URL:    fmt.Sprintf("%s/media/%s", baseURL, strings.TrimPrefix(m.storageKey, "/")),
				Length: m.sizeBytes,
				Type:   m.mimeType,
			})
		}

		items = append(items, rssItem{
			Title: itemTitle,
			Link:  permalink,
			GUID: rssGUID{
				IsPermaLink: true,
				Value:       permalink,
			},
			PubDate:     p.createdAt.UTC().Format(time.RFC1123Z),
			Description: cleanBody,
			Enclosures:  enclosures,
		})
	}

	doc := rssDocument{
		Version: "2.0",
		AtomNS:  atomNamespaceURL,
		Channel: rssChannel{
			Title:         sanitizeXMLText(title),
			Link:          link,
			Description:   sanitizeXMLText(description),
			Language:      "en",
			LastBuildDate: lastBuild.Format(time.RFC1123Z),
			AtomLink: rssAtomLink{
				Href: selfURL,
				Rel:  "self",
				Type: rssMimeType,
			},
			Items: items,
		},
	}

	var buf bytes.Buffer
	buf.WriteString(xml.Header)
	enc := xml.NewEncoder(&buf)
	enc.Indent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return nil, fmt.Errorf("encode rss xml: %w", err)
	}
	buf.WriteByte('\n')
	return buf.Bytes(), nil
}

func (s *Service) batchLoadMedia(ctx context.Context, postIDs []int64) (map[int64][]feedMediaRow, error) {
	out := make(map[int64][]feedMediaRow)
	if len(postIDs) == 0 {
		return out, nil
	}

	rows, err := s.db.Query(ctx, `
		SELECT pm.post_id, m.storage_key, m.mime_type, m.size_bytes
		FROM post_media pm
		JOIN media m ON m.id = pm.media_id
		WHERE pm.post_id = ANY($1::bigint[])
		ORDER BY pm.post_id ASC, pm.position ASC
	`, postIDs)
	if err != nil {
		return nil, fmt.Errorf("batch load rss media: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var postID int64
		var m feedMediaRow
		if scanErr := rows.Scan(&postID, &m.storageKey, &m.mimeType, &m.sizeBytes); scanErr != nil {
			return nil, fmt.Errorf("scan rss media: %w", scanErr)
		}
		out[postID] = append(out[postID], m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate rss media: %w", err)
	}
	return out, nil
}

func normalizeSiteMeta(baseURL, instanceName string) (string, string) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = "http://localhost:8080"
	}
	inst := strings.TrimSpace(instanceName)
	if inst == "" {
		inst = "Tersewire"
	}
	return base, inst
}

func buildItemTitle(handle, body string, prefixAuthor, hasMedia bool) string {
	firstLine := strings.TrimSpace(body)
	if idx := strings.IndexAny(firstLine, "\r\n"); idx >= 0 {
		firstLine = strings.TrimSpace(firstLine[:idx])
	}
	if firstLine == "" {
		if hasMedia {
			return fmt.Sprintf("@%s shared media", handle)
		}
		return fmt.Sprintf("Post by @%s", handle)
	}

	summary := truncateRunes(firstLine, maxTitleRunes)
	if prefixAuthor {
		return fmt.Sprintf("@%s: %s", handle, summary)
	}
	return summary
}

func truncateRunes(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max-1]) + "…"
}

// sanitizeXMLText strips XML 1.0 disallowed control characters while preserving tabs and newlines.
func sanitizeXMLText(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == utf8.RuneError {
			continue
		}
		if r < 0x20 && r != '\t' && r != '\n' && r != '\r' {
			continue
		}
		if r == 0xFFFE || r == 0xFFFF {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
