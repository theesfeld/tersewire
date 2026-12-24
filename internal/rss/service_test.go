package rss

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/snowflake"
	"github.com/theesfeld/tersewire/internal/storage"
)

const defaultTestDBURL = "postgres://tersewire:tersewire@localhost:5432/tersewire?sslmode=disable"

func testDatabaseURL() string {
	if v := strings.TrimSpace(os.Getenv("DATABASE_URL")); v != "" {
		return v
	}
	return defaultTestDBURL
}

type parsedRSS struct {
	XMLName xml.Name      `xml:"rss"`
	Version string        `xml:"version,attr"`
	Channel parsedChannel `xml:"channel"`
}

type parsedChannel struct {
	Title         string          `xml:"title"`
	AtomLink      parsedAtomLink  `xml:"http://www.w3.org/2005/Atom link"`
	Link          string          `xml:"link"`
	Description   string          `xml:"description"`
	LastBuildDate string          `xml:"lastBuildDate"`
	Items         []parsedRSSItem `xml:"item"`
}

type parsedAtomLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr"`
	Type string `xml:"type,attr"`
}

type parsedRSSItem struct {
	Title       string            `xml:"title"`
	Link        string            `xml:"link"`
	GUID        parsedGUID        `xml:"guid"`
	PubDate     string            `xml:"pubDate"`
	Description string            `xml:"description"`
	Enclosures  []parsedEnclosure `xml:"enclosure"`
}

type parsedGUID struct {
	IsPermaLink bool   `xml:"isPermaLink,attr"`
	Value       string `xml:",chardata"`
}

type parsedEnclosure struct {
	URL    string `xml:"url,attr"`
	Length int64  `xml:"length,attr"`
	Type   string `xml:"type,attr"`
}

type rssTestEnv struct {
	svc  *Service
	pool *pgxpool.Pool
	sf   *snowflake.Generator
}

func setupRSSTest(t *testing.T) *rssTestEnv {
	t.Helper()
	ctx := context.Background()

	pool, err := storage.NewPostgresPool(ctx, testDatabaseURL())
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	t.Cleanup(pool.Close)

	if err := storage.RunMigrations(ctx, pool); err != nil {
		t.Fatalf("run migrations: %v", err)
	}

	sf, err := snowflake.New(1, 8)
	if err != nil {
		t.Fatalf("new snowflake: %v", err)
	}

	return &rssTestEnv{
		svc:  New(pool),
		pool: pool,
		sf:   sf,
	}
}

