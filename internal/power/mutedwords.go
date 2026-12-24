package power

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/theesfeld/tersewire/internal/model"
)

const maxMutedWordPhraseLen = 100

// AddMutedWord creates or updates a muted word/phrase rule for userID.
// durationHours == 0 means the mute lasts forever (expires_at IS NULL).
// matchMode must be one of contains, whole_word, or hashtag (defaults to contains if empty).
// scope must be one of timelines, notifications, or both (defaults to both if empty).
func (s *Service) AddMutedWord(ctx context.Context, userID int64, phrase, matchMode, scope string, durationHours int) (*model.MutedWord, error) {
	phrase = strings.TrimSpace(phrase)
	if phrase == "" {
		return nil, model.ErrValidation("Muted word phrase cannot be empty")
	}
	if utf8.RuneCountInString(phrase) > maxMutedWordPhraseLen {
		return nil, model.ErrValidation(fmt.Sprintf("Muted word phrase cannot exceed %d characters", maxMutedWordPhraseLen))
	}

	mode, err := normalizeMatchMode(matchMode)
	if err != nil {
		return nil, err
	}
	normScope, err := normalizeMutedWordScope(scope)
	if err != nil {
		return nil, err
	}
	if durationHours < 0 {
		return nil, model.ErrValidation("Duration hours cannot be negative")
	}

	if mode == model.MutedWordMatchHashtag && strings.TrimPrefix(phrase, "#") == "" {
		return nil, model.ErrValidation("Hashtag muted word must contain a tag name")
	}

	var expiresAt *time.Time
	if durationHours > 0 {
		t := time.Now().UTC().Add(time.Duration(durationHours) * time.Hour)
		expiresAt = &t
	}

	id, err := s.nextID()
	if err != nil {
		return nil, fmt.Errorf("generate muted word id: %w", err)
	}

	phraseLower := strings.ToLower(phrase)

	var mw model.MutedWord
	err = s.db.QueryRow(ctx, `
		INSERT INTO user_muted_words (id, user_id, phrase, phrase_lower, match_mode, scope, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (user_id, phrase_lower)
		DO UPDATE SET
			phrase     = EXCLUDED.phrase,
			match_mode = EXCLUDED.match_mode,
			scope      = EXCLUDED.scope,
			expires_at = EXCLUDED.expires_at,
			created_at = NOW()
		RETURNING id, user_id, phrase, match_mode, scope, expires_at, created_at
	`, id, userID, phrase, phraseLower, mode, normScope, expiresAt).Scan(
		&mw.ID,
		&mw.UserID,
		&mw.Phrase,
		&mw.MatchMode,
		&mw.Scope,
		&mw.ExpiresAt,
		&mw.CreatedAt,
	)
	if err != nil {
		if isPgErrCode(err, pgForeignKeyViolation) {
			return nil, model.ErrNotFound("User not found")
		}
		return nil, fmt.Errorf("upsert muted word: %w", err)
	}

	return &mw, nil
}

// DeleteMutedWord removes a muted word owned by userID.
func (s *Service) DeleteMutedWord(ctx context.Context, userID, wordID int64) error {
	tag, err := s.db.Exec(ctx, `
		DELETE FROM user_muted_words
		WHERE id = $1 AND user_id = $2
	`, wordID, userID)
	if err != nil {
		return fmt.Errorf("delete muted word: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return model.ErrNotFound("Muted word not found")
	}
	return nil
}

// ListMutedWords returns all currently active (unexpired) muted word rules for userID.
func (s *Service) ListMutedWords(ctx context.Context, userID int64) ([]model.MutedWord, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, user_id, phrase, match_mode, scope, expires_at, created_at
		FROM user_muted_words
		WHERE user_id = $1
		  AND (expires_at IS NULL OR expires_at > NOW())
		ORDER BY id DESC
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("list muted words: %w", err)
	}
	defer rows.Close()

	words := make([]model.MutedWord, 0)
	for rows.Next() {
		var mw model.MutedWord
		if err := rows.Scan(
			&mw.ID,
			&mw.UserID,
			&mw.Phrase,
			&mw.MatchMode,
			&mw.Scope,
			&mw.ExpiresAt,
			&mw.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan muted word: %w", err)
		}
		words = append(words, mw)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate muted words: %w", err)
	}
	return words, nil
}

