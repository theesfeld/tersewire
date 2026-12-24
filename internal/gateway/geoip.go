package gateway

import (
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"strings"

	"github.com/theesfeld/tersewire/internal/geoip"
	"github.com/theesfeld/tersewire/internal/model"
)

type geoIPStatusResponse struct {
	model.GeoIPStatus
	Countries []geoip.CountryInfo `json:"countries"`
}

type geoIPTestRequest struct {
	IP string `json:"ip"`
}

// geoBlockMiddleware enforces optional offline GeoIP country blocking.
// When GeoBlockEnabled is false (the default), it performs a single atomic
// policy check and immediately passes through with zero lookup overhead.
// Health checks, public config, setup/auth routes, static assets, admin/setup SPA
// pages, authenticated superadmins on all routes, and loopback/private LAN IPs
// are never blocked so operators cannot lock themselves out.
func (g *gateway) geoBlockMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g.svc.Instance == nil || g.svc.GeoIP == nil {
			next.ServeHTTP(w, r)
			return
		}

		pol := g.svc.Instance.Policies()
		if !pol.GeoBlockEnabled {
			next.ServeHTTP(w, r)
			return
		}

		path := r.URL.Path

		// Never block health checks, public config, setup, auth recovery, static SPA assets, or admin/setup pages.
		if isGeoBlockExemptPath(r.Method, path) {
			next.ServeHTTP(w, r)
			return
		}

		// Never block authenticated superadmins on ANY route so remote operators can never lock themselves out.
		viewer := viewerFromContext(r.Context())
		if viewer == nil && g.svc.Gizmoduck != nil {
			if tok := extractAuthToken(r); tok != "" {
				if u, err := g.svc.Gizmoduck.AuthenticateToken(r.Context(), tok); err == nil && u != nil {
					viewer = u
				}
			}
		}
		if viewer != nil && viewer.IsSuperadmin() {
			next.ServeHTTP(w, r)
			return
		}

		// Apply configured scope filter.
		switch pol.GeoBlockScope {
		case model.GeoBlockScopeRegister:
			if r.Method != http.MethodPost || path != "/api/v1/auth/register" {
				next.ServeHTTP(w, r)
				return
			}
		case model.GeoBlockScopeWrite:
			switch r.Method {
			case http.MethodPost, http.MethodPatch, http.MethodPut, http.MethodDelete:
				// Check mutating endpoints.
			default:
				next.ServeHTTP(w, r)
				return
			}
		default:
			// model.GeoBlockScopeAll: check all remaining requests.
		}

		ip := clientIP(r)
		if geoip.IsPrivateIP(ip) {
			next.ServeHTTP(w, r)
			return
		}

		cc, src := g.svc.GeoIP.ResolveRequestCountry(ip, r.Header, g.isTrustedProxyRequest(r), pol.GeoBlockTrustHeader)
		if g.svc.GeoIP.ShouldBlockResolved(cc, src, pol.GeoBlockMode, pol.GeoBlockCountries) {
			writeError(w, model.ErrGeoBlocked("Access from your region is not permitted on this instance"))
			return
		}

		next.ServeHTTP(w, r)
	})
}

func isGeoBlockExemptPath(method, path string) bool {
	if path == "/api/v1/health" ||
		path == "/api/v1/config" ||
		path == "/api/v1/setup" ||
		strings.HasPrefix(path, "/api/v1/setup/") ||
		path == "/api/v1/auth/login" ||
		path == "/api/v1/auth/2fa/verify" ||
		path == "/api/v1/auth/me" ||
		path == "/api/v1/auth/logout" {
		return true
	}

	if strings.HasPrefix(path, "/assets/") ||
		strings.HasPrefix(path, "/brand/") ||
		strings.HasPrefix(path, "/favicon") ||
		strings.HasPrefix(path, "/manifest") {
		return true
	}

	if method == http.MethodGet || method == http.MethodHead {
		if path == "/admin" || strings.HasPrefix(path, "/admin/") ||
			path == "/setup" || strings.HasPrefix(path, "/setup/") ||
			path == "/login" {
			return true
		}
	}

	return false
}

func (g *gateway) buildGeoIPStatus() model.GeoIPStatus {
	loaded, dbPath, sizeBytes, buildEpoch, dbType := g.svc.GeoIP.Status()
	pol := model.DefaultInstancePolicies()
	if g.svc.Instance != nil {
		pol = g.svc.Instance.Policies()
	}
	return model.GeoIPStatus{
		Loaded:         loaded,
		Path:           dbPath,
		SizeBytes:      sizeBytes,
		BuildEpoch:     buildEpoch,
		DBType:         dbType,
		Enabled:        pol.GeoBlockEnabled,
		Mode:           pol.GeoBlockMode,
		Scope:          pol.GeoBlockScope,
		CountriesCount: len(pol.GeoBlockCountries),
		TrustHeader:    pol.GeoBlockTrustHeader,
	}
}

