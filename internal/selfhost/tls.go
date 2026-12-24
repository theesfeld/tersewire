package selfhost

import (
	"crypto/tls"
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/crypto/acme/autocert"
)

// AutoTLSConfig configures automatic ACME TLS certificate provisioning and renewal
// for a single explicitly whitelisted domain, caching certificates locally in certsDir.
func AutoTLSConfig(domain, certsDir string) (*autocert.Manager, *tls.Config, error) {
	cleanDomain := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(domain)), ".")
	if cleanDomain == "" {
		return nil, nil, errors.New("auto-TLS requires a non-empty public domain")
	}
	if strings.ContainsAny(cleanDomain, " \t\r\n/:@?*#\\") || !strings.Contains(cleanDomain, ".") {
		return nil, nil, fmt.Errorf("invalid auto-TLS domain %q: must be a bare public hostname", domain)
	}

	cleanCertsDir := strings.TrimSpace(certsDir)
	if cleanCertsDir == "" {
		return nil, nil, errors.New("auto-TLS requires a non-empty certificate cache directory")
	}
	if err := os.MkdirAll(cleanCertsDir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("create certificate cache directory %q: %w", cleanCertsDir, err)
	}
	if err := os.Chmod(cleanCertsDir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("set permissions on certificate cache directory %q: %w", cleanCertsDir, err)
	}

	mgr := &autocert.Manager{
		Prompt:     autocert.AcceptTOS,
		HostPolicy: autocert.HostWhitelist(cleanDomain),
		Cache:      autocert.DirCache(cleanCertsDir),
	}

	tlsCfg := mgr.TLSConfig()
	tlsCfg.MinVersion = tls.VersionTLS12

	return mgr, tlsCfg, nil
}
