package instance

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/mail"
	"net/smtp"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/theesfeld/tersewire/internal/model"
)

const (
	maxWelcomeHeadlineLen    = 120
	maxWelcomeSubheadlineLen = 280
	maxDescriptionLen        = 500
	maxRulesMarkdownLen      = 32000
	maxListItems             = 500
	smtpDialTimeout          = 6 * time.Second
)

type compiledIPPolicy struct {
	blockedIPs  []net.IP
	blockedNets []*net.IPNet
	allowedIPs  []net.IP
	allowedNets []*net.IPNet
}

func compileIPPolicy(blocked, allowed []string) compiledIPPolicy {
	var cp compiledIPPolicy
	for _, entry := range blocked {
		if ip, ipNet, ok := parseIPOrCIDR(entry); ok {
			if ipNet != nil {
				cp.blockedNets = append(cp.blockedNets, ipNet)
			} else if ip != nil {
				cp.blockedIPs = append(cp.blockedIPs, ip)
			}
		}
	}
	for _, entry := range allowed {
		if ip, ipNet, ok := parseIPOrCIDR(entry); ok {
			if ipNet != nil {
				cp.allowedNets = append(cp.allowedNets, ipNet)
			} else if ip != nil {
				cp.allowedIPs = append(cp.allowedIPs, ip)
			}
		}
	}
	return cp
}

func (c compiledIPPolicy) isBlocked(rawIP string) bool {
	if len(c.allowedIPs) == 0 && len(c.allowedNets) == 0 && len(c.blockedIPs) == 0 && len(c.blockedNets) == 0 {
		return false
	}

	host := strings.TrimSpace(rawIP)
	if h, _, err := net.SplitHostPort(host); err == nil && h != "" {
		host = h
	}
	host = strings.Trim(host, "[]")
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}

	if len(c.allowedIPs) > 0 || len(c.allowedNets) > 0 {
		if !matchesIPRules(ip, c.allowedIPs, c.allowedNets) {
			return true
		}
	}

	return matchesIPRules(ip, c.blockedIPs, c.blockedNets)
}

