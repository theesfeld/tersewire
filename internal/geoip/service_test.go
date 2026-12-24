package geoip

import (
	"bytes"
	"encoding/binary"
	"errors"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

type testMMDBEntry struct {
	prefix            string
	countryISO        string
	registeredISO     string
	topLevelISO       string
	topLevelCountryCd string
}

// buildTestMMDB constructs a genuine, spec-compliant MaxMind DB v2.0 binary
// completely offline in memory so unit tests exercise real maxminddb.Open and
// memory-mapped lookups without external network calls or binary fixtures.
func buildTestMMDB(t *testing.T, ipVersion uint16, dbType string, buildEpoch uint64, entries []testMMDBEntry) []byte {
	t.Helper()

	type trieNode struct {
		left  int
		right int
	}

	// Negative index convention while constructing trie:
	//   -1 == empty (points to nodeCount)
	//   -(offset + 2) == data section offset
	nodes := []trieNode{{left: -1, right: -1}}

	var dataBuf bytes.Buffer
	addData := func(e testMMDBEntry) int {
		offset := dataBuf.Len()
		m := make(map[string]any)
		if e.countryISO != "" {
			m["country"] = map[string]any{"iso_code": e.countryISO}
		}
		if e.registeredISO != "" {
			m["registered_country"] = map[string]any{"iso_code": e.registeredISO}
		}
		if e.topLevelISO != "" {
			m["iso_code"] = e.topLevelISO
		}
		if e.topLevelCountryCd != "" {
			m["country_code"] = e.topLevelCountryCd
		}
		encodeMMDBValue(&dataBuf, m)
		return offset
	}

	totalBits := 32
	if ipVersion == 6 {
		totalBits = 128
	}

	for _, e := range entries {
		pfx := netip.MustParsePrefix(e.prefix)
		addr := pfx.Addr()
		bits := pfx.Bits()

		var rawBytes []byte
		if ipVersion == 4 {
			a4 := addr.As4()
			rawBytes = a4[:]
		} else {
			if addr.Is4() {
				// maxminddb-golang looks up IPv4 inside an IPv6 tree under ::/96.
				a4 := addr.As4()
				rawBytes = make([]byte, 16)
				copy(rawBytes[12:], a4[:])
				bits += 96
			} else {
				a16 := addr.As16()
				rawBytes = a16[:]
			}
		}

		dataOffset := addData(e)
		dataMarker := -(dataOffset + 2)

		cur := 0
		for i := 0; i < bits && i < totalBits; i++ {
			bit := (rawBytes[i/8] >> uint(7-(i%8))) & 1
			isLast := i == bits-1

			if bit == 0 {
				if isLast {
					nodes[cur].left = dataMarker
				} else {
					if nodes[cur].left < 0 {
						next := len(nodes)
						nodes = append(nodes, trieNode{left: -1, right: -1})
						nodes[cur].left = next
					}
					cur = nodes[cur].left
				}
			} else {
				if isLast {
					nodes[cur].right = dataMarker
				} else {
					if nodes[cur].right < 0 {
						next := len(nodes)
						nodes = append(nodes, trieNode{left: -1, right: -1})
						nodes[cur].right = next
					}
					cur = nodes[cur].right
				}
			}
		}
	}

	nodeCount := uint32(len(nodes))

	var out bytes.Buffer
	writeRec24 := func(v int) {
		var val uint32
		switch {
		case v == -1:
			val = nodeCount
		case v < -1:
			dataOffset := uint32(-(v + 2))
			val = nodeCount + 16 + dataOffset
		default:
			val = uint32(v)
		}
		out.WriteByte(byte(val >> 16))
		out.WriteByte(byte(val >> 8))
		out.WriteByte(byte(val))
	}

	for _, n := range nodes {
		writeRec24(n.left)
		writeRec24(n.right)
	}

	// 16-byte zero separator between search tree and data section.
	out.Write(make([]byte, 16))
	out.Write(dataBuf.Bytes())

	// Metadata marker + metadata map.
	out.Write([]byte("\xab\xcd\xefMaxMind.com"))
	meta := map[string]any{
		"binary_format_major_version": uint16(2),
		"binary_format_minor_version": uint16(0),
		"build_epoch":                 buildEpoch,
		"database_type":               dbType,
		"description": map[string]any{
			"en": "Tersewire offline test GeoIP country database",
		},
		"ip_version":  ipVersion,
		"languages":   []any{"en"},
		"node_count":  nodeCount,
		"record_size": uint16(24),
	}
	encodeMMDBValue(&out, meta)
	return out.Bytes()
}

func encodeMMDBControl(buf *bytes.Buffer, typ byte, size int) {
	var ext byte
	if typ > 7 {
		ext = typ - 7
		typ = 0
	}
	switch {
	case size < 29:
		buf.WriteByte((typ << 5) | byte(size))
		if typ == 0 {
			buf.WriteByte(ext)
		}
	case size < 285:
		buf.WriteByte((typ << 5) | 29)
		if typ == 0 {
			buf.WriteByte(ext)
		}
		buf.WriteByte(byte(size - 29))
	default:
		buf.WriteByte((typ << 5) | 30)
		if typ == 0 {
			buf.WriteByte(ext)
		}
		var b [2]byte
		binary.BigEndian.PutUint16(b[:], uint16(size-285))
		buf.Write(b[:])
	}
}

func encodeMMDBValue(buf *bytes.Buffer, v any) {
	switch val := v.(type) {
	case string:
		encodeMMDBControl(buf, 2, len(val))
		buf.WriteString(val)
	case uint16:
		var b [2]byte
		binary.BigEndian.PutUint16(b[:], val)
		trimmed := trimLeadingZeros(b[:])
		encodeMMDBControl(buf, 5, len(trimmed))
		buf.Write(trimmed)
	case uint32:
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], val)
		trimmed := trimLeadingZeros(b[:])
		encodeMMDBControl(buf, 6, len(trimmed))
		buf.Write(trimmed)
	case uint64:
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], val)
		trimmed := trimLeadingZeros(b[:])
		encodeMMDBControl(buf, 9, len(trimmed))
		buf.Write(trimmed)
	case []any:
		encodeMMDBControl(buf, 11, len(val))
		for _, elem := range val {
			encodeMMDBValue(buf, elem)
		}
	case map[string]any:
		encodeMMDBControl(buf, 7, len(val))
		for k, elem := range val {
			encodeMMDBValue(buf, k)
			encodeMMDBValue(buf, elem)
		}
	default:
		panic("unsupported test mmdb value type")
	}
}