func (e *rssTestEnv) insertUser(t *testing.T, displayName, bio string, isProtected, suspended bool) (int64, string) {
	t.Helper()
	ctx := context.Background()
	id := e.sf.MustNextID()
	handle := fmt.Sprintf("RssUser_%d", id%1000000000)

	var suspAt *time.Time
	if suspended {
		now := time.Now().UTC()
		suspAt = &now
	}

	_, err := e.pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, bio, is_protected, suspended_at)
		VALUES ($1, $2, $3, $4, 'not-a-real-hash', $5, $6, $7, $8)
	`, id, handle, strings.ToLower(handle), strings.ToLower(handle)+"@test.local", displayName, bio, isProtected, suspAt)
	if err != nil {
		t.Fatalf("insert rss test user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = e.pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id)
	})
	return id, handle
}

func (e *rssTestEnv) insertPost(t *testing.T, authorID int64, body string, replyTo, repostOf *int64, deleted bool, hashtags []string) int64 {
	t.Helper()
	ctx := context.Background()
	id := e.sf.MustNextID()
	convID := id
	if replyTo != nil {
		convID = *replyTo
	}
	var deletedAt *time.Time
	if deleted {
		now := time.Now().UTC()
		deletedAt = &now
	}
	_, err := e.pool.Exec(ctx, `
		INSERT INTO posts (id, author_id, body, conversation_id, in_reply_to_post_id, repost_of_id, deleted_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
	`, id, authorID, body, convID, replyTo, repostOf, deletedAt)
	if err != nil {
		t.Fatalf("insert rss test post: %v", err)
	}
	for _, tag := range hashtags {
		if _, err := e.pool.Exec(ctx, `
			INSERT INTO post_hashtags (tag, post_id) VALUES ($1, $2)
		`, strings.ToLower(tag), id); err != nil {
			t.Fatalf("insert post_hashtag: %v", err)
		}
	}
	return id
}

func (e *rssTestEnv) attachMedia(t *testing.T, ownerID, postID int64, storageKey, mimeType string, sizeBytes int) {
	t.Helper()
	ctx := context.Background()
	mediaID := e.sf.MustNextID()
	_, err := e.pool.Exec(ctx, `
		INSERT INTO media (id, owner_id, storage_key, mime_type, width, height, size_bytes, alt_text)
		VALUES ($1, $2, $3, $4, 640, 480, $5, 'alt')
	`, mediaID, ownerID, storageKey, mimeType, sizeBytes)
	if err != nil {
		t.Fatalf("insert media: %v", err)
	}
	_, err = e.pool.Exec(ctx, `
		INSERT INTO post_media (post_id, media_id, position)
		VALUES ($1, $2, 0)
	`, postID, mediaID)
	if err != nil {
		t.Fatalf("insert post_media: %v", err)
	}
}

func assertNotFound(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected 404 NOT_FOUND, got nil")
	}
	var appErr *model.AppError
	if !errors.As(err, &appErr) {
		t.Fatalf("expected *model.AppError, got %T: %v", err, err)
	}
	if appErr.Status != http.StatusNotFound || appErr.Code != model.ErrCodeNotFound {
		t.Fatalf("expected 404 NOT_FOUND, got %d %s: %s", appErr.Status, appErr.Code, appErr.Message)
	}
}

func parseAndValidateRSS(t *testing.T, raw []byte) parsedRSS {
	t.Helper()
	if !strings.HasPrefix(string(raw), xml.Header) {
		t.Fatalf("expected XML header prefix, got: %q", string(raw[:min(64, len(raw))]))
	}
	if !strings.Contains(string(raw), `xmlns:atom="http://www.w3.org/2005/Atom"`) {
		t.Fatalf("expected xmlns:atom attribute in RSS output:\n%s", string(raw))
	}

	var doc parsedRSS
	if err := xml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("xml.Unmarshal failed: %v\nXML:\n%s", err, string(raw))
	}
	if doc.Version != "2.0" {
		t.Fatalf("expected rss version 2.0, got %q", doc.Version)
	}
	if doc.Channel.AtomLink.Rel != "self" || doc.Channel.AtomLink.Type != "application/rss+xml" || doc.Channel.AtomLink.Href == "" {
		t.Fatalf("invalid atom:link: %+v", doc.Channel.AtomLink)
	}
	if _, err := time.Parse(time.RFC1123Z, doc.Channel.LastBuildDate); err != nil {
		t.Fatalf("invalid channel lastBuildDate %q (want RFC1123Z): %v", doc.Channel.LastBuildDate, err)
	}
	for i, item := range doc.Channel.Items {
		if !item.GUID.IsPermaLink || item.GUID.Value == "" || item.GUID.Value != item.Link {
			t.Fatalf("item[%d] invalid guid/link: guid=%+v link=%q", i, item.GUID, item.Link)
		}
		if _, err := time.Parse(time.RFC1123Z, item.PubDate); err != nil {
			t.Fatalf("item[%d] invalid pubDate %q (want RFC1123Z): %v", i, item.PubDate, err)
		}
	}
	return doc
}

func TestRenderUserFeed_PublicProtectedSuspendedAndMedia(t *testing.T) {
	env := setupRSSTest(t)
	ctx := context.Background()

	pubID, pubHandle := env.insertUser(t, "Ada Lovelace", "Analytical engine notes & code", false, false)
	protID, protHandle := env.insertUser(t, "Locked User", "Private thoughts", true, false)
	_, suspHandle := env.insertUser(t, "Suspended User", "Gone", false, true)

	// Protected, suspended, and unknown handles must return 404.
	if _, err := env.svc.RenderUserFeed(ctx, "https://wire.example.com/", "Tersewire", protHandle); err == nil {
		t.Fatalf("expected 404 for protected account")
	} else {
		assertNotFound(t, err)
	}
	if _, err := env.svc.RenderUserFeed(ctx, "https://wire.example.com", "Tersewire", suspHandle); err == nil {
		t.Fatalf("expected 404 for suspended account")
	} else {
		assertNotFound(t, err)
	}
	if _, err := env.svc.RenderUserFeed(ctx, "https://wire.example.com", "Tersewire", "does_not_exist_xyz"); err == nil {
		t.Fatalf("expected 404 for missing account")
	} else {
		assertNotFound(t, err)
	}
	_ = protID

	// Insert 32 public root posts (to verify cap of 30, reverse-chronological order) + reply + repost + deleted.
	var newestID int64
	for i := 1; i <= 32; i++ {
		body := fmt.Sprintf("Post #%d with XML chars <tag> & \"quotes\"", i)
		newestID = env.insertPost(t, pubID, body, nil, nil, false, nil)
	}
	// Attach media to newest post.
	env.attachMedia(t, pubID, newestID, "999991.jpg", "image/jpeg", 42190)

	// Reply, repost, and deleted post must NOT appear in user RSS feed.
	env.insertPost(t, pubID, "a reply that must be excluded", &newestID, nil, false, nil)
	env.insertPost(t, pubID, "", nil, &newestID, false, nil)
	env.insertPost(t, pubID, "deleted post must be excluded", nil, nil, true, nil)

	// Lookup with uppercase + leading '@' should resolve via handle_lower.
	raw, err := env.svc.RenderUserFeed(ctx, "https://wire.example.com/", "WireNet", "@"+strings.ToUpper(pubHandle))
	if err != nil {
		t.Fatalf("RenderUserFeed: %v", err)
	}
	doc := parseAndValidateRSS(t, raw)

	if doc.Channel.Title != fmt.Sprintf("Ada Lovelace (@%s) — WireNet", pubHandle) {
		t.Fatalf("unexpected channel title: %q", doc.Channel.Title)
	}
	if doc.Channel.Link != "https://wire.example.com/"+pubHandle {
		t.Fatalf("unexpected channel link: %q", doc.Channel.Link)
	}
	if doc.Channel.AtomLink.Href != "https://wire.example.com/rss/users/"+pubHandle+".xml" {
		t.Fatalf("unexpected atom:link href: %q", doc.Channel.AtomLink.Href)
	}
	if doc.Channel.Description != "Analytical engine notes & code" {
		t.Fatalf("unexpected channel description: %q", doc.Channel.Description)
	}
	if len(doc.Channel.Items) != 30 {
		t.Fatalf("expected exactly 30 items, got %d", len(doc.Channel.Items))
	}

	// First item must be Post #32 with media enclosure.
	first := doc.Channel.Items[0]
	wantLink := fmt.Sprintf("https://wire.example.com/%s/status/%d", pubHandle, newestID)
	if first.Link != wantLink {
		t.Fatalf("expected newest post link %q, got %q", wantLink, first.Link)
	}
	if !strings.Contains(first.Description, "Post #32") || !strings.Contains(first.Description, `<tag> & "quotes"`) {
		t.Fatalf("unexpected newest description: %q", first.Description)
	}
	if len(first.Enclosures) != 1 {
		t.Fatalf("expected 1 media enclosure on newest item, got %d", len(first.Enclosures))
	}
	enc := first.Enclosures[0]
	if enc.URL != "https://wire.example.com/media/999991.jpg" || enc.Length != 42190 || enc.Type != "image/jpeg" {
		t.Fatalf("unexpected enclosure: %+v", enc)
	}

	// Last item must be Post #3 (posts #1 and #2 trimmed by 30-item cap).
	if !strings.Contains(doc.Channel.Items[29].Description, "Post #3 ") {
		t.Fatalf("expected 30th item to be Post #3, got %q", doc.Channel.Items[29].Description)
	}
}

func TestRenderTagFeed_ExcludesProtectedSuspendedAndDeleted(t *testing.T) {
	env := setupRSSTest(t)
	ctx := context.Background()

	pubID, pubHandle := env.insertUser(t, "Public Author", "", false, false)
	protID, _ := env.insertUser(t, "Protected Author", "", true, false)
	suspID, _ := env.insertUser(t, "Suspended Author", "", false, true)

	uniqueTag := fmt.Sprintf("golang_%d", env.sf.MustNextID()%100000000)

	pubPostID := env.insertPost(t, pubID, "Public #"+uniqueTag+" announcement", nil, nil, false, []string{uniqueTag})
	env.insertPost(t, pubID, "Deleted #"+uniqueTag+" post", nil, nil, true, []string{uniqueTag})
	env.insertPost(t, protID, "Secret protected #"+uniqueTag+" post", nil, nil, false, []string{uniqueTag})
	env.insertPost(t, suspID, "Suspended #"+uniqueTag+" post", nil, nil, false, []string{uniqueTag})

	raw, err := env.svc.RenderTagFeed(ctx, "https://wire.example.com", "Tersewire", "#"+strings.ToUpper(uniqueTag))
	if err != nil {
		t.Fatalf("RenderTagFeed: %v", err)
	}
	doc := parseAndValidateRSS(t, raw)

	if doc.Channel.Title != "#"+uniqueTag+" — Tersewire" {
		t.Fatalf("unexpected tag title: %q", doc.Channel.Title)
	}
	if doc.Channel.AtomLink.Href != "https://wire.example.com/rss/tags/"+uniqueTag+".xml" {
		t.Fatalf("unexpected tag atom:link href: %q", doc.Channel.AtomLink.Href)
	}
	if len(doc.Channel.Items) != 1 {
		t.Fatalf("expected exactly 1 public item for tag, got %d", len(doc.Channel.Items))
	}
	wantLink := fmt.Sprintf("https://wire.example.com/%s/status/%d", pubHandle, pubPostID)
	if doc.Channel.Items[0].Link != wantLink {
		t.Fatalf("expected item link %q, got %q", wantLink, doc.Channel.Items[0].Link)
	}
}

func TestRenderListFeed_PublicVsPrivateAndProtectedMembers(t *testing.T) {
	env := setupRSSTest(t)
	ctx := context.Background()

	ownerID, _ := env.insertUser(t, "Curator", "", false, false)
	pubMemberID, pubMemberHandle := env.insertUser(t, "Public Member", "", false, false)
	protMemberID, _ := env.insertUser(t, "Protected Member", "", true, false)

	pubListID := env.sf.MustNextID()
	privListID := env.sf.MustNextID()

	_, err := env.pool.Exec(ctx, `
		INSERT INTO lists (id, owner_id, name, description, is_private, member_count)
		VALUES ($1, $2, 'Systems Engineers', 'Low-level systems talk', FALSE, 2),
		       ($3, $2, 'Private Research', 'Secret list', TRUE, 1)
	`, pubListID, ownerID, privListID)
	if err != nil {
		t.Fatalf("insert test lists: %v", err)
	}
	_, err = env.pool.Exec(ctx, `
		INSERT INTO list_members (list_id, user_id)
		VALUES ($1, $2), ($1, $3), ($4, $2)
	`, pubListID, pubMemberID, protMemberID, privListID)
	if err != nil {
		t.Fatalf("insert list_members: %v", err)
	}

	rootPostID := env.insertPost(t, pubMemberID, "Public list member root post", nil, nil, false, nil)
	env.insertPost(t, pubMemberID, "Reply by public member (excluded)", &rootPostID, nil, false, nil)
	env.insertPost(t, protMemberID, "Protected member post (excluded)", nil, nil, false, nil)

	// Private list and non-existent list must return 404.
	_, err = env.svc.RenderListFeed(ctx, "https://wire.example.com", "Tersewire", privListID)
	assertNotFound(t, err)
	_, err = env.svc.RenderListFeed(ctx, "https://wire.example.com", "Tersewire", env.sf.MustNextID())
	assertNotFound(t, err)

	// Public list returns only the non-reply post from the non-protected member.
	raw, err := env.svc.RenderListFeed(ctx, "https://wire.example.com", "Tersewire", pubListID)
	if err != nil {
		t.Fatalf("RenderListFeed: %v", err)
	}
	doc := parseAndValidateRSS(t, raw)

	if doc.Channel.Title != "Systems Engineers — Tersewire" {
		t.Fatalf("unexpected list title: %q", doc.Channel.Title)
	}
	if doc.Channel.Description != "Low-level systems talk" {
		t.Fatalf("unexpected list description: %q", doc.Channel.Description)
	}
	if doc.Channel.AtomLink.Href != fmt.Sprintf("https://wire.example.com/rss/lists/%d.xml", pubListID) {
		t.Fatalf("unexpected list atom:link href: %q", doc.Channel.AtomLink.Href)
	}
	if len(doc.Channel.Items) != 1 {
		t.Fatalf("expected 1 item from public non-protected non-reply member, got %d", len(doc.Channel.Items))
	}
	wantLink := fmt.Sprintf("https://wire.example.com/%s/status/%d", pubMemberHandle, rootPostID)
	if doc.Channel.Items[0].Link != wantLink {
		t.Fatalf("expected list item link %q, got %q", wantLink, doc.Channel.Items[0].Link)
	}
}