func (g *gateway) handleAdminGeoIPStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, geoIPStatusResponse{
		GeoIPStatus: g.buildGeoIPStatus(),
		Countries:   geoip.AllCountries(),
	})
}

func (g *gateway) handleAdminGeoIPUpload(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}
	if g.svc.GeoIP == nil {
		writeError(w, model.NewAppError(http.StatusServiceUnavailable, model.ErrCodeInternal, "Offline GeoIP service is unavailable"))
		return
	}

	// Cap request body to 64 MiB + 1 MiB multipart framing overhead.
	r.Body = http.MaxBytesReader(w, r.Body, geoip.DefaultMaxUploadBytes+(1<<20))
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			writeError(w, model.NewAppError(http.StatusRequestEntityTooLarge, model.ErrCodeValidationError, "GeoIP database file exceeds 64 MiB limit"))
			return
		}
		writeError(w, model.ErrValidation("Expected multipart/form-data with 'file' field"))
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, model.ErrValidation("Missing multipart form field 'file'"))
		return
	}
	defer file.Close()

	if err := g.svc.GeoIP.SaveAndLoadMMDB(file, geoip.DefaultMaxUploadBytes); err != nil {
		switch {
		case errors.Is(err, geoip.ErrFileTooLarge):
			writeError(w, model.NewAppError(http.StatusRequestEntityTooLarge, model.ErrCodeValidationError, "GeoIP database file exceeds 64 MiB limit"))
		case errors.Is(err, geoip.ErrEmptyUpload):
			writeError(w, model.ErrValidation("Uploaded GeoIP database file is empty"))
		case errors.Is(err, geoip.ErrInvalidMMDB):
			writeError(w, model.ErrValidation("Invalid or corrupt MaxMind MMDB database file"))
		default:
			writeError(w, err)
		}
		return
	}

	status := g.buildGeoIPStatus()
	filename := ""
	if header != nil {
		filename = header.Filename
	}
	g.logAudit(r, viewer, "geoip.upload", "geoip", "country.mmdb", "Uploaded offline GeoIP MMDB database", map[string]any{
		"filename":    filename,
		"size_bytes":  status.SizeBytes,
		"db_type":     status.DBType,
		"build_epoch": status.BuildEpoch,
	})

	writeJSON(w, http.StatusOK, geoIPStatusResponse{
		GeoIPStatus: status,
		Countries:   geoip.AllCountries(),
	})
}

func (g *gateway) handleAdminGeoIPTest(w http.ResponseWriter, r *http.Request) {
	var req geoIPTestRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	ip := strings.TrimSpace(req.IP)
	if ip == "" {
		writeError(w, model.ErrValidation("IP address is required"))
		return
	}
	if _, err := netip.ParseAddr(ip); err != nil {
		writeError(w, model.ErrValidation("Invalid IP address"))
		return
	}

	pol := model.DefaultInstancePolicies()
	if g.svc.Instance != nil {
		pol = g.svc.Instance.Policies()
	}

	cc, src, _ := g.svc.GeoIP.LookupIP(ip)
	countryName := ""
	if cc != "" {
		countryName = geoip.CountryName(cc)
	}

	wouldBlock := g.svc.GeoIP.ShouldBlockResolved(cc, src, pol.GeoBlockMode, pol.GeoBlockCountries)
	blocked := pol.GeoBlockEnabled && wouldBlock

	var reason string
	switch {
	case src == geoip.SourcePrivate:
		reason = "Private or loopback IP addresses are never geo-blocked"
	case !pol.GeoBlockEnabled:
		if wouldBlock {
			reason = "Geo-blocking is currently disabled (would be blocked if enabled)"
		} else {
			reason = "Geo-blocking is currently disabled"
		}
	case blocked && cc == "":
		reason = "Unmapped public IP is blocked under allowlist mode"
	case blocked && pol.GeoBlockMode == model.GeoBlockModeBlocklist:
		reason = fmt.Sprintf("Country %s is in the configured blocklist", cc)
	case blocked && pol.GeoBlockMode == model.GeoBlockModeAllowlist:
		reason = fmt.Sprintf("Country %s is not in the configured allowlist", cc)
	case cc != "":
		reason = fmt.Sprintf("Country %s is permitted by current geo-blocking policy", cc)
	default:
		if !g.svc.GeoIP.Loaded() {
			reason = "No offline MMDB database is currently loaded"
		} else {
			reason = "IP address did not match a country entry in the local database"
		}
	}

	writeJSON(w, http.StatusOK, model.GeoIPTestResponse{
		IP:          ip,
		CountryCode: cc,
		CountryName: countryName,
		Source:      src,
		Blocked:     blocked,
		Reason:      reason,
	})
}