func trimLeadingZeros(b []byte) []byte {
	i := 0
	for i < len(b) && b[i] == 0 {
		i++
	}
	return b[i:]
}

func TestCountriesHelpers(t *testing.T) {
	if got := CountryName("US"); got != "United States" {
		t.Fatalf("CountryName(US) = %q, want United States", got)
	}
	if got := CountryName(" de "); got != "Germany" {
		t.Fatalf("CountryName(' de ') = %q, want Germany", got)
	}
	if got := CountryName("ZZ"); got != "" {
		t.Fatalf("CountryName(ZZ) = %q, want empty", got)
	}

	if !IsValidCountry("JP") || !IsValidCountry("gb") || !IsValidCountry("XK") {
		t.Fatal("expected valid ISO codes to pass IsValidCountry")
	}
	if IsValidCountry("ZZ") || IsValidCountry("USA") || IsValidCountry("") {
		t.Fatal("expected invalid codes to fail IsValidCountry")
	}

	all := AllCountries()
	if len(all) < 249 {
		t.Fatalf("AllCountries() len = %d, want >= 249", len(all))
	}
	for i := 1; i < len(all); i++ {
		if all[i-1].Name > all[i].Name {
			t.Fatalf("AllCountries() not sorted at index %d: %q > %q", i, all[i-1].Name, all[i].Name)
		}
	}

	// Ensure defensive copy cannot mutate built-in table.
	all[0].Code = "XX"
	all[0].Name = "Tampered"
	allAgain := AllCountries()
	if allAgain[0].Name == "Tampered" {
		t.Fatal("AllCountries() returned aliased slice")
	}
}

