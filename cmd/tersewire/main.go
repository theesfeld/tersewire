package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/theesfeld/tersewire/internal/app"
	"github.com/theesfeld/tersewire/internal/config"
	"github.com/theesfeld/tersewire/internal/gateway"
	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/seed"
	"github.com/theesfeld/tersewire/internal/selfhost"
)

func main() {
	if err := run(); err != nil {
		log.Fatalf("tersewire: %v", err)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	var (
		activeHandler atomic.Pointer[http.Handler]
		appMu         sync.Mutex
		liveApp       *app.App
	)

	setLiveApp := func(a *app.App) {
		appMu.Lock()
		liveApp = a
		appMu.Unlock()
	}

	closeApp := func() error {
		appMu.Lock()
		a := liveApp
		liveApp = nil
		appMu.Unlock()
		if a == nil {
			return nil
		}
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer closeCancel()
		return a.Close(closeCtx)
	}

	// Decide whether to boot directly into full application mode or start in zero-DB Pre-Boot Bootstrap Mode.
	hasEnvDB := strings.TrimSpace(cfg.DatabaseURL) != ""
	hasBootstrapFile := selfhost.BootstrapConfigExists(cfg.DataDir)
	hasExistingEmbeddedPG := fileExists(filepath.Join(cfg.PostgresDir(), "PG_VERSION"))

	bootstrapMode := !hasEnvDB && !hasBootstrapFile && !hasExistingEmbeddedPG

	var (
		autoTLS        = cfg.AutoTLS
		publicDomain   = cfg.PublicDomain
		bootstrapToken string
		bootstrapPath  string
	)

	if bootstrapMode {
		token, tokenPath, tokErr := selfhost.EnsureSetupToken(cfg.DataDir, cfg.SetupToken)
		if tokErr != nil {
			return fmt.Errorf("prepare bootstrap setup token: %w", tokErr)
		}
		bootstrapToken = token
		bootstrapPath = tokenPath

		bootHandler := gateway.NewBootstrapHandler(gateway.BootstrapOptions{
			Config:     cfg,
			SetupToken: token,
			OnComplete: func(ctx context.Context, bootCfg model.BootstrapConfig, req model.SetupCompleteRequest, seedDemo bool) (*gateway.BootstrapCompleteResult, error) {
				return completeBootstrapSetup(ctx, cfg, bootCfg, req, seedDemo, func(application *app.App) {
					liveHandler := buildGatewayHandler(application)
					setLiveApp(application)
					activeHandler.Store(&liveHandler)
				})
			},
		})
		activeHandler.Store(&bootHandler)
	} else {
		if hasBootstrapFile {
			bootCfg, loadErr := selfhost.LoadBootstrapConfig(cfg.DataDir)
			if loadErr != nil {
				return fmt.Errorf("load bootstrap config: %w", loadErr)
			}
			if !hasEnvDB && bootCfg.DBMode == "external" {
				cfg.DatabaseURL = bootCfg.DatabaseURL
			}
			if strings.TrimSpace(cfg.RedisURL) == "" && bootCfg.CacheMode == "external" {
				cfg.RedisURL = bootCfg.RedisURL
			}
		}

		initCtx, initCancel := context.WithTimeout(context.Background(), 45*time.Second)
		application, appErr := app.New(initCtx, cfg)
		initCancel()
		if appErr != nil {
			return appErr
		}
		setLiveApp(application)

		handler := buildGatewayHandler(application)
		activeHandler.Store(&handler)

		if application.Instance != nil {
			st := application.Instance.Settings()
			if !autoTLS && st.AutoTLS && st.PublicDomain != "" {
				autoTLS = true
			}
			if publicDomain == "" && st.PublicDomain != "" {
				publicDomain = st.PublicDomain
			}
		}
	}

	rootHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hPtr := activeHandler.Load()
		if hPtr == nil || *hPtr == nil {
			http.Error(w, "Tersewire initializing", http.StatusServiceUnavailable)
			return
		}
		(*hPtr).ServeHTTP(w, r)
	})

	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	baseCtx, cancelBase := context.WithCancel(sigCtx)
	defer cancelBase()

	baseContextFn := func(net.Listener) context.Context {
		return baseCtx
	}

	var (
		servers []*http.Server
		errCh   = make(chan error, 2)
	)

	if autoTLS && publicDomain != "" {
		mgr, tlsCfg, tlsErr := selfhost.AutoTLSConfig(publicDomain, cfg.CertsDir())
		if tlsErr != nil {
			_ = closeApp()
			return fmt.Errorf("configure auto-tls: %w", tlsErr)
		}

		httpLn, listenErr := net.Listen("tcp", ":80")
		if listenErr != nil {
			_ = closeApp()
			return fmt.Errorf("listen :80 for ACME/redirect: %w", listenErr)
		}
		httpsLn, listenErr := net.Listen("tcp", ":443")
		if listenErr != nil {
			_ = httpLn.Close()
			_ = closeApp()
			return fmt.Errorf("listen :443 for HTTPS: %w", listenErr)
		}

		httpSrv := &http.Server{
			Addr:              ":80",
			Handler:           mgr.HTTPHandler(nil),
			BaseContext:       baseContextFn,
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       60 * time.Second,
		}
		httpsSrv := &http.Server{
			Addr:              ":443",
			Handler:           rootHandler,
			TLSConfig:         tlsCfg,
			BaseContext:       baseContextFn,
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       120 * time.Second,
			WriteTimeout:      0, // Disabled so long-lived SSE streams (/api/v1/stream) never time out.
		}
		servers = append(servers, httpsSrv, httpSrv)

		if bootstrapMode {
			log.Printf(
				"Tersewire listening on https://%s (:443 + :80 ACME) | mode=pre_boot_bootstrap | local_postgres=%v",
				publicDomain,
				selfhost.LocalPostgresAvailable(cfg.DataDir),
			)
			logSetupBanner(bootstrapToken, bootstrapPath, cfg, true, publicDomain, true)
		} else {
			maxChars := cfg.PostMaxChars
			if liveApp != nil && liveApp.Instance != nil {
				maxChars = liveApp.Instance.MaxPostChars()
			}
			log.Printf(
				"Tersewire listening on https://%s (:443 + :80 ACME) | db=%s | cache=%s | max_post_chars=%d | feed_order=reverse_chronological",
				publicDomain,
				liveApp.DBMode,
				liveApp.CacheMode,
				maxChars,
			)
			if liveApp != nil && liveApp.Instance != nil && !liveApp.Instance.IsSetupCompleted() {
				logSetupBanner(liveApp.Instance.SetupToken(), liveApp.Instance.SetupTokenPath(), cfg, true, publicDomain, false)
			}
		}

		go func() {
			if serveErr := httpSrv.Serve(httpLn); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
				errCh <- fmt.Errorf("http :80 server: %w", serveErr)
			}
		}()
		go func() {
			tlsLn := tls.NewListener(httpsLn, tlsCfg)
			if serveErr := httpsSrv.Serve(tlsLn); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
				errCh <- fmt.Errorf("https :443 server: %w", serveErr)
			}
		}()
	} else {
		if autoTLS && publicDomain == "" {
			log.Printf("AUTO_TLS is enabled without PUBLIC_DOMAIN; falling back to plain HTTP on %s", cfg.Addr())
		}

		srv := &http.Server{
			Addr:              cfg.Addr(),
			Handler:           rootHandler,
			BaseContext:       baseContextFn,
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       120 * time.Second,
			WriteTimeout:      0, // Disabled so long-lived SSE streams (/api/v1/stream) never time out.
		}

		ln, listenErr := net.Listen("tcp", cfg.Addr())
		if listenErr != nil {
			_ = closeApp()
			return listenErr
		}
		servers = append(servers, srv)

		if bootstrapMode {
			log.Printf(
				"Tersewire listening on %s | mode=pre_boot_bootstrap | local_postgres=%v",
				cfg.Addr(),
				selfhost.LocalPostgresAvailable(cfg.DataDir),
			)
			logSetupBanner(bootstrapToken, bootstrapPath, cfg, false, publicDomain, true)
		} else {
			maxChars := cfg.PostMaxChars
			if liveApp != nil && liveApp.Instance != nil {
				maxChars = liveApp.Instance.MaxPostChars()
			}
			log.Printf(
				"Tersewire listening on %s | db=%s | cache=%s | max_post_chars=%d | feed_order=reverse_chronological",
				cfg.Addr(),
				liveApp.DBMode,
				liveApp.CacheMode,
				maxChars,
			)
			if liveApp != nil && liveApp.Instance != nil && !liveApp.Instance.IsSetupCompleted() {
				logSetupBanner(liveApp.Instance.SetupToken(), liveApp.Instance.SetupTokenPath(), cfg, false, publicDomain, false)
			}
		}

		go func() {
			if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
				errCh <- serveErr
			}
		}()
	}

	var runErr error
	select {
	case <-sigCtx.Done():
		log.Printf("Tersewire shutting down gracefully...")
	case serveErr := <-errCh:
		if serveErr != nil {
			runErr = serveErr
		}
	}

	// Immediately cancel all active request contexts (including open SSE streams) before Shutdown.
	cancelBase()

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	for _, srv := range servers {
		if err := srv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("HTTP server (%s) shutdown forced close: %v", srv.Addr, err)
			_ = srv.Close()
		}
	}
	shutdownCancel()

	if err := closeApp(); err != nil && runErr == nil {
		runErr = err
	}

	return runErr
}

