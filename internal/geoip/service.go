package geoip

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/oschwald/maxminddb-golang"
)

const (
	// DefaultMaxUploadBytes is the maximum allowed size for an uploaded MMDB file (64 MiB).
	DefaultMaxUploadBytes int64 = 64 << 20

	// HeaderGeoCountry is the primary reverse-proxy country header checked when
	// both trustProxy and trustGeoHeader are enabled.
	HeaderGeoCountry = "X-Geo-Country"

	// HeaderGeoIPCountryCode is the fallback reverse-proxy country header checked
	// when both trustProxy and trustGeoHeader are enabled.
	HeaderGeoIPCountryCode = "GeoIP-Country-Code"

	// SourceMMDB indicates the country was resolved offline from the local .mmdb file.
	SourceMMDB = "mmdb"

	// SourceHeader indicates the country was resolved from a trusted reverse-proxy header.
	SourceHeader = "header"

	// SourcePrivate indicates the IP address is loopback, private LAN, or non-public.
	SourcePrivate = "private"
)

var (
	// ErrInvalidMMDB is returned when a file cannot be opened or validated as an MMDB database.
	ErrInvalidMMDB = errors.New("invalid or corrupt mmdb file")

	// ErrFileTooLarge is returned when an uploaded MMDB exceeds the configured size limit.
	ErrFileTooLarge = errors.New("mmdb file exceeds maximum allowed size")

	// ErrEmptyUpload is returned when an uploaded MMDB contains zero bytes.
	ErrEmptyUpload = errors.New("mmdb upload is empty")

	// ErrNoDataDir is returned when SaveAndLoadMMDB is called without a configured dataDir.
	ErrNoDataDir = errors.New("geoip data directory is not configured")

	// cgnatPrefix is RFC 6598 Shared Address Space (100.64.0.0/10), commonly used
	// by carrier-grade NAT and private mesh networks.
	cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")
)

// mmdbCountryRecord decodes standard MaxMind GeoLite2, DB-IP, and GeoOpen
// country MMDB schemas without any external network lookups.
type mmdbCountryRecord struct {
	Country struct {
		ISOCode string `maxminddb:"iso_code"`
	} `maxminddb:"country"`
	RegisteredCountry struct {
		ISOCode string `maxminddb:"iso_code"`
	} `maxminddb:"registered_country"`
	ISOCode     string `maxminddb:"iso_code"`
	CountryCode string `maxminddb:"country_code"`
}

// Service provides thread-safe, 100% offline IP-to-country lookups using a
// memory-mapped MaxMind DB (.mmdb) file with optional trusted proxy header fallback.
type Service struct {
	mu         sync.RWMutex
	uploadMu   sync.Mutex
	dataDir    string
	reader     *maxminddb.Reader
	path       string
	sizeBytes  int64
	buildEpoch int64
	dbType     string
}

// New creates an offline GeoIP Service. If envPath is non-empty it attempts to
// load that file; otherwise it attempts to load {dataDir}/geoip/country.mmdb if
// present on disk. If no database is installed yet, Service starts unloaded
// (Loaded() == false) without failing.
func New(dataDir, envPath string) *Service {
	s := &Service{
		dataDir: strings.TrimSpace(dataDir),
	}

	target := strings.TrimSpace(envPath)
	if target == "" && s.dataDir != "" {
		candidate := filepath.Join(s.dataDir, "geoip", "country.mmdb")
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			target = candidate
		}
	}

	if target != "" {
		_ = s.LoadFile(target)
	}

	return s
}

// Loaded reports whether a valid offline .mmdb database is currently active.
func (s *Service) Loaded() bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.reader != nil
}

// LoadFile opens and validates the .mmdb file at path, atomically swaps it in as
// the active reader, and closes any previously loaded reader cleanly.
// On validation or I/O error, the existing active reader remains untouched.
func (s *Service) LoadFile(path string) error {
	if s == nil {
		return errors.New("geoip service is nil")
	}

	cleanPath := filepath.Clean(strings.TrimSpace(path))
	if cleanPath == "" || cleanPath == "." {
		return fmt.Errorf("%w: empty path", ErrInvalidMMDB)
	}

	info, err := os.Stat(cleanPath)
	if err != nil {
		return fmt.Errorf("stat mmdb file: %w", err)
	}
	if info.IsDir() {
		return fmt.Errorf("%w: path is a directory", ErrInvalidMMDB)
	}
	if info.Size() == 0 {
		return fmt.Errorf("%w: file is empty", ErrInvalidMMDB)
	}

	reader, err := openAndValidateMMDB(cleanPath)
	if err != nil {
		return err
	}

	s.mu.Lock()
	old := s.reader
	s.reader = reader
	s.path = cleanPath
	s.sizeBytes = info.Size()
	s.buildEpoch = int64(reader.Metadata.BuildEpoch)
	s.dbType = reader.Metadata.DatabaseType
	s.mu.Unlock()

	if old != nil {
		_ = old.Close()
	}

	return nil
}

