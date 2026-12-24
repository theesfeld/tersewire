package tweetypie

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/rivo/uniseg"
	"golang.org/x/text/unicode/norm"

	"github.com/theesfeld/tersewire/internal/model"
)

const maxHashtagLen = 100

var (
	// urlPattern matches http:// and https:// URLs in post bodies.
	urlPattern = regexp.MustCompile(`https?://[^\s<>"{}|\\^\[\]` + "`" + `]+`)

	// mentionPattern matches @handle tokens (1..30 alphanumeric/underscore chars).
	mentionPattern = regexp.MustCompile(`@([A-Za-z0-9_]{1,30})`)

	// hashtagPattern matches #tag tokens (Unicode letters/numbers/underscores).
	hashtagPattern = regexp.MustCompile(`#([\p{L}\p{N}_]{1,100})`)
)

// CountGraphemes returns the number of Unicode extended grapheme clusters in s
// after NFC normalization.
func CountGraphemes(s string) int {
	if s == "" {
		return 0
	}
	return uniseg.GraphemeClusterCount(norm.NFC.String(s))
}

// ExtractEntities parses unique @mentions, lowercased #hashtags, and http(s) URLs
// from a post body while ignoring mentions/hashtags embedded inside URLs or email addresses.
func ExtractEntities(body string) model.PostEntities {
	entities := model.PostEntities{
		Mentions: []string{},
		Hashtags: []string{},
		URLs:     []string{},
	}
	if body == "" {
		return entities
	}

	type span struct{ start, end int }
	var urlSpans []span
	seenURLs := make(map[string]struct{})

	for _, loc := range urlPattern.FindAllStringIndex(body, -1) {
		raw := body[loc[0]:loc[1]]
		cleaned := trimTrailingURLPunctuation(raw)
		if cleaned == "" || cleaned == "http://" || cleaned == "https://" {
			continue
		}
		urlSpans = append(urlSpans, span{start: loc[0], end: loc[0] + len(cleaned)})
		if _, exists := seenURLs[cleaned]; !exists {
			seenURLs[cleaned] = struct{}{}
			entities.URLs = append(entities.URLs, cleaned)
		}
	}

	inURL := func(pos int) bool {
		for _, sp := range urlSpans {
			if pos >= sp.start && pos < sp.end {
				return true
			}
		}
		return false
	}

	// Extract unique @mentions (deduplicated case-insensitively).
	seenMentions := make(map[string]struct{})
	for _, loc := range mentionPattern.FindAllStringSubmatchIndex(body, -1) {
		atIdx := loc[0]
		if inURL(atIdx) {
			continue
		}
		// Reject email-like tokens such as "user@example.com".
		if atIdx > 0 {
			prev, _ := utf8.DecodeLastRuneInString(body[:atIdx])
			if isWordRune(prev) {
				continue
			}
		}
		handle := body[loc[2]:loc[3]]
		lower := strings.ToLower(handle)
		if _, exists := seenMentions[lower]; !exists {
			seenMentions[lower] = struct{}{}
			entities.Mentions = append(entities.Mentions, handle)
		}
	}

	// Extract unique lowercased #hashtags.
	seenHashtags := make(map[string]struct{})
	for _, loc := range hashtagPattern.FindAllStringSubmatchIndex(body, -1) {
		hashIdx := loc[0]
		if inURL(hashIdx) {
			continue
		}
		if hashIdx > 0 {
			prev, _ := utf8.DecodeLastRuneInString(body[:hashIdx])
			if isWordRune(prev) || prev == '#' {
				continue
			}
		}
		tag := strings.ToLower(body[loc[2]:loc[3]])
		if len(tag) > maxHashtagLen || !hasLetterOrDigit(tag) {
			continue
		}
		if _, exists := seenHashtags[tag]; !exists {
			seenHashtags[tag] = struct{}{}
			entities.Hashtags = append(entities.Hashtags, tag)
		}
	}

	return entities
}

func trimTrailingURLPunctuation(u string) string {
	for len(u) > 0 {
		last := u[len(u)-1]
		switch last {
		case '.', ',', '!', '?', ';', ':', '\'', '"':
			u = u[:len(u)-1]
		case ')':
			if strings.Count(u, ")") > strings.Count(u, "(") {
				u = u[:len(u)-1]
			} else {
				return u
			}
		case ']':
			if strings.Count(u, "]") > strings.Count(u, "[") {
				u = u[:len(u)-1]
			} else {
				return u
			}
		default:
			return u
		}
	}
	return u
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}

func hasLetterOrDigit(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return true
		}
	}
	return false
}
