package earlybird

import (
	"strings"
	"unicode"
)

const (
	maxQueryRunes  = 500
	maxQueryTokens = 24
)

// ParsedQuery holds the structured operators and free-text terms extracted
// from a raw Earlybird search query string.
type ParsedQuery struct {
	Raw      string
	From     []string // lowercased author handles (without leading @)
	Hashtags []string // lowercased hashtags (without leading #)
	Mentions []string // lowercased mentioned handles (without leading @)
	Phrases  []string // exact quoted phrases
	Terms    []string // free-text search terms
}

// IsEmpty reports whether the parsed query has no searchable predicates.
func (q ParsedQuery) IsEmpty() bool {
	return len(q.From) == 0 &&
		len(q.Hashtags) == 0 &&
		len(q.Mentions) == 0 &&
		len(q.Phrases) == 0 &&
		len(q.Terms) == 0
}

// ParseQuery safely extracts from:handle, #hashtag, @mention, "quoted exact phrase",
// and free-text terms from raw user input without any SQL interpolation.
func ParseQuery(raw string) ParsedQuery {
	cleaned := sanitizeInput(raw)
	pq := ParsedQuery{Raw: cleaned}
	if cleaned == "" {
		return pq
	}

	seenFrom := make(map[string]struct{})
	seenTags := make(map[string]struct{})
	seenMentions := make(map[string]struct{})
	seenPhrases := make(map[string]struct{})

	runes := []rune(cleaned)
	n := len(runes)
	totalTokens := 0

	for i := 0; i < n && totalTokens < maxQueryTokens; {
		// Skip whitespace.
		for i < n && unicode.IsSpace(runes[i]) {
			i++
		}
		if i >= n {
			break
		}

		// Quoted exact phrase: "..."
		if runes[i] == '"' {
			i++ // consume opening quote
			start := i
			for i < n && runes[i] != '"' {
				i++
			}
			phrase := strings.TrimSpace(string(runes[start:i]))
			if i < n && runes[i] == '"' {
				i++ // consume closing quote
			}
			if phrase != "" {
				key := strings.ToLower(phrase)
				if _, dup := seenPhrases[key]; !dup {
					seenPhrases[key] = struct{}{}
					pq.Phrases = append(pq.Phrases, phrase)
					totalTokens++
				}
			}
			continue
		}

		// Non-quoted token up to next whitespace (or opening quote if attached).
		start := i
		for i < n && !unicode.IsSpace(runes[i]) && runes[i] != '"' {
			i++
		}
		tok := string(runes[start:i])
		if tok == "" {
			continue
		}

		lowerTok := strings.ToLower(tok)

		// Operator: from:handle (case-insensitive, optional leading @)
		if strings.HasPrefix(lowerTok, "from:") {
			rawHandle := strings.TrimPrefix(lowerTok, "from:")
			rawHandle = strings.TrimPrefix(rawHandle, "@")
			handle := extractHandlePrefix(rawHandle)
			if handle != "" {
				if _, dup := seenFrom[handle]; !dup {
					seenFrom[handle] = struct{}{}
					pq.From = append(pq.From, handle)
					totalTokens++
				}
			}
			continue
		}

		// Operator: #hashtag
		if strings.HasPrefix(tok, "#") {
			tag := extractHashtag(tok[1:])
			if tag != "" {
				if _, dup := seenTags[tag]; !dup {
					seenTags[tag] = struct{}{}
					pq.Hashtags = append(pq.Hashtags, tag)
					totalTokens++
				}
			}
			continue
		}

		// Operator: @mention
		if strings.HasPrefix(tok, "@") {
			mention := extractHandlePrefix(strings.ToLower(tok[1:]))
			if mention != "" {
				if _, dup := seenMentions[mention]; !dup {
					seenMentions[mention] = struct{}{}
					pq.Mentions = append(pq.Mentions, mention)
					totalTokens++
				}
			}
			continue
		}

		// Free-text term.
		pq.Terms = append(pq.Terms, tok)
		totalTokens++
	}

	return pq
}

func sanitizeInput(raw string) string {
	// Strip NUL bytes and control characters (preserving tabs/newlines as spaces).
	var b strings.Builder
	b.Grow(len(raw))
	count := 0
	for _, r := range raw {
		if r == 0 {
			continue
		}
		if unicode.IsControl(r) && !unicode.IsSpace(r) {
			continue
		}
		if count >= maxQueryRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	return strings.TrimSpace(b.String())
}

// extractHandlePrefix extracts a valid Tersewire handle prefix ([a-z0-9_], max 30 chars).
func extractHandlePrefix(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			if b.Len() >= 30 {
				break
			}
			b.WriteRune(r)
		} else {
			break
		}
	}
	return b.String()
}

// extractHashtag extracts a lowercased hashtag identifier (letters, digits, underscore, max 100 chars).
func extractHashtag(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			if b.Len() >= 100 {
				break
			}
			b.WriteRune(r)
		} else {
			break
		}
	}
	return b.String()
}

// escapeLike escapes PostgreSQL LIKE/ILIKE wildcard characters using '\' as escape char.
func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}