// FilterPosts filters out posts matching any of viewerID's active muted words for the given scope,
// checking post body, hashtags, quoted post body, and reposted post body.
// Posts authored by viewerID are NEVER hidden. Input ordering is strictly preserved.
func (s *Service) FilterPosts(ctx context.Context, viewerID int64, posts []model.Post, scope string) ([]model.Post, error) {
	if len(posts) == 0 {
		return []model.Post{}, nil
	}
	if viewerID <= 0 {
		out := make([]model.Post, len(posts))
		copy(out, posts)
		return out, nil
	}

	filterScope := strings.ToLower(strings.TrimSpace(scope))
	if filterScope == "" {
		filterScope = model.MutedWordScopeTimelines
	}
	switch filterScope {
	case model.MutedWordScopeTimelines, model.MutedWordScopeNotifications, model.MutedWordScopeBoth:
	default:
		return nil, model.ErrValidation("Invalid muted word scope")
	}

	rules, err := s.listActiveMutedWordRules(ctx, viewerID, filterScope)
	if err != nil {
		return nil, err
	}
	if len(rules) == 0 {
		out := make([]model.Post, len(posts))
		copy(out, posts)
		return out, nil
	}

	filtered := make([]model.Post, 0, len(posts))
	for _, p := range posts {
		// Never hide posts authored by the viewer themselves.
		if p.AuthorID == viewerID {
			filtered = append(filtered, p)
			continue
		}
		if postMatchesMutedRules(&p, rules) {
			continue
		}
		filtered = append(filtered, p)
	}
	return filtered, nil
}

type mutedRule struct {
	phraseLower string
	matchMode   string
}

func (s *Service) listActiveMutedWordRules(ctx context.Context, userID int64, scope string) ([]mutedRule, error) {
	var (
		query string
		args  []any
	)
	if scope == model.MutedWordScopeBoth {
		query = `
			SELECT phrase_lower, match_mode
			FROM user_muted_words
			WHERE user_id = $1
			  AND (expires_at IS NULL OR expires_at > NOW())
		`
		args = []any{userID}
	} else {
		query = `
			SELECT phrase_lower, match_mode
			FROM user_muted_words
			WHERE user_id = $1
			  AND scope IN ($2, 'both')
			  AND (expires_at IS NULL OR expires_at > NOW())
		`
		args = []any{userID, scope}
	}

	rows, err := s.db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("load active muted words: %w", err)
	}
	defer rows.Close()

	var rules []mutedRule
	for rows.Next() {
		var r mutedRule
		if err := rows.Scan(&r.phraseLower, &r.matchMode); err != nil {
			return nil, fmt.Errorf("scan active muted word: %w", err)
		}
		rules = append(rules, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate active muted words: %w", err)
	}
	return rules, nil
}

func postMatchesMutedRules(p *model.Post, rules []mutedRule) bool {
	if p == nil {
		return false
	}
	if bodyOrTagsMatch(p.Body, p.Entities.Hashtags, rules) {
		return true
	}
	if p.QuoteOf != nil && bodyOrTagsMatch(p.QuoteOf.Body, p.QuoteOf.Entities.Hashtags, rules) {
		return true
	}
	if p.RepostOf != nil {
		if bodyOrTagsMatch(p.RepostOf.Body, p.RepostOf.Entities.Hashtags, rules) {
			return true
		}
		if p.RepostOf.QuoteOf != nil && bodyOrTagsMatch(p.RepostOf.QuoteOf.Body, p.RepostOf.QuoteOf.Entities.Hashtags, rules) {
			return true
		}
	}
	return false
}

