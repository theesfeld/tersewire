package gizmoduck

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/rivo/uniseg"
	"golang.org/x/text/unicode/norm"

	"github.com/theesfeld/tersewire/internal/model"
)

// MaxBioGraphemes is the maximum number of Unicode grapheme clusters allowed in a user bio.
const MaxBioGraphemes = 160

var (
	// Explicit URL schemes, protocol-relative URLs, and mailto/tg links.
	reScheme = regexp.MustCompile(`(?i)(?:https?|ftps?)\s*:\s*/\s*/|mailto\s*:|tg\s*://|//(?:www\.|[\p{L}\p{N}-]+\.[a-z]{2,})`)

	// Leading www. hostname prefix.
	reWWW = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])www\.[\p{L}\p{N}]`)

	// Punycode internationalized domain labels.
	rePunycode = regexp.MustCompile(`(?i)xn--[a-z0-9-]+`)

	// Obfuscated bracketed/parenthesized dots: example [dot] com, example(dot)com, example[.]com.
	reObfuscatedDot = regexp.MustCompile(`(?i)\s*[\[\(\{]\s*(?:dot|\.)\s*[\]\)\}]\s*`)

	// Spoken "example dot com" obfuscation.
	reSpokenDot = regexp.MustCompile(`(?i)([\p{L}\p{N}](?:[\p{L}\p{N}-]{0,61}[\p{L}\p{N}])?)\s+dot\s+([a-z]{2,24})`)

	// IPv4 addresses (optionally with port/path).
	reIPv4 = regexp.MustCompile(`(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})`)

	// Bare domain candidates: one or more domain labels (including Unicode IDN labels), a TLD, and an optional /path.
	reDomainCandidate = regexp.MustCompile(`((?:[\p{L}\p{N}](?:[\p{L}\p{N}-]{0,61}[\p{L}\p{N}])?\.)+)([a-z]{2,24})(/[^\s]*)?`)
)

// blockedTLDs enumerates real TLDs and link-shortener suffixes rejected in bios.
var blockedTLDs = map[string]struct{}{
	"com": {}, "org": {}, "net": {}, "io": {}, "co": {}, "ai": {}, "dev": {}, "app": {},
	"gg": {}, "me": {}, "tv": {}, "xyz": {}, "ly": {}, "cc": {}, "sh": {}, "to": {},
	"uk": {}, "de": {}, "jp": {}, "fr": {}, "ca": {}, "au": {}, "in": {}, "br": {}, "ru": {},
	"info": {}, "biz": {}, "edu": {}, "gov": {}, "social": {}, "site": {}, "online": {},
	"store": {}, "tech": {}, "cloud": {}, "link": {}, "bio": {}, "page": {}, "so": {},
	"vc": {}, "is": {}, "fm": {}, "news": {}, "blog": {}, "shop": {}, "pro": {}, "live": {},
	"world": {}, "studio": {}, "design": {}, "agency": {}, "media": {}, "press": {},
	"works": {}, "space": {}, "zone": {}, "club": {}, "vip": {}, "us": {}, "eu": {},
	"nl": {}, "se": {}, "ch": {}, "it": {}, "es": {}, "pl": {}, "kr": {}, "cn": {},
	"tw": {}, "hk": {}, "sg": {}, "nz": {},
	// Common link-shortener and country TLDs.
	"ee": {}, "gl": {}, "be": {}, "cx": {}, "im": {}, "ac": {}, "my": {}, "cz": {},
	"fi": {}, "no": {}, "dk": {}, "at": {}, "pt": {}, "ie": {}, "mx": {}, "ar": {},
	"cl": {}, "za": {}, "id": {},
}

// codeFileExtensions prevents false positives like "Node.js/React" or "app.py/3.12"
// on the generic domain.tld/path rule (schemes like https:// and www. still block them).
var codeFileExtensions = map[string]struct{}{
	"js": {}, "ts": {}, "jsx": {}, "tsx": {}, "mjs": {}, "cjs": {},
	"py": {}, "go": {}, "rs": {}, "rb": {}, "cpp": {}, "hpp": {},
	"java": {}, "kt": {}, "swift": {}, "css": {}, "scss": {}, "html": {},
	"xml": {}, "json": {}, "yaml": {}, "yml": {}, "toml": {}, "md": {},
	"txt": {}, "csv": {}, "sql": {},
}

// ValidateBio enforces Tersewire's strict bio invariants:
//   - At most 160 Unicode grapheme clusters (after NFC normalization).
//   - Zero URLs, schemes, www prefixes, punycode domains, IPv4 addresses,
//     bare domains, or obfuscated dot domains (returns 422 BIO_LINKS_FORBIDDEN).
func ValidateBio(bio string) error {
	return ValidateBioWithLimit(bio, MaxBioGraphemes)
}

// ValidateBioWithLimit enforces Tersewire's strict no-bio-links invariant with a configurable
// maximum grapheme length (clamped to 1..160 to fit the database column).
func ValidateBioWithLimit(bio string, maxGraphemes int) error {
	if bio == "" {
		return nil
	}
	if maxGraphemes < 1 || maxGraphemes > MaxBioGraphemes {
		maxGraphemes = MaxBioGraphemes
	}

	nfc := norm.NFC.String(bio)
	if uniseg.GraphemeClusterCount(nfc) > maxGraphemes {
		return model.ErrValidation("Bio must be at most " + strconv.Itoa(maxGraphemes) + " characters")
	}

	if containsBioLink(nfc) {
		return model.ErrBioLinksForbidden()
	}

	return nil
}

// containsBioLink inspects normalized text for any URL, scheme, or domain pattern.
func containsBioLink(bio string) bool {
	cleaned := normalizeForLinkDetection(bio)
	if cleaned == "" {
		return false
	}

	if reScheme.MatchString(cleaned) || reWWW.MatchString(cleaned) {
		return true
	}

	if hasIPv4Address(cleaned) {
		return true
	}

	lower := strings.ToLower(cleaned)

	if hasPunycodeLabel(lower) {
		return true
	}

	if hasSpokenDomain(lower) {
		return true
	}

	return hasBareDomain(lower)
}

// normalizeForLinkDetection strips invisible Unicode Format (Cf), CGJ (U+034F),
// Mongolian Vowel Separator (U+180E), and Unicode Variation Selectors (U+FE00..U+FE0F,
// U+E0100..U+E01EF), applies NFKC compatibility folding (catching fullwidth
// Latin/punctuation and U+2024 one-dot leader), folds additional dot homoglyphs,
// and collapses bracketed "[dot]" / "(dot)" obfuscations.
func normalizeForLinkDetection(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if unicode.Is(unicode.Cf, r) || r == '\u034F' || r == '\u180E' ||
			(r >= 0xFE00 && r <= 0xFE0F) || (r >= 0xE0100 && r <= 0xE01EF) {
			continue
		}
		b.WriteRune(r)
	}

	nfkc := norm.NFKC.String(b.String())

	// Fold non-NFKC dot homoglyphs; only fold middle dots when directly glued to
	// alphanumeric characters so prose separators like "Engineer · Coffee" stay valid.
	runes := []rune(nfkc)
	var out strings.Builder
	out.Grow(len(nfkc))
	for i, r := range runes {
		switch r {
		case '\u3002', '\uFF61', '\u06D4', '\u0701', '\u0702', '\u2024', '\uFF0E', '\uFE52':
			out.WriteByte('.')
		case '\u00B7', '\u2027', '\u2219', '\u2022':
			if i > 0 && i+1 < len(runes) && isAlphaNumRune(runes[i-1]) && isAlphaNumRune(runes[i+1]) {
				out.WriteByte('.')
			} else {
				out.WriteRune(r)
			}
		default:
			out.WriteRune(r)
		}
	}

	return reObfuscatedDot.ReplaceAllString(out.String(), ".")
}

func isAlphaNumRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

func isASCIIAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// isPrecededByDomainLabel reports whether index start in s is immediately preceded
// by an alphanumeric rune or by a hyphen that itself follows an alphanumeric rune.
// Leading or standalone hyphens (e.g. "-example.com/shop", "check -linktr.ee/spam",
// or "--example.com") are NOT treated as domain-label continuations.
func isPrecededByDomainLabel(s string, start int) bool {
	if start <= 0 {
		return false
	}
	prev, prevSize := utf8.DecodeLastRuneInString(s[:start])
	if isAlphaNumRune(prev) {
		return true
	}
	if prev == '-' && start > prevSize {
		prevPrev, _ := utf8.DecodeLastRuneInString(s[:start-prevSize])
		if isAlphaNumRune(prevPrev) {
			return true
		}
	}
	return false
}

func hasPunycodeLabel(lower string) bool {
	matches := rePunycode.FindAllStringIndex(lower, -1)
	for _, m := range matches {
		if isPrecededByDomainLabel(lower, m[0]) {
			continue
		}
		return true
	}
	return false
}

func hasIPv4Address(s string) bool {
	matches := reIPv4.FindAllStringSubmatchIndex(s, -1)
	for _, m := range matches {
		start, end := m[0], m[1]
		if start > 0 && (isASCIIAlphaNum(s[start-1]) || s[start-1] == '.') {
			continue
		}
		if end < len(s) && (isASCIIAlphaNum(s[end]) || s[end] == '.') {
			continue
		}
		valid := true
		for g := 1; g <= 4; g++ {
			octet, err := strconv.Atoi(s[m[2*g]:m[2*g+1]])
			if err != nil || octet < 0 || octet > 255 {
				valid = false
				break
			}
		}
		if valid {
			return true
		}
	}
	return false
}

func hasSpokenDomain(lower string) bool {
	matches := reSpokenDot.FindAllStringSubmatchIndex(lower, -1)
	for _, m := range matches {
		start, end := m[0], m[1]
		if isPrecededByDomainLabel(lower, start) {
			continue
		}
		if end < len(lower) {
			next, _ := utf8.DecodeRuneInString(lower[end:])
			if isAlphaNumRune(next) {
				continue
			}
		}
		tld := lower[m[4]:m[5]]
		if _, blocked := blockedTLDs[tld]; blocked {
			return true
		}
	}
	return false
}

func hasBareDomain(lower string) bool {
	matches := reDomainCandidate.FindAllStringSubmatchIndex(lower, -1)
	for _, m := range matches {
		start, end := m[0], m[1]
		if isPrecededByDomainLabel(lower, start) {
			continue
		}

		tld := lower[m[4]:m[5]]
		hasSlash := m[6] != -1 && m[7] > m[6]

		if !hasSlash && end < len(lower) {
			next, _ := utf8.DecodeRuneInString(lower[end:])
			if isAlphaNumRune(next) {
				continue
			}
		}

		if _, blocked := blockedTLDs[tld]; blocked {
			return true
		}

		if hasSlash {
			if _, isCodeExt := codeFileExtensions[tld]; !isCodeExt {
				return true
			}
		}
	}
	return false
}

// runeCountWithinLimit checks both grapheme and UTF-8 code point bounds for VARCHAR columns.
func validateTextLength(s string, minGraphemes, maxChars int, fieldName string) error {
	graphemes := uniseg.GraphemeClusterCount(s)
	if graphemes < minGraphemes {
		return model.ErrValidation(fieldName + " is required")
	}
	if graphemes > maxChars || utf8.RuneCountInString(s) > maxChars {
		return model.ErrValidation(fieldName + " must be at most " + strconv.Itoa(maxChars) + " characters")
	}
	return nil
}