func TestNewUnloadedAndAutoLoad(t *testing.T) {
	dir := t.TempDir()

	// Graceful unloaded start when no file exists.
	svc := New(dir, "")
	defer func() { _ = svc.Close() }()

	if svc.Loaded() {
		t.Fatal("expected Loaded() == false when no mmdb exists")
	}
	loaded, path, sizeBytes, buildEpoch, dbType := svc.Status()
	if loaded || path != "" || sizeBytes != 0 || buildEpoch != 0 || dbType != "" {
		t.Fatalf("unexpected unloaded Status(): %v %q %d %d %q", loaded, path, sizeBytes, buildEpoch, dbType)
	}

	// Write country.mmdb into {dataDir}/geoip/country.mmdb and verify auto-load.
	mmdbBytes := buildTestMMDB(t, 6, "GeoLite2-Country", 1735000000, []testMMDBEntry{
		{prefix: "198.51.100.0/24", countryISO: "US"},
	})
	geoDir := filepath.Join(dir, "geoip")
	if err := os.MkdirAll(geoDir, 0o750); err != nil {
		t.Fatalf("mkdir geoip: %v", err)
	}
	defaultPath := filepath.Join(geoDir, "country.mmdb")
	if err := os.WriteFile(defaultPath, mmdbBytes, 0o640); err != nil {
		t.Fatalf("write default mmdb: %v", err)
	}

	svc2 := New(dir, "")
	defer func() { _ = svc2.Close() }()
	if !svc2.Loaded() {
		t.Fatal("expected auto-load from {dataDir}/geoip/country.mmdb")
	}
	loaded, path, sizeBytes, buildEpoch, dbType = svc2.Status()
	if !loaded || path != defaultPath || sizeBytes != int64(len(mmdbBytes)) || buildEpoch != 1735000000 || dbType != "GeoLite2-Country" {
		t.Fatalf("unexpected Status(): loaded=%v path=%q size=%d epoch=%d type=%q", loaded, path, sizeBytes, buildEpoch, dbType)
	}

	// Verify explicit envPath takes precedence over default path.
	envBytes := buildTestMMDB(t, 6, "DBIP-Country-Lite", 1736000000, []testMMDBEntry{
		{prefix: "198.51.100.0/24", countryISO: "CA"},
	})
	envPath := filepath.Join(dir, "custom.mmdb")
	if err := os.WriteFile(envPath, envBytes, 0o640); err != nil {
		t.Fatalf("write env mmdb: %v", err)
	}

	svc3 := New(dir, envPath)
	defer func() { _ = svc3.Close() }()
	code, src, ok := svc3.LookupIP("198.51.100.42")
	if !ok || code != "CA" || src != SourceMMDB {
		t.Fatalf("LookupIP with envPath = (%q, %q, %v), want (CA, mmdb, true)", code, src, ok)
	}

	// Missing envPath should start unloaded gracefully rather than panicking.
	svc4 := New(dir, filepath.Join(dir, "does-not-exist.mmdb"))
	defer func() { _ = svc4.Close() }()
	if svc4.Loaded() {
		t.Fatal("expected unloaded service when explicit envPath does not exist")
	}
}