// SaveAndLoadMMDB streams an uploaded .mmdb database (up to maxBytes; defaults
// to 64 MiB when maxBytes <= 0) into a temporary file under {dataDir}/geoip/,
// validates that it opens cleanly with maxminddb.Open, atomically renames it to
// country.mmdb, and hot-swaps the active reader with zero downtime.
func (s *Service) SaveAndLoadMMDB(r io.Reader, maxBytes int64) error {
	if s == nil {
		return errors.New("geoip service is nil")
	}
	if r == nil {
		return ErrEmptyUpload
	}
	if s.dataDir == "" {
		return ErrNoDataDir
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxUploadBytes
	}

	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()

	geoDir := filepath.Join(s.dataDir, "geoip")
	if err := os.MkdirAll(geoDir, 0o750); err != nil {
		return fmt.Errorf("create geoip directory: %w", err)
	}

	tmpFile, err := os.CreateTemp(geoDir, "country-*.mmdb.tmp")
	if err != nil {
		return fmt.Errorf("create temp mmdb file: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	written, copyErr := io.Copy(tmpFile, io.LimitReader(r, maxBytes+1))
	if copyErr != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("write uploaded mmdb: %w", copyErr)
	}
	if written == 0 {
		_ = tmpFile.Close()
		return ErrEmptyUpload
	}
	if written > maxBytes {
		_ = tmpFile.Close()
		return fmt.Errorf("%w: limit is %d bytes", ErrFileTooLarge, maxBytes)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("sync uploaded mmdb: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("close uploaded mmdb: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o640); err != nil {
		return fmt.Errorf("chmod uploaded mmdb: %w", err)
	}

	// Validate the staged file before touching the live country.mmdb path.
	validationReader, err := openAndValidateMMDB(tmpPath)
	if err != nil {
		return err
	}
	_ = validationReader.Close()

	finalPath := filepath.Join(geoDir, "country.mmdb")
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return fmt.Errorf("install mmdb file: %w", err)
	}
	cleanupTmp = false

	return s.LoadFile(finalPath)
}

// LookupIP resolves ipStr offline. Loopback, private LAN, link-local, multicast,
// unspecified, and RFC 6598 CGNAT addresses return ("", "private", false).
// Public IPs perform a memory-mapped lookup against the active .mmdb reader and
// return an uppercase 2-letter ISO code with source "mmdb".
func (s *Service) LookupIP(ipStr string) (countryCode string, source string, ok bool) {
	addr, valid := parseIPAddr(ipStr)
	if !valid {
		return "", "", false
	}

	if isNonPublicAddr(addr) {
		return "", SourcePrivate, false
	}

	if s == nil {
		return "", "", false
	}

	s.mu.RLock()
	reader := s.reader
	if reader == nil {
		s.mu.RUnlock()
		return "", "", false
	}

	var rec mmdbCountryRecord
	err := reader.Lookup(net.IP(addr.AsSlice()), &rec)
	s.mu.RUnlock()
	if err != nil {
		return "", "", false
	}

	for _, candidate := range []string{
		rec.Country.ISOCode,
		rec.RegisteredCountry.ISOCode,
		rec.ISOCode,
		rec.CountryCode,
	} {
		if code, good := normalizeTwoLetterCode(candidate); good {
			return code, SourceMMDB, true
		}
	}

	return "", "", false
}

// ResolveRequestCountry resolves the request's country code.
// It checks the local offline .mmdb first ("mmdb"). Private/loopback client IPs
// always return ("", "private") so local admins and healthchecks are never
// overridden by headers. If the local .mmdb is unloaded or has no match AND both
// trustProxy and trustGeoHeader are true, it checks X-Geo-Country then
// GeoIP-Country-Code with strict ^[A-Za-z]{2}$ validation, returning the
// uppercase ISO code with source "header".
func (s *Service) ResolveRequestCountry(
	ipStr string,
	headers http.Header,
	trustProxy bool,
	trustGeoHeader bool,
) (countryCode string, source string) {
	code, src, ok := s.LookupIP(ipStr)
	if ok {
		return code, src
	}
	if src == SourcePrivate {
		return "", SourcePrivate
	}

	if !trustProxy || !trustGeoHeader || headers == nil {
		return "", ""
	}

	for _, hdr := range []string{HeaderGeoCountry, HeaderGeoIPCountryCode} {
		if normalized, good := normalizeTwoLetterCode(headers.Get(hdr)); good {
			return normalized, SourceHeader
		}
	}

	return "", ""
}

// ShouldBlock evaluates whether a resolved countryCode should be blocked under
// the given mode ("blocklist" or "allowlist") and country list.
//
// An empty countryCode (such as loopback/private IPs) is NEVER blocked so
// localhost/LAN admins and healthchecks cannot lock themselves out.
//   - mode == "blocklist": blocks when countryCode is present in countries.
//   - mode == "allowlist": blocks when len(countries) > 0 and countryCode is NOT in countries.
func (s *Service) ShouldBlock(countryCode string, mode string, countries []string) bool {
	code, ok := normalizeTwoLetterCode(countryCode)
	if !ok {
		return false
	}

	normalizedMode := strings.ToLower(strings.TrimSpace(mode))
	if normalizedMode != "blocklist" && normalizedMode != "allowlist" {
		return false
	}

	inList := false
	hasEntries := false
	for _, entry := range countries {
		if c, good := normalizeTwoLetterCode(entry); good {
			hasEntries = true
			if c == code {
				inList = true
				break
			}
		}
	}
	if !hasEntries {
		return false
	}

	if normalizedMode == "blocklist" {
		return inList
	}
	return !inList
}

// ShouldBlockResolved evaluates blocking using both the resolved countryCode and
// source returned by ResolveRequestCountry.
//
// Private/loopback IPs (source == "private") are NEVER blocked. Under allowlist
// mode with at least one valid country configured, an unknown public IP
// (countryCode == "" and source != "private") is blocked when an .mmdb database
// is loaded.
func (s *Service) ShouldBlockResolved(countryCode, source, mode string, countries []string) bool {
	if source == SourcePrivate {
		return false
	}
	if countryCode != "" {
		return s.ShouldBlock(countryCode, mode, countries)
	}

	normalizedMode := strings.ToLower(strings.TrimSpace(mode))
	if normalizedMode != "allowlist" {
		return false
	}

	hasEntries := false
	for _, entry := range countries {
		if _, good := normalizeTwoLetterCode(entry); good {
			hasEntries = true
			break
		}
	}
	if !hasEntries {
		return false
	}

	return s.Loaded()
}

// Status returns metadata about the currently loaded offline MMDB database.
func (s *Service) Status() (loaded bool, path string, sizeBytes int64, buildEpoch int64, dbType string) {
	if s == nil {
		return false, "", 0, 0, ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.reader == nil {
		return false, "", 0, 0, ""
	}
	return true, s.path, s.sizeBytes, s.buildEpoch, s.dbType
}

// Close releases the memory-mapped database reader if one is loaded.
// Calling Close multiple times is safe.
func (s *Service) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	old := s.reader
	s.reader = nil
	s.path = ""
	s.sizeBytes = 0
	s.buildEpoch = 0
	s.dbType = ""
	s.mu.Unlock()

	if old != nil {
		return old.Close()
	}
	return nil
}

// IsPrivateIP reports whether ipStr parses to a loopback, private LAN,
// link-local, multicast, unspecified, or RFC 6598 CGNAT IP address.
func IsPrivateIP(ipStr string) bool {
	addr, ok := parseIPAddr(ipStr)
	if !ok {
		return false
	}
	return isNonPublicAddr(addr)
}

func openAndValidateMMDB(path string) (*maxminddb.Reader, error) {
	reader, err := maxminddb.Open(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidMMDB, err)
	}

	// Perform lightweight smoke lookups to confirm tree and decoder integrity
	// without paying full-file O(N) verification cost on large 64 MiB databases.
	var rec mmdbCountryRecord
	if err := reader.Lookup(net.IPv4(8, 8, 8, 8), &rec); err != nil {
		_ = reader.Close()
		return nil, fmt.Errorf("%w: ipv4 lookup validation failed: %v", ErrInvalidMMDB, err)
	}
	if reader.Metadata.IPVersion == 6 {
		var rec6 mmdbCountryRecord
		if err := reader.Lookup(net.ParseIP("2001:4860:4860::8888"), &rec6); err != nil {
			_ = reader.Close()
			return nil, fmt.Errorf("%w: ipv6 lookup validation failed: %v", ErrInvalidMMDB, err)
		}
	}

	return reader, nil
}

func parseIPAddr(raw string) (netip.Addr, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return netip.Addr{}, false
	}

	// Strip optional :port (e.g. from http.Request.RemoteAddr).
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	} else {
		// Handle bare bracketed IPv6 without port such as "[::1]".
		if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
			s = s[1 : len(s)-1]
		}
	}

	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, false
	}

	// Strip IPv6 zone identifier and unmap IPv4-mapped IPv6 addresses
	// (e.g. ::ffff:127.0.0.1 -> 127.0.0.1).
	addr = addr.WithZone("").Unmap()
	return addr, true
}

func isNonPublicAddr(addr netip.Addr) bool {
	return addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() ||
		cgnatPrefix.Contains(addr)
}

func normalizeTwoLetterCode(raw string) (string, bool) {
	s := strings.Trim(raw, " \t")
	if len(s) != 2 {
		return "", false
	}
	b0, b1 := s[0], s[1]
	if !isASCIIAlpha(b0) || !isASCIIAlpha(b1) {
		return "", false
	}
	return strings.ToUpper(s), true
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}