func bodyOrTagsMatch(body string, hashtags []string, rules []mutedRule) bool {
	bodyLower := strings.ToLower(body)
	for _, r := range rules {
		if r.phraseLower == "" {
			continue
		}
		switch r.matchMode {
		case model.MutedWordMatchContains:
			if strings.Contains(bodyLower, r.phraseLower) {
				return true
			}
		case model.MutedWordMatchWholeWord:
			if containsWholeWord(bodyLower, r.phraseLower) {
				return true
			}
		case model.MutedWordMatchHashtag:
			tag := strings.TrimPrefix(r.phraseLower, "#")
			if tag == "" {
				continue
			}
			for _, ht := range hashtags {
				if strings.EqualFold(strings.TrimPrefix(strings.TrimSpace(ht), "#"), tag) {
					return true
				}
			}
			if containsHashtag(bodyLower, tag) {
				return true
			}
		}
	}
	return false
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}

func containsWholeWord(haystackLower, needleLower string) bool {
	if needleLower == "" || len(needleLower) > len(haystackLower) {
		return false
	}
	firstNeedleRune, _ := utf8.DecodeRuneInString(needleLower)
	lastNeedleRune, _ := utf8.DecodeLastRuneInString(needleLower)
	checkLeft := isWordRune(firstNeedleRune)
	checkRight := isWordRune(lastNeedleRune)

	offset := 0
	for offset <= len(haystackLower)-len(needleLower) {
		idx := strings.Index(haystackLower[offset:], needleLower)
		if idx < 0 {
			return false
		}
		pos := offset + idx
		end := pos + len(needleLower)

		leftOK := true
		if checkLeft && pos > 0 {
			prev, _ := utf8.DecodeLastRuneInString(haystackLower[:pos])
			if isWordRune(prev) {
				leftOK = false
			}
		}
		rightOK := true
		if checkRight && end < len(haystackLower) {
			next, _ := utf8.DecodeRuneInString(haystackLower[end:])
			if isWordRune(next) {
				rightOK = false
			}
		}
		if leftOK && rightOK {
			return true
		}
		offset = pos + 1
	}
	return false
}

func containsHashtag(haystackLower, tagLower string) bool {
	needle := "#" + tagLower
	offset := 0
	for offset <= len(haystackLower)-len(needle) {
		idx := strings.Index(haystackLower[offset:], needle)
		if idx < 0 {
			return false
		}
		pos := offset + idx
		end := pos + len(needle)

		leftOK := true
		if pos > 0 {
			prev, _ := utf8.DecodeLastRuneInString(haystackLower[:pos])
			if isWordRune(prev) {
				leftOK = false
			}
		}
		rightOK := true
		if end < len(haystackLower) {
			next, _ := utf8.DecodeRuneInString(haystackLower[end:])
			if isWordRune(next) {
				rightOK = false
			}
		}
		if leftOK && rightOK {
			return true
		}
		offset = pos + 1
	}
	return false
}

func normalizeMatchMode(mode string) (string, error) {
	m := strings.ToLower(strings.TrimSpace(mode))
	if m == "" {
		return model.MutedWordMatchContains, nil
	}
	switch m {
	case model.MutedWordMatchContains, model.MutedWordMatchWholeWord, model.MutedWordMatchHashtag:
		return m, nil
	default:
		return "", model.ErrValidation("match_mode must be one of contains, whole_word, or hashtag")
	}
}

func normalizeMutedWordScope(scope string) (string, error) {
	sc := strings.ToLower(strings.TrimSpace(scope))
	if sc == "" {
		return model.MutedWordScopeBoth, nil
	}
	switch sc {
	case model.MutedWordScopeTimelines, model.MutedWordScopeNotifications, model.MutedWordScopeBoth:
		return sc, nil
	default:
		return "", model.ErrValidation("scope must be one of timelines, notifications, or both")
	}
}