func completeBootstrapSetup(
	ctx context.Context,
	baseCfg *config.Config,
	bootCfg model.BootstrapConfig,
	req model.SetupCompleteRequest,
	seedDemo bool,
	onReady func(application *app.App),
) (*gateway.BootstrapCompleteResult, error) {
	nextCfg := *baseCfg
	if bootCfg.DBMode == "external" {
		nextCfg.DatabaseURL = bootCfg.DatabaseURL
	} else {
		nextCfg.DatabaseURL = ""
	}
	if bootCfg.CacheMode == "external" {
		nextCfg.RedisURL = bootCfg.RedisURL
	} else {
		nextCfg.RedisURL = ""
	}

	bootCtx, bootCancel := context.WithTimeout(ctx, 45*time.Second)
	application, appErr := app.New(bootCtx, &nextCfg)
	bootCancel()
	if appErr != nil {
		return nil, model.NewAppError(http.StatusUnprocessableEntity, model.ErrCodeValidationError, "Failed to initialize storage: "+appErr.Error())
	}

	abortApp := func() {
		cCtx, cCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cCancel()
		_ = application.Close(cCtx)
	}

	if application.Instance.IsSetupCompleted() {
		abortApp()
		return nil, model.ErrSetupCompleted()
	}

	patch := gateway.BuildSetupSettingsPatch(req)
	if _, saveErr := application.Instance.SaveSettings(ctx, patch); saveErr != nil {
		abortApp()
		return nil, saveErr
	}

	adminUser, userToken, regErr := application.Gizmoduck.Register(
		ctx,
		req.Handle,
		req.Email,
		req.Password,
		req.DisplayName,
	)
	if regErr != nil {
		abortApp()
		return nil, regErr
	}

	if roleErr := application.Gizmoduck.SetUserRole(ctx, adminUser.ID, model.RoleSuperadmin); roleErr != nil {
		abortApp()
		return nil, roleErr
	}
	adminUser.Role = model.RoleSuperadmin

	if _, compErr := application.Instance.CompleteSetup(ctx, patch); compErr != nil {
		abortApp()
		return nil, compErr
	}

	if saveBootErr := selfhost.SaveBootstrapConfig(baseCfg.DataDir, bootCfg); saveBootErr != nil {
		abortApp()
		return nil, fmt.Errorf("persist bootstrap config: %w", saveBootErr)
	}

	var seeded *seed.Summary
	if seedDemo {
		summary, seedErr := seed.Run(ctx, application.SeedDeps(), false)
		if seedErr != nil {
			log.Printf("bootstrap setup: demo seed warning: %v", seedErr)
		} else {
			seeded = summary
		}
	}

	if onReady != nil {
		onReady(application)
	}

	log.Printf(
		"Tersewire setup completed — hot-swapped to live mode | db=%s | cache=%s | max_post_chars=%d",
		application.DBMode,
		application.CacheMode,
		application.Instance.MaxPostChars(),
	)

	return &gateway.BootstrapCompleteResult{
		User:   adminUser,
		Token:  userToken,
		Config: application.Instance.ServerConfig(nextCfg.BasePath),
		Seeded: seeded,
	}, nil
}