func TestLookupIPAndPrivateBypass(t *testing.T) {
	dir := t.TempDir()
	mmdbBytes := buildTestMMDB(t, 6, "GeoLite2-Country", 1735000000, []testMMDBEntry{
		{prefix: "198.51.100.0/24", countryISO: "us"},
		{prefix: "203.0.113.0/24", registeredISO: "jp"},
		{prefix: "2001:db8:cafe::/48", countryISO: "DE"},
	})
	mmdbPath := filepath.Join(dir, "country.mmdb")
	if err := os.WriteFile(mmdbPath, mmdbBytes, 0o640); err != nil {
		t.Fatalf("write mmdb: %v", err)
	}

	svc := New(dir, mmdbPath)
	defer func() { _ = svc.Close() }()

	privateIPs := []string{
		"127.0.0.1",
		"127.0.0.1:8080",
		"::1",
		"[::1]:8080",
		"::ffff:127.0.0.1",
		"10.0.0.1",
		"172.16.12.34",
		"192.168.1.50:44321",
		"169.254.169.254",
		"100.64.0.5",
		"fe80::1",
		"fe80::1%eth0",
		"fc00::1234",
		"fd12:3456::1",
		"0.0.0.0",
		"::",
	}
	for _, ip := range privateIPs {
		if !IsPrivateIP(ip) {
			t.Errorf("IsPrivateIP(%q) = false, want true", ip)
		}
		code, src, ok := svc.LookupIP(ip)
		if ok || code != "" || src != SourcePrivate {
			t.Errorf("LookupIP(%q) = (%q, %q, %v), want ('', 'private', false)", ip, code, src, ok)
		}
	}

	for _, bad := range []string{"", "   ", "not-an-ip", "999.999.999.999"} {
		code, src, ok := svc.LookupIP(bad)
		if ok || code != "" || src != "" {
			t.Errorf("LookupIP(%q) = (%q, %q, %v), want ('', '', false)", bad, code, src, ok)
		}
	}

	publicCases := []struct {
		ip       string
		wantCode string
		wantOK   bool
	}{
		{"198.51.100.10", "US", true},
		{"198.51.100.10:54321", "US", true},
		{"::ffff:198.51.100.10", "US", true},
		{"203.0.113.5", "JP", true},
		{"2001:db8:cafe::1", "DE", true},
		{"[2001:db8:cafe::1]:443", "DE", true},
		{"192.0.2.1", "", false},
	}
	for _, tc := range publicCases {
		code, src, ok := svc.LookupIP(tc.ip)
		wantSrc := ""
		if tc.wantOK {
			wantSrc = SourceMMDB
		}
		if ok != tc.wantOK || code != tc.wantCode || src != wantSrc {
			t.Errorf("LookupIP(%q) = (%q, %q, %v), want (%q, %q, %v)", tc.ip, code, src, ok, tc.wantCode, wantSrc, tc.wantOK)
		}
	}
}

func TestResolveRequestCountryHeaderTrustGating(t *testing.T) {
	dir := t.TempDir()
	mmdbBytes := buildTestMMDB(t, 6, "GeoLite2-Country", 1735000000, []testMMDBEntry{
		{prefix: "198.51.100.0/24", countryISO: "US"},
	})
	mmdbPath := filepath.Join(dir, "country.mmdb")
	if err := os.WriteFile(mmdbPath, mmdbBytes, 0o640); err != nil {
		t.Fatalf("write mmdb: %v", err)
	}

	svc := New(dir, mmdbPath)
	defer func() { _ = svc.Close() }()

	// 1. Local .mmdb always takes priority over proxy headers.
	hdrs := http.Header{}
	hdrs.Set(HeaderGeoCountry, "FR")
	code, src := svc.ResolveRequestCountry("198.51.100.25", hdrs, true, true)
	if code != "US" || src != SourceMMDB {
		t.Fatalf("mmdb priority failed: got (%q, %q), want (US, mmdb)", code, src)
	}

	// 2. Private/loopback IP MUST remain ("", "private") even with trusted headers.
	code, src = svc.ResolveRequestCountry("127.0.0.1", hdrs, true, true)
	if code != "" || src != SourcePrivate {
		t.Fatalf("private IP bypassed by header: got (%q, %q), want ('', private)", code, src)
	}

	// 3. Unmapped public IP requires BOTH trustProxy AND trustGeoHeader.
	for _, tc := range []struct {
		trustProxy     bool
		trustGeoHeader bool
		wantCode       string
		wantSrc        string
	}{
		{false, false, "", ""},
		{true, false, "", ""},
		{false, true, "", ""},
		{true, true, "FR", SourceHeader},
	} {
		gotCode, gotSrc := svc.ResolveRequestCountry("192.0.2.55", hdrs, tc.trustProxy, tc.trustGeoHeader)
		if gotCode != tc.wantCode || gotSrc != tc.wantSrc {
			t.Errorf("ResolveRequestCountry(trustProxy=%v, trustGeoHeader=%v) = (%q, %q), want (%q, %q)",
				tc.trustProxy, tc.trustGeoHeader, gotCode, gotSrc, tc.wantCode, tc.wantSrc)
		}
	}

	// 4. Fallback to GeoIP-Country-Code when X-Geo-Country is missing or invalid.
	hdrs2 := http.Header{}
	hdrs2.Set(HeaderGeoCountry, "INVALID")
	hdrs2.Set(HeaderGeoIPCountryCode, "de")
	code, src = svc.ResolveRequestCountry("192.0.2.55", hdrs2, true, true)
	if code != "DE" || src != SourceHeader {
		t.Fatalf("fallback header failed: got (%q, %q), want (DE, header)", code, src)
	}

	// 5. Reject malformed header values (non ^[A-Za-z]{2}$).
	for _, bad := range []string{"", "U", "USA", "U1", "12", "U$", "US\r\n"} {
		h := http.Header{}
		h.Set(HeaderGeoCountry, bad)
		h.Set(HeaderGeoIPCountryCode, bad)
		code, src = svc.ResolveRequestCountry("192.0.2.55", h, true, true)
		if code != "" || src != "" {
			t.Errorf("malformed header %q should be rejected, got (%q, %q)", bad, code, src)
		}
	}

	// 6. Nil headers safe.
	code, src = svc.ResolveRequestCountry("192.0.2.55", nil, true, true)
	if code != "" || src != "" {
		t.Fatalf("nil headers got (%q, %q), want ('', '')", code, src)
	}
}