func matchesIPRules(ip net.IP, ips []net.IP, nets []*net.IPNet) bool {
	for _, candidate := range ips {
		if candidate.Equal(ip) {
			return true
		}
	}
	for _, network := range nets {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

func parseIPOrCIDR(raw string) (net.IP, *net.IPNet, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil, false
	}
	if strings.Contains(s, "/") {
		_, ipNet, err := net.ParseCIDR(s)
		if err != nil {
			return nil, nil, false
		}
		return nil, ipNet, true
	}
	ip := net.ParseIP(s)
	if ip == nil {
		return nil, nil, false
	}
	return ip, nil, true
}

func parsePoliciesJSON(raw []byte) model.InstancePolicies {
	p := model.DefaultInstancePolicies()
	if len(raw) > 0 && string(raw) != "{}" && string(raw) != "null" {
		_ = json.Unmarshal(raw, &p)
	}
	return normalizePoliciesSlices(p)
}

func normalizePoliciesSlices(p model.InstancePolicies) model.InstancePolicies {
	if p.AllowedCORSOrigins == nil {
		p.AllowedCORSOrigins = []string{}
	}
	if p.BlockedKeywords == nil {
		p.BlockedKeywords = []string{}
	}
	if p.BlockedPostDomains == nil {
		p.BlockedPostDomains = []string{}
	}
	if p.ReservedHandles == nil {
		p.ReservedHandles = []string{}
	}
	if p.AllowedEmailDomains == nil {
		p.AllowedEmailDomains = []string{}
	}
	if p.BlockedEmailDomains == nil {
		p.BlockedEmailDomains = []string{}
	}
	if p.DefaultFollowHandles == nil {
		p.DefaultFollowHandles = []string{}
	}
	if p.BlockedIPs == nil {
		p.BlockedIPs = []string{}
	}
	if p.AllowedIPs == nil {
		p.AllowedIPs = []string{}
	}
	if p.GeoBlockCountries == nil {
		p.GeoBlockCountries = []string{}
	}
	if p.GeoBlockMode != model.GeoBlockModeBlocklist && p.GeoBlockMode != model.GeoBlockModeAllowlist {
		p.GeoBlockMode = model.GeoBlockModeBlocklist
	}
	if p.GeoBlockScope != model.GeoBlockScopeAll && p.GeoBlockScope != model.GeoBlockScopeRegister && p.GeoBlockScope != model.GeoBlockScopeWrite {
		p.GeoBlockScope = model.GeoBlockScopeAll
	}
	if p.PostEditWindowMin < 1 || p.PostEditWindowMin > 60 {
		p.PostEditWindowMin = 15
	}
	if p.DefaultTheme == "" {
		p.DefaultTheme = "lights-out"
	}
	if p.DefaultAccent == "" {
		p.DefaultAccent = "blue"
	}
	if p.CookieSameSite == "" {
		p.CookieSameSite = "lax"
	}
	if p.MaxBioChars <= 0 || p.MaxBioChars > 160 {
		p.MaxBioChars = 160
	}
	if p.MaxMediaPerPost < 0 || p.MaxMediaPerPost > 4 {
		p.MaxMediaPerPost = 4
	}
	if p.MaxMediaSizeMB <= 0 || p.MaxMediaSizeMB > 50 {
		p.MaxMediaSizeMB = 10
	}
	if p.MaxAltTextChars < 0 || p.MaxAltTextChars > 1000 {
		p.MaxAltTextChars = 1000
	}
	if p.MinHandleLength <= 0 || p.MinHandleLength > 30 {
		p.MinHandleLength = 3
	}
	if p.MinPasswordLength < 6 || p.MinPasswordLength > 128 {
		p.MinPasswordLength = 8
	}
	if p.SMTPPort <= 0 || p.SMTPPort > 65535 {
		p.SMTPPort = 587
	}
	if p.RateLimitRPS <= 0 {
		p.RateLimitRPS = 100
	}
	if p.SessionTTLHours <= 0 {
		p.SessionTTLHours = 720
	}
	if p.MaxSessionsPerUser <= 0 {
		p.MaxSessionsPerUser = 10
	}
	if p.FanoutCelebrityThreshold <= 0 {
		p.FanoutCelebrityThreshold = 500
	}
	if p.HomeTimelineCacheDepth <= 0 {
		p.HomeTimelineCacheDepth = 800
	}
	if p.GlobalTimelineCacheDepth <= 0 {
		p.GlobalTimelineCacheDepth = 2000
	}
	if p.ViewDedupWindowHours <= 0 {
		p.ViewDedupWindowHours = 24
	}
	if p.ViewFlushIntervalSec <= 0 {
		p.ViewFlushIntervalSec = 2
	}
	return p
}

func applyPoliciesPatch(cur model.InstancePolicies, patch *model.InstancePoliciesPatch) (model.InstancePolicies, error) {
	next := normalizePoliciesSlices(cur)
	if patch == nil {
		return next, nil
	}

	// Welcome / Identity
	if patch.WelcomeHeadline != nil {
		v := norm.NFC.String(strings.TrimSpace(*patch.WelcomeHeadline))
		if utf8.RuneCountInString(v) > maxWelcomeHeadlineLen {
			return next, model.ErrValidation(fmt.Sprintf("welcome_headline must be at most %d characters", maxWelcomeHeadlineLen))
		}
		next.WelcomeHeadline = v
	}
	if patch.WelcomeSubheadline != nil {
		v := norm.NFC.String(strings.TrimSpace(*patch.WelcomeSubheadline))
		if utf8.RuneCountInString(v) > maxWelcomeSubheadlineLen {
			return next, model.ErrValidation(fmt.Sprintf("welcome_subheadline must be at most %d characters", maxWelcomeSubheadlineLen))
		}
		next.WelcomeSubheadline = v
	}
	if patch.InstanceDescription != nil {
		v := norm.NFC.String(strings.TrimSpace(*patch.InstanceDescription))
		if utf8.RuneCountInString(v) > maxDescriptionLen {
			return next, model.ErrValidation(fmt.Sprintf("instance_description must be at most %d characters", maxDescriptionLen))
		}
		next.InstanceDescription = v
	}
	if patch.DefaultTheme != nil {
		v := strings.ToLower(strings.TrimSpace(*patch.DefaultTheme))
		switch v {
		case "lights-out", "dim", "light":
			next.DefaultTheme = v
		default:
			return next, model.ErrValidation("default_theme must be 'lights-out', 'dim', or 'light'")
		}
	}
	if patch.DefaultAccent != nil {
		v := strings.ToLower(strings.TrimSpace(*patch.DefaultAccent))
		switch v {
		case "blue", "emerald", "green", "amber", "yellow", "orange", "rose", "pink", "violet", "purple", "slate":
			next.DefaultAccent = v
		default:
			return next, model.ErrValidation("default_accent must be a supported accent palette")
		}
	}
	if patch.AllowGuestBrowsing != nil {
		next.AllowGuestBrowsing = *patch.AllowGuestBrowsing
	}
	if patch.ContactEmail != nil {
		v := strings.TrimSpace(*patch.ContactEmail)
		if v != "" {
			if len(v) > 255 {
				return next, model.ErrValidation("contact_email is too long")
			}
			parsed, err := mail.ParseAddress(v)
			if err != nil || parsed.Address != v {
				return next, model.ErrValidation("contact_email must be a valid email address")
			}
		}
		next.ContactEmail = v
	}
	if patch.RulesMarkdown != nil {
		v := norm.NFC.String(*patch.RulesMarkdown)
		if utf8.RuneCountInString(v) > maxRulesMarkdownLen {
			return next, model.ErrValidation(fmt.Sprintf("rules_markdown must be at most %d characters", maxRulesMarkdownLen))
		}
		next.RulesMarkdown = v
	}

	// Networking
	if patch.AllowedCORSOrigins != nil {
		cleaned, err := normalizeCORSOrigins(*patch.AllowedCORSOrigins)
		if err != nil {
			return next, err
		}
		next.AllowedCORSOrigins = cleaned
	}
	if patch.CookieSameSite != nil {
		v := strings.ToLower(strings.TrimSpace(*patch.CookieSameSite))
		switch v {
		case "lax", "strict", "none":
			next.CookieSameSite = v
		default:
			return next, model.ErrValidation("cookie_same_site must be 'lax', 'strict', or 'none'")
		}
	}
	if patch.ForceHTTPSCookies != nil {
		next.ForceHTTPSCookies = *patch.ForceHTTPSCookies
	}

	// Content / Media
	if patch.MaxBioChars != nil {
		v := *patch.MaxBioChars
		if v < 1 || v > 160 {
			return next, model.ErrValidation("max_bio_chars must be between 1 and 160")
		}
		next.MaxBioChars = v
	}
	if patch.AllowPostLinks != nil {
		next.AllowPostLinks = *patch.AllowPostLinks
	}
	if patch.MaxMediaPerPost != nil {
		v := *patch.MaxMediaPerPost
		if v < 0 || v > 4 {
			return next, model.ErrValidation("max_media_per_post must be between 0 and 4")
		}
		next.MaxMediaPerPost = v
	}
	if patch.MaxMediaSizeMB != nil {
		v := *patch.MaxMediaSizeMB
		if v < 1 || v > 50 {
			return next, model.ErrValidation("max_media_size_mb must be between 1 and 50")
		}
		next.MaxMediaSizeMB = v
	}
	if patch.AllowJPEG != nil {
		next.AllowJPEG = *patch.AllowJPEG
	}
	if patch.AllowPNG != nil {
		next.AllowPNG = *patch.AllowPNG
	}
	if patch.AllowWebP != nil {
		next.AllowWebP = *patch.AllowWebP
	}
	if patch.AllowGIF != nil {
		next.AllowGIF = *patch.AllowGIF
	}
	if patch.StripEXIF != nil {
		next.StripEXIF = *patch.StripEXIF
	}
	if patch.MaxAltTextChars != nil {
		v := *patch.MaxAltTextChars
		if v < 0 || v > 1000 {
			return next, model.ErrValidation("max_alt_text_chars must be between 0 and 1000")
		}
		next.MaxAltTextChars = v
	}
	if patch.MaxHashtagsPerPost != nil {
		v := *patch.MaxHashtagsPerPost
		if v < 0 || v > 50 {
			return next, model.ErrValidation("max_hashtags_per_post must be between 0 and 50")
		}
		next.MaxHashtagsPerPost = v
	}
	if patch.MaxMentionsPerPost != nil {
		v := *patch.MaxMentionsPerPost
		if v < 0 || v > 50 {
			return next, model.ErrValidation("max_mentions_per_post must be between 0 and 50")
		}
		next.MaxMentionsPerPost = v
	}
	if patch.BlockedKeywords != nil {
		cleaned, err := normalizeStringList(*patch.BlockedKeywords, true, "blocked_keywords")
		if err != nil {
			return next, err
		}
		next.BlockedKeywords = cleaned
	}
	if patch.BlockedPostDomains != nil {
		cleaned, err := normalizeDomainList(*patch.BlockedPostDomains, "blocked_post_domains")
		if err != nil {
			return next, err
		}
		next.BlockedPostDomains = cleaned
	}

	// Registration / Onboarding
	if patch.MinHandleLength != nil {
		v := *patch.MinHandleLength
		if v < 1 || v > 30 {
			return next, model.ErrValidation("min_handle_length must be between 1 and 30")
		}
		next.MinHandleLength = v
	}
	if patch.MinPasswordLength != nil {
		v := *patch.MinPasswordLength
		if v < 6 || v > 128 {
			return next, model.ErrValidation("min_password_length must be between 6 and 128")
		}
		next.MinPasswordLength = v
	}
	if patch.ReservedHandles != nil {
		cleaned, err := normalizeHandleList(*patch.ReservedHandles, "reserved_handles")
		if err != nil {
			return next, err
		}
		next.ReservedHandles = cleaned
	}
	if patch.AllowedEmailDomains != nil {
		cleaned, err := normalizeDomainList(*patch.AllowedEmailDomains, "allowed_email_domains")
		if err != nil {
			return next, err
		}
		next.AllowedEmailDomains = cleaned
	}
	if patch.BlockedEmailDomains != nil {
		cleaned, err := normalizeDomainList(*patch.BlockedEmailDomains, "blocked_email_domains")
		if err != nil {
			return next, err
		}
		next.BlockedEmailDomains = cleaned
	}
	if patch.DefaultFollowHandles != nil {
		cleaned, err := normalizeHandleList(*patch.DefaultFollowHandles, "default_follow_handles")
		if err != nil {
			return next, err
		}
		next.DefaultFollowHandles = cleaned
	}

	// Timeline / Cache
	if patch.FanoutCelebrityThreshold != nil {
		v := *patch.FanoutCelebrityThreshold
		if v < 1 || v > 1_000_000 {
			return next, model.ErrValidation("fanout_celebrity_threshold must be between 1 and 1000000")
		}
		next.FanoutCelebrityThreshold = v
	}
	if patch.HomeTimelineCacheDepth != nil {
		v := *patch.HomeTimelineCacheDepth
		if v < 50 || v > 5000 {
			return next, model.ErrValidation("home_timeline_cache_depth must be between 50 and 5000")
		}
		next.HomeTimelineCacheDepth = v
	}
	if patch.GlobalTimelineCacheDepth != nil {
		v := *patch.GlobalTimelineCacheDepth
		if v < 100 || v > 10000 {
			return next, model.ErrValidation("global_timeline_cache_depth must be between 100 and 10000")
		}
		next.GlobalTimelineCacheDepth = v
	}
	if patch.EnableGlobalLatestTab != nil {
		next.EnableGlobalLatestTab = *patch.EnableGlobalLatestTab
	}
	if patch.EnableViewCounters != nil {
		next.EnableViewCounters = *patch.EnableViewCounters
	}
	if patch.ViewDedupWindowHours != nil {
		v := *patch.ViewDedupWindowHours
		if v < 1 || v > 168 {
			return next, model.ErrValidation("view_dedup_window_hours must be between 1 and 168")
		}
		next.ViewDedupWindowHours = v
	}
	if patch.ViewFlushIntervalSec != nil {
		v := *patch.ViewFlushIntervalSec
		if v < 1 || v > 60 {
			return next, model.ErrValidation("view_flush_interval_sec must be between 1 and 60")
		}
		next.ViewFlushIntervalSec = v
	}

	// Security / Rate Limits
	if patch.RateLimitRPS != nil {
		v := *patch.RateLimitRPS
		if v < 1 || v > 10000 {
			return next, model.ErrValidation("rate_limit_rps must be between 1 and 10000")
		}
		next.RateLimitRPS = v
	}
	if patch.PostsPerHourLimit != nil {
		v := *patch.PostsPerHourLimit
		if v < 0 || v > 100000 {
			return next, model.ErrValidation("posts_per_hour_limit must be between 0 and 100000")
		}
		next.PostsPerHourLimit = v
	}
	if patch.RepliesPerHourLimit != nil {
		v := *patch.RepliesPerHourLimit
		if v < 0 || v > 100000 {
			return next, model.ErrValidation("replies_per_hour_limit must be between 0 and 100000")
		}
		next.RepliesPerHourLimit = v
	}
	if patch.FollowsPerHourLimit != nil {
		v := *patch.FollowsPerHourLimit
		if v < 0 || v > 100000 {
			return next, model.ErrValidation("follows_per_hour_limit must be between 0 and 100000")
		}
		next.FollowsPerHourLimit = v
	}
	if patch.LoginAttemptsPer15m != nil {
		v := *patch.LoginAttemptsPer15m
		if v < 1 || v > 1000 {
			return next, model.ErrValidation("login_attempts_per_15m must be between 1 and 1000")
		}
		next.LoginAttemptsPer15m = v
	}
	if patch.SessionTTLHours != nil {
		v := *patch.SessionTTLHours
		if v < 1 || v > 8760 {
			return next, model.ErrValidation("session_ttl_hours must be between 1 and 8760")
		}
		next.SessionTTLHours = v
	}
	if patch.MaxSessionsPerUser != nil {
		v := *patch.MaxSessionsPerUser
		if v < 1 || v > 100 {
			return next, model.ErrValidation("max_sessions_per_user must be between 1 and 100")
		}
		next.MaxSessionsPerUser = v
	}
	if patch.NewAccountCooldownMin != nil {
		v := *patch.NewAccountCooldownMin
		if v < 0 || v > 10080 {
			return next, model.ErrValidation("new_account_cooldown_min must be between 0 and 10080")
		}
		next.NewAccountCooldownMin = v
	}
	if patch.BlockedIPs != nil {
		cleaned, err := normalizeIPList(*patch.BlockedIPs, "blocked_ips")
		if err != nil {
			return next, err
		}
		next.BlockedIPs = cleaned
	}
	if patch.AllowedIPs != nil {
		cleaned, err := normalizeIPList(*patch.AllowedIPs, "allowed_ips")
		if err != nil {
			return next, err
		}
		next.AllowedIPs = cleaned
	}

	// Self-Hosted SMTP
	if patch.SMTPEnabled != nil {
		next.SMTPEnabled = *patch.SMTPEnabled
	}
	if patch.SMTPHost != nil {
		v := strings.TrimSpace(*patch.SMTPHost)
		if len(v) > 255 || strings.ContainsAny(v, " \t\r\n/") {
			return next, model.ErrValidation("Invalid smtp_host")
		}
		next.SMTPHost = v
	}
	if patch.SMTPPort != nil {
		v := *patch.SMTPPort
		if v < 1 || v > 65535 {
			return next, model.ErrValidation("smtp_port must be between 1 and 65535")
		}
		next.SMTPPort = v
	}
	if patch.SMTPUsername != nil {
		next.SMTPUsername = strings.TrimSpace(*patch.SMTPUsername)
	}
	if patch.SMTPPassword != nil {
		v := *patch.SMTPPassword
		// Preserve existing persisted password when PATCH sends blank or the masked sentinel.
		if v != "" && v != model.MaskedSecretSentinel {
			next.SMTPPassword = v
		}
	}
	if patch.SMTPFrom != nil {
		v := strings.TrimSpace(*patch.SMTPFrom)
		if v != "" {
			if _, err := mail.ParseAddress(v); err != nil {
				return next, model.ErrValidation("smtp_from must be a valid email address or mailbox")
			}
		}
		next.SMTPFrom = v
	}
	if patch.SMTPTLS != nil {
		next.SMTPTLS = *patch.SMTPTLS
	}

	// Offline GeoIP & Country-of-Origin Metadata
	if patch.GeoBlockEnabled != nil {
		next.GeoBlockEnabled = *patch.GeoBlockEnabled
	}
	if patch.GeoBlockMode != nil {
		v := strings.ToLower(strings.TrimSpace(*patch.GeoBlockMode))
		switch v {
		case model.GeoBlockModeBlocklist, model.GeoBlockModeAllowlist:
			next.GeoBlockMode = v
		default:
			return next, model.ErrValidation("geo_block_mode must be 'blocklist' or 'allowlist'")
		}
	}
	if patch.GeoBlockScope != nil {
		v := strings.ToLower(strings.TrimSpace(*patch.GeoBlockScope))
		switch v {
		case model.GeoBlockScopeAll, model.GeoBlockScopeRegister, model.GeoBlockScopeWrite:
			next.GeoBlockScope = v
		default:
			return next, model.ErrValidation("geo_block_scope must be 'all', 'register', or 'write'")
		}
	}
	if patch.GeoBlockCountries != nil {
		cleaned, err := normalizeCountryCodeList(*patch.GeoBlockCountries, "geo_block_countries")
		if err != nil {
			return next, err
		}
		next.GeoBlockCountries = cleaned
	}
	if patch.GeoBlockTrustHeader != nil {
		next.GeoBlockTrustHeader = *patch.GeoBlockTrustHeader
	}
	if patch.ShowAccountCountryTag != nil {
		next.ShowAccountCountryTag = *patch.ShowAccountCountryTag
	}

	// v2 Feature Toggles
	if patch.EnablePostEditing != nil {
		next.EnablePostEditing = *patch.EnablePostEditing
	}
	if patch.PostEditWindowMin != nil {
		v := *patch.PostEditWindowMin
		if v < 1 || v > 60 {
			return next, model.ErrValidation("post_edit_window_min must be between 1 and 60")
		}
		next.PostEditWindowMin = v
	}
	if patch.EnablePolls != nil {
		next.EnablePolls = *patch.EnablePolls
	}
	if patch.Enable2FA != nil {
		next.Enable2FA = *patch.Enable2FA
	}
	if patch.RequireStaff2FA != nil {
		next.RequireStaff2FA = *patch.RequireStaff2FA
	}
	if patch.EnableProtectedAccounts != nil {
		next.EnableProtectedAccounts = *patch.EnableProtectedAccounts
	}
	if patch.EnableRSS != nil {
		next.EnableRSS = *patch.EnableRSS
	}
	if patch.EnableDMs != nil {
		next.EnableDMs = *patch.EnableDMs
	}

	return next, nil
}

func normalizeStringList(items []string, lower bool, field string) ([]string, error) {
	if len(items) > maxListItems {
		return nil, model.ErrValidation(fmt.Sprintf("%s may contain at most %d entries", field, maxListItems))
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		if lower {
			v = strings.ToLower(v)
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out, nil
}

func normalizeHandleList(items []string, field string) ([]string, error) {
	if len(items) > maxListItems {
		return nil, model.ErrValidation(fmt.Sprintf("%s may contain at most %d entries", field, maxListItems))
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		v := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(raw), "@"))
		if v == "" {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out, nil
}

func normalizeDomainList(items []string, field string) ([]string, error) {
	if len(items) > maxListItems {
		return nil, model.ErrValidation(fmt.Sprintf("%s may contain at most %d entries", field, maxListItems))
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		v := strings.ToLower(strings.TrimSpace(raw))
		v = strings.TrimPrefix(v, "http://")
		v = strings.TrimPrefix(v, "https://")
		if idx := strings.IndexByte(v, '/'); idx >= 0 {
			v = v[:idx]
		}
		v = strings.TrimPrefix(v, "www.")
		v = strings.TrimSuffix(v, ".")
		if v == "" {
			continue
		}
		if strings.ContainsAny(v, " \t\r\n@?#") {
			return nil, model.ErrValidation(fmt.Sprintf("%s contains invalid domain %q", field, raw))
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out, nil
}

func normalizeIPList(items []string, field string) ([]string, error) {
	if len(items) > maxListItems {
		return nil, model.ErrValidation(fmt.Sprintf("%s may contain at most %d entries", field, maxListItems))
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		if _, _, ok := parseIPOrCIDR(v); !ok {
			return nil, model.ErrValidation(fmt.Sprintf("%s contains invalid IP or CIDR %q", field, raw))
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out, nil
}

func normalizeCORSOrigins(items []string) ([]string, error) {
	if len(items) > maxListItems {
		return nil, model.ErrValidation(fmt.Sprintf("allowed_cors_origins may contain at most %d entries", maxListItems))
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		v := strings.TrimRight(strings.TrimSpace(raw), "/")
		if v == "" {
			continue
		}
		if v != "*" {
			u, err := url.Parse(v)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return nil, model.ErrValidation(fmt.Sprintf("allowed_cors_origins contains invalid origin %q", raw))
			}
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out, nil
}

func normalizeCountryCodeList(items []string, field string) ([]string, error) {
	if len(items) > maxListItems {
		return nil, model.ErrValidation(fmt.Sprintf("%s may contain at most %d entries", field, maxListItems))
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		v := strings.ToUpper(strings.TrimSpace(raw))
		if v == "" {
			continue
		}
		if len(v) != 2 || v[0] < 'A' || v[0] > 'Z' || v[1] < 'A' || v[1] > 'Z' {
			return nil, model.ErrValidation(fmt.Sprintf("%s contains invalid ISO-3166 alpha-2 country code %q", field, raw))
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out, nil
}

// Policies returns a snapshot of the live InstancePolicies (including unmasked secrets for internal use).
func (s *Service) Policies() model.InstancePolicies {
	s.mu.RLock()
	p := s.settings.Policies
	s.mu.RUnlock()
	return p
}

// PoliciesMasked returns a safe copy of live InstancePolicies with secrets masked.
func (s *Service) PoliciesMasked() model.InstancePolicies {
	return s.Policies().MaskedCopy()
}

// SettingsMasked returns a snapshot of InstanceSettings with secrets masked for admin API responses.
func (s *Service) SettingsMasked() model.InstanceSettings {
	st := s.Settings()
	st.Policies = st.Policies.MaskedCopy()
	return st
}

// IsIPBlocked checks whether rawIP is denied by the live AllowedIPs / BlockedIPs policy.
func (s *Service) IsIPBlocked(rawIP string) bool {
	s.mu.RLock()
	ipPol := s.ipPolicy
	s.mu.RUnlock()
	return ipPol.isBlocked(rawIP)
}

// MaxBioChars returns the live configured maximum bio character count (1..160).
func (s *Service) MaxBioChars() int {
	p := s.Policies()
	if p.MaxBioChars < 1 || p.MaxBioChars > 160 {
		return 160
	}
	return p.MaxBioChars
}

// MaxMediaPerPost returns the live configured maximum media attachments per post (0..4).
func (s *Service) MaxMediaPerPost() int {
	p := s.Policies()
	if p.MaxMediaPerPost < 0 || p.MaxMediaPerPost > 4 {
		return 4
	}
	return p.MaxMediaPerPost
}

// MinPasswordLength returns the live configured minimum password length.
func (s *Service) MinPasswordLength() int {
	p := s.Policies()
	if p.MinPasswordLength < 6 || p.MinPasswordLength > 128 {
		return 8
	}
	return p.MinPasswordLength
}

// PostEditWindowMin returns the live configured post edit window in minutes (1..60).
func (s *Service) PostEditWindowMin() int {
	p := s.Policies()
	if p.PostEditWindowMin < 1 || p.PostEditWindowMin > 60 {
		return 15
	}
	return p.PostEditWindowMin
}

// SessionTTLHours returns the live configured session lifetime in hours.
func (s *Service) SessionTTLHours() int {
	return s.Policies().SessionTTLHours
}

// CheckHandleAllowed enforces live MinHandleLength and custom ReservedHandles policies.
func (s *Service) CheckHandleAllowed(handle string) error {
	p := s.Policies()
	h := strings.TrimSpace(handle)
	minLen := p.MinHandleLength
	if minLen < 1 {
		minLen = 3
	}
	if len(h) < minLen {
		return model.ErrValidation(fmt.Sprintf("Handle must be at least %d characters", minLen))
	}
	lower := strings.ToLower(h)
	for _, reserved := range p.ReservedHandles {
		if lower == reserved {
			return model.ErrValidation("Handle is reserved by this instance")
		}
	}
	return nil
}

// CheckRegistrationEmail enforces live AllowedEmailDomains and BlockedEmailDomains policies.
func (s *Service) CheckRegistrationEmail(email string) error {
	p := s.Policies()
	if len(p.AllowedEmailDomains) == 0 && len(p.BlockedEmailDomains) == 0 {
		return nil
	}
	atIdx := strings.LastIndexByte(email, '@')
	if atIdx <= 0 || atIdx >= len(email)-1 {
		return model.ErrValidation("Invalid email address")
	}
	domain := strings.ToLower(strings.TrimSpace(email[atIdx+1:]))

	if len(p.AllowedEmailDomains) > 0 {
		allowed := false
		for _, d := range p.AllowedEmailDomains {
			if domainMatches(domain, d) {
				allowed = true
				break
			}
		}
		if !allowed {
			return model.ErrValidation("Email domain is not permitted on this instance")
		}
	}

	for _, d := range p.BlockedEmailDomains {
		if domainMatches(domain, d) {
			return model.ErrValidation("Email domain is blocked on this instance")
		}
	}
	return nil
}

// CheckPostContent enforces live post content policies: AllowPostLinks, MaxHashtagsPerPost,
// MaxMentionsPerPost, BlockedKeywords, and BlockedPostDomains.
func (s *Service) CheckPostContent(body string, hashtags, mentions, urls []string) error {
	p := s.Policies()

	if !p.AllowPostLinks && len(urls) > 0 {
		return model.ErrValidation("Links are not allowed in posts on this instance")
	}
	if p.MaxHashtagsPerPost > 0 && len(hashtags) > p.MaxHashtagsPerPost {
		return model.ErrValidation(fmt.Sprintf("Post may contain at most %d hashtags", p.MaxHashtagsPerPost))
	}
	if p.MaxMentionsPerPost > 0 && len(mentions) > p.MaxMentionsPerPost {
		return model.ErrValidation(fmt.Sprintf("Post may contain at most %d mentions", p.MaxMentionsPerPost))
	}

	if len(p.BlockedKeywords) > 0 && body != "" {
		lowerBody := strings.ToLower(body)
		for _, kw := range p.BlockedKeywords {
			if kw != "" && strings.Contains(lowerBody, kw) {
				return model.ErrValidation("Post contains a keyword blocked by this instance")
			}
		}
	}

	if len(p.BlockedPostDomains) > 0 && len(urls) > 0 {
		for _, rawURL := range urls {
			host := extractURLHost(rawURL)
			if host == "" {
				continue
			}
			for _, blocked := range p.BlockedPostDomains {
				if domainMatches(host, blocked) {
					return model.ErrValidation("Post contains a link to a domain blocked by this instance")
				}
			}
		}
	}

	return nil
}

func domainMatches(host, rule string) bool {
	h := strings.TrimPrefix(strings.ToLower(strings.TrimSuffix(host, ".")), "www.")
	r := strings.TrimPrefix(strings.ToLower(strings.TrimSuffix(rule, ".")), "www.")
	if h == "" || r == "" {
		return false
	}
	return h == r || strings.HasSuffix(h, "."+r)
}

func extractURLHost(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// TestSMTP verifies connectivity (TCP dial, optional TLS/STARTTLS, and optional PLAIN auth)
// against the operator's own self-hosted SMTP server.
func (s *Service) TestSMTP(ctx context.Context, req model.SMTPTestRequest) (int64, error) {
	saved := s.Policies()
	host := strings.TrimSpace(req.Host)
	if host == "" {
		host = saved.SMTPHost
	}
	port := req.Port
	if port <= 0 {
		port = saved.SMTPPort
	}
	if port <= 0 {
		port = 587
	}
	username := strings.TrimSpace(req.Username)
	if username == "" && host == saved.SMTPHost {
		username = saved.SMTPUsername
	}
	password := req.Password
	if (password == "" || password == model.MaskedSecretSentinel) && host == saved.SMTPHost {
		password = saved.SMTPPassword
	}

	if host == "" {
		return 0, model.ErrValidation("SMTP host is required")
	}
	if port < 1 || port > 65535 {
		return 0, model.ErrValidation("SMTP port must be between 1 and 65535")
	}

	dialCtx, cancel := context.WithTimeout(ctx, smtpDialTimeout)
	defer cancel()

	addr := net.JoinHostPort(host, strconv.Itoa(port))
	start := time.Now()
	dialer := &net.Dialer{Timeout: smtpDialTimeout}
	conn, err := dialer.DialContext(dialCtx, "tcp", addr)
	if err != nil {
		return time.Since(start).Milliseconds(), fmt.Errorf("connect SMTP %s: %w", addr, err)
	}
	_ = conn.SetDeadline(time.Now().Add(smtpDialTimeout))

	// Implicit TLS on port 465 when TLS is enabled.
	if req.TLS && port == 465 {
		tlsConn := tls.Client(conn, &tls.Config{
			ServerName: host,
			MinVersion: tls.VersionTLS12,
		})
		if err := tlsConn.HandshakeContext(dialCtx); err != nil {
			_ = conn.Close()
			return time.Since(start).Milliseconds(), fmt.Errorf("SMTP TLS handshake: %w", err)
		}
		conn = tlsConn
	}

	client, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return time.Since(start).Milliseconds(), fmt.Errorf("SMTP greeting: %w", err)
	}
	defer func() {
		_ = client.Quit()
		_ = client.Close()
	}()

	if req.TLS && port != 465 {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(&tls.Config{
				ServerName: host,
				MinVersion: tls.VersionTLS12,
			}); err != nil {
				return time.Since(start).Milliseconds(), fmt.Errorf("SMTP STARTTLS: %w", err)
			}
		}
	}

	if username != "" {
		if ok, _ := client.Extension("AUTH"); ok {
			auth := smtp.PlainAuth("", username, password, host)
			if err := client.Auth(auth); err != nil {
				return time.Since(start).Milliseconds(), fmt.Errorf("SMTP auth: %w", err)
			}
		}
	}

	return time.Since(start).Milliseconds(), nil
}