func buildGatewayHandler(application *app.App) http.Handler {
	return gateway.New(gateway.Services{
		Config:   application.Config,
		DB:       application.DB,
		Redis:    application.Redis,
		Instance: application.Instance,
		SeedFunc: func(ctx context.Context) (*seed.Summary, error) {
			return seed.Run(ctx, application.SeedDeps(), false)
		},
		Gizmoduck:     application.Gizmoduck,
		Flock:         application.Flock,
		Media:         application.Media,
		Notifications: application.Notifications,
		Tweetypie:     application.Tweetypie,
		Engagement:    application.Engagement,
		Timeline:      application.Timeline,
		Earlybird:     application.Earlybird,
		GeoIP:         application.GeoIP,
		Power:         application.Power,
		DM:            application.DM,
		RSS:           application.RSS,
	})
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func logSetupBanner(token, tokenPath string, cfg *config.Config, autoTLS bool, publicDomain string, bootstrapMode bool) {
	baseURL := strings.TrimRight(cfg.PublicURL, "/")
	if baseURL == "" {
		if autoTLS && publicDomain != "" {
			baseURL = "https://" + publicDomain
		} else {
			baseURL = fmt.Sprintf("http://localhost:%d", cfg.Port)
		}
	}
	if cfg.BasePath != "" && !strings.HasSuffix(baseURL, cfg.BasePath) {
		baseURL += cfg.BasePath
	}

	setupURL := fmt.Sprintf("%s/setup?token=%s", baseURL, token)

	title := "Tersewire First-Run Setup Required"
	if bootstrapMode {
		title = "Tersewire Pre-Boot Setup Required (Zero-DB Bootstrap Mode)"
	}

	lines := []string{
		title,
		"",
		"Open:        " + setupURL,
		"Setup Token: " + token,
	}
	if tokenPath != "" {
		lines = append(lines, "Token File:  "+tokenPath)
	}

	width := 0
	for _, line := range lines {
		if len(line) > width {
			width = len(line)
		}
	}
	border := strings.Repeat("=", width+4)

	var b strings.Builder
	b.WriteByte('\n')
	b.WriteString(border)
	b.WriteByte('\n')
	for _, line := range lines {
		fmt.Fprintf(&b, "| %-*s |\n", width, line)
	}
	b.WriteString(border)
	log.Print(b.String())
}