func TestShouldBlockAndShouldBlockResolved(t *testing.T) {
	svc := New(t.TempDir(), "")
	defer func() { _ = svc.Close() }()

	// Empty countryCode (private/loopback) is NEVER blocked in either mode.
	if svc.ShouldBlock("", "blocklist", []string{"US", "DE"}) {
		t.Fatal("empty countryCode must never be blocked in blocklist mode")
	}
	if svc.ShouldBlock("", "allowlist", []string{"US", "DE"}) {
		t.Fatal("empty countryCode must never be blocked in allowlist mode")
	}

	// Blocklist behavior.
	if !svc.ShouldBlock("us", "blocklist", []string{"US", "CA"}) {
		t.Fatal("expected US to be blocked by blocklist")
	}
	if svc.ShouldBlock("DE", "blocklist", []string{"US", "CA"}) {
		t.Fatal("expected DE to be allowed by blocklist")
	}
	if svc.ShouldBlock("US", "blocklist", nil) {
		t.Fatal("empty blocklist should not block")
	}

	// Allowlist behavior.
	if svc.ShouldBlock("US", "allowlist", []string{"US", "CA"}) {
		t.Fatal("expected US to be allowed by allowlist")
	}
	if !svc.ShouldBlock("DE", "allowlist", []string{"US", "CA"}) {
		t.Fatal("expected DE to be blocked by allowlist")
	}
	if svc.ShouldBlock("DE", "allowlist", nil) {
		t.Fatal("empty allowlist should not block")
	}

	// Unknown mode fails open.
	if svc.ShouldBlock("US", "unknown", []string{"US"}) {
		t.Fatal("unknown mode should fail open")
	}

	// ShouldBlockResolved: unloaded DB does not brick unknown public IPs;
	// loaded DB blocks unknown public IPs under allowlist while NEVER blocking private IPs.
	if svc.ShouldBlockResolved("", SourcePrivate, "allowlist", []string{"US"}) {
		t.Fatal("private IP must never be blocked in ShouldBlockResolved")
	}
	if svc.ShouldBlockResolved("", "", "allowlist", []string{"US"}) {
		t.Fatal("unloaded DB should not block unknown public IP")
	}

	mmdbBytes := buildTestMMDB(t, 4, "GeoLite2-Country", 1735000000, []testMMDBEntry{
		{prefix: "198.51.100.0/24", countryISO: "US"},
	})
	if err := svc.SaveAndLoadMMDB(bytes.NewReader(mmdbBytes), DefaultMaxUploadBytes); err != nil {
		t.Fatalf("SaveAndLoadMMDB: %v", err)
	}
	if svc.ShouldBlockResolved("", SourcePrivate, "allowlist", []string{"US"}) {
		t.Fatal("private IP must never be blocked even when DB is loaded")
	}
	if !svc.ShouldBlockResolved("", "", "allowlist", []string{"US"}) {
		t.Fatal("expected unknown public IP to be blocked under active allowlist with loaded DB")
	}
	if svc.ShouldBlockResolved("", "", "blocklist", []string{"US"}) {
		t.Fatal("unknown public IP should not be blocked under blocklist")
	}
}

func TestSaveAndLoadMMDBValidationAndHotSwap(t *testing.T) {
	dir := t.TempDir()
	svc := New(dir, "")
	defer func() { _ = svc.Close() }()

	// Reject nil, empty, corrupt, and oversized uploads.
	if err := svc.SaveAndLoadMMDB(nil, 1024); !errors.Is(err, ErrEmptyUpload) {
		t.Fatalf("nil upload err = %v, want ErrEmptyUpload", err)
	}
	if err := svc.SaveAndLoadMMDB(bytes.NewReader(nil), 1024); !errors.Is(err, ErrEmptyUpload) {
		t.Fatalf("empty upload err = %v, want ErrEmptyUpload", err)
	}
	if err := svc.SaveAndLoadMMDB(bytes.NewReader([]byte("not an mmdb file at all")), 1024); !errors.Is(err, ErrInvalidMMDB) {
		t.Fatalf("corrupt upload err = %v, want ErrInvalidMMDB", err)
	}
	if svc.Loaded() {
		t.Fatal("service should remain unloaded after rejected uploads")
	}

	// Upload valid DB v1.
	dbV1 := buildTestMMDB(t, 6, "GeoLite2-Country", 1700000001, []testMMDBEntry{
		{prefix: "198.51.100.0/24", countryISO: "US"},
	})
	// Oversized check against small maxBytes.
	if err := svc.SaveAndLoadMMDB(bytes.NewReader(dbV1), int64(len(dbV1)-1)); !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("oversized upload err = %v, want ErrFileTooLarge", err)
	}

	if err := svc.SaveAndLoadMMDB(bytes.NewReader(dbV1), DefaultMaxUploadBytes); err != nil {
		t.Fatalf("SaveAndLoadMMDB(v1) failed: %v", err)
	}
	code, src, ok := svc.LookupIP("198.51.100.7")
	if !ok || code != "US" || src != SourceMMDB {
		t.Fatalf("v1 lookup = (%q, %q, %v), want (US, mmdb, true)", code, src, ok)
	}

	// Corrupt upload after v1 is live MUST fail and keep v1 serving!
	if err := svc.SaveAndLoadMMDB(bytes.NewReader([]byte("corrupt garbage payload")), DefaultMaxUploadBytes); !errors.Is(err, ErrInvalidMMDB) {
		t.Fatalf("corrupt overwrite err = %v, want ErrInvalidMMDB", err)
	}
	code, src, ok = svc.LookupIP("198.51.100.7")
	if !ok || code != "US" || src != SourceMMDB {
		t.Fatalf("v1 must remain active after failed upload, got (%q, %q, %v)", code, src, ok)
	}

	// Hot-swap to DB v2.
	dbV2 := buildTestMMDB(t, 6, "DBIP-Country-Lite", 1700000099, []testMMDBEntry{
		{prefix: "198.51.100.0/24", countryISO: "DE"},
	})
	if err := svc.SaveAndLoadMMDB(bytes.NewReader(dbV2), DefaultMaxUploadBytes); err != nil {
		t.Fatalf("SaveAndLoadMMDB(v2) failed: %v", err)
	}

	code, src, ok = svc.LookupIP("198.51.100.7")
	if !ok || code != "DE" || src != SourceMMDB {
		t.Fatalf("v2 lookup = (%q, %q, %v), want (DE, mmdb, true)", code, src, ok)
	}
	loaded, path, sizeBytes, buildEpoch, dbType := svc.Status()
	expectedPath := filepath.Join(dir, "geoip", "country.mmdb")
	if !loaded || path != expectedPath || sizeBytes != int64(len(dbV2)) || buildEpoch != 1700000099 || dbType != "DBIP-Country-Lite" {
		t.Fatalf("unexpected v2 Status(): loaded=%v path=%q size=%d epoch=%d type=%q", loaded, path, sizeBytes, buildEpoch, dbType)
	}

	// Verify no leftover temp files exist in {dataDir}/geoip.
	entries, err := os.ReadDir(filepath.Join(dir, "geoip"))
	if err != nil {
		t.Fatalf("readdir geoip: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "country.mmdb" {
		t.Fatalf("unexpected files in geoip dir: %v", entries)
	}

	// Close clears reader cleanly and is idempotent.
	if err := svc.Close(); err != nil {
		t.Fatalf("Close() failed: %v", err)
	}
	if err := svc.Close(); err != nil {
		t.Fatalf("second Close() failed: %v", err)
	}
	if svc.Loaded() {
		t.Fatal("expected Loaded() == false after Close()")
	}
}

func TestConcurrentLookupAndHotSwapRace(t *testing.T) {
	dir := t.TempDir()
	svc := New(dir, "")
	defer func() { _ = svc.Close() }()

	dbUS := buildTestMMDB(t, 6, "GeoLite2-Country", 1700000010, []testMMDBEntry{
		{prefix: "198.51.100.0/24", countryISO: "US"},
	})
	dbDE := buildTestMMDB(t, 6, "GeoLite2-Country", 1700000020, []testMMDBEntry{
		{prefix: "198.51.100.0/24", countryISO: "DE"},
	})

	if err := svc.SaveAndLoadMMDB(bytes.NewReader(dbUS), DefaultMaxUploadBytes); err != nil {
		t.Fatalf("initial SaveAndLoadMMDB failed: %v", err)
	}

	var wg sync.WaitGroup
	stop := make(chan struct{})

	// 12 concurrent lookup/status readers.
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			hdr := http.Header{}
			hdr.Set(HeaderGeoCountry, "GB")
			for {
				select {
				case <-stop:
					return
				default:
					code, src, ok := svc.LookupIP("198.51.100.99")
					if !ok || src != SourceMMDB || (code != "US" && code != "DE") {
						t.Errorf("unexpected concurrent lookup result: (%q, %q, %v)", code, src, ok)
						return
					}
					_, _, _, _, _ = svc.Status()
					rCode, rSrc := svc.ResolveRequestCountry("127.0.0.1", hdr, true, true)
					if rCode != "" || rSrc != SourcePrivate {
						t.Errorf("unexpected concurrent private lookup: (%q, %q)", rCode, rSrc)
						return
					}
				}
			}
		}()
	}

	// 3 concurrent hot-swap writers (mixing valid swaps and rejected corrupt payloads).
	var writerWG sync.WaitGroup
	for w := 0; w < 3; w++ {
		writerWG.Add(1)
		go func(id int) {
			defer writerWG.Done()
			for iter := 0; iter < 10; iter++ {
				switch (id + iter) % 3 {
				case 0:
					if err := svc.SaveAndLoadMMDB(bytes.NewReader(dbUS), DefaultMaxUploadBytes); err != nil {
						t.Errorf("concurrent SaveAndLoadMMDB(US) error: %v", err)
					}
				case 1:
					if err := svc.SaveAndLoadMMDB(bytes.NewReader(dbDE), DefaultMaxUploadBytes); err != nil {
						t.Errorf("concurrent SaveAndLoadMMDB(DE) error: %v", err)
					}
				case 2:
					err := svc.SaveAndLoadMMDB(bytes.NewReader([]byte("bad-mmdb")), DefaultMaxUploadBytes)
					if !errors.Is(err, ErrInvalidMMDB) {
						t.Errorf("expected ErrInvalidMMDB for bad upload, got %v", err)
					}
				}
			}
		}(w)
	}

	writerWG.Wait()
	close(stop)
	wg.Wait()
}
