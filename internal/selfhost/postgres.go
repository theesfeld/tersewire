package selfhost

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// PostgresBinaries holds resolved paths to local PostgreSQL cluster executables.
type PostgresBinaries struct {
	BinDir   string
	InitDB   string
	PgCtl    string
	Postgres string
}

// ManagedPostgres supervises a private, self-contained local PostgreSQL cluster
// inside {dataDir}/postgres bound strictly to 127.0.0.1 on an ephemeral TCP port.
type ManagedPostgres struct {
	pgCtl     string
	pgDir     string
	logFile   string
	port      int
	closeOnce sync.Once
	closeErr  error
}

// FindPostgresBinaries locates local initdb, pg_ctl, and postgres executables.
// Search order:
//  1. PATH
//  2. {dataDir}/pg-bin
//  3. /usr/lib/postgresql/*/bin (newest version first)
//  4. /usr/pgsql-*/bin (newest version first)
//  5. /usr/local/pgsql/bin
//  6. /opt/homebrew/opt/postgresql*/bin (newest version first)
//  7. /usr/local/opt/postgresql*/bin (newest version first)
func FindPostgresBinaries(dataDir string) (PostgresBinaries, error) {
	if bins, ok := findPostgresInPath(); ok {
		return bins, nil
	}

	candidates := defaultPostgresSearchDirs(dataDir)
	return findPostgresBinariesInDirs(candidates)
}

func findPostgresInPath() (PostgresBinaries, bool) {
	initdb, err1 := exec.LookPath("initdb")
	pgCtl, err2 := exec.LookPath("pg_ctl")
	postgres, err3 := exec.LookPath("postgres")
	if err1 != nil || err2 != nil || err3 != nil {
		return PostgresBinaries{}, false
	}
	return PostgresBinaries{
		BinDir:   filepath.Dir(postgres),
		InitDB:   initdb,
		PgCtl:    pgCtl,
		Postgres: postgres,
	}, true
}

func defaultPostgresSearchDirs(dataDir string) []string {
	var dirs []string
	if strings.TrimSpace(dataDir) != "" {
		dirs = append(dirs, filepath.Join(filepath.Clean(dataDir), "pg-bin"))
	}

	globPatterns := []string{
		"/usr/lib/postgresql/*/bin",
		"/usr/pgsql-*/bin",
	}
	for _, pattern := range globPatterns {
		dirs = append(dirs, sortedGlobDirsDesc(pattern)...)
	}

	dirs = append(dirs, "/usr/local/pgsql/bin")

	brewPatterns := []string{
		"/opt/homebrew/opt/postgresql*/bin",
		"/usr/local/opt/postgresql*/bin",
	}
	for _, pattern := range brewPatterns {
		dirs = append(dirs, sortedGlobDirsDesc(pattern)...)
	}

	return dirs
}

func sortedGlobDirsDesc(pattern string) []string {
	matches, err := filepath.Glob(pattern)
	if err != nil || len(matches) == 0 {
		return nil
	}
	sortDirsByVersionDesc(matches)
	return matches
}

func sortDirsByVersionDesc(dirs []string) {
	sort.Slice(dirs, func(i, j int) bool {
		vi := extractVersionSegments(dirs[i])
		vj := extractVersionSegments(dirs[j])
		cmp := compareVersionSegments(vi, vj)
		if cmp != 0 {
			return cmp > 0
		}
		return dirs[i] > dirs[j]
	})
}

func extractVersionSegments(dir string) []int {
	// For ".../16/bin" or ".../pgsql-17/bin" or ".../postgresql@16/bin",
	// inspect the parent of "bin" (or the basename itself if not ending in "bin").
	target := filepath.Base(dir)
	if target == "bin" {
		target = filepath.Base(filepath.Dir(dir))
	}

	var nums []int
	var cur strings.Builder
	flush := func() {
		if cur.Len() == 0 {
			return
		}
		if n, err := strconv.Atoi(cur.String()); err == nil {
			nums = append(nums, n)
		}
		cur.Reset()
	}
	for _, r := range target {
		if r >= '0' && r <= '9' {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return nums
}

func compareVersionSegments(a, b []int) int {
	maxLen := len(a)
	if len(b) > maxLen {
		maxLen = len(b)
	}
	for i := 0; i < maxLen; i++ {
		var va, vb int
		if i < len(a) {
			va = a[i]
		}
		if i < len(b) {
			vb = b[i]
		}
		if va != vb {
			if va > vb {
				return 1
			}
			return -1
		}
	}
	return 0
}

func findPostgresBinariesInDirs(dirs []string) (PostgresBinaries, error) {
	for _, dir := range dirs {
		initdb := filepath.Join(dir, "initdb")
		pgCtl := filepath.Join(dir, "pg_ctl")
		postgres := filepath.Join(dir, "postgres")
		if isExecutableFile(initdb) && isExecutableFile(pgCtl) && isExecutableFile(postgres) {
			return PostgresBinaries{
				BinDir:   dir,
				InitDB:   initdb,
				PgCtl:    pgCtl,
				Postgres: postgres,
			}, nil
		}
	}

	return PostgresBinaries{}, errors.New(
		"local PostgreSQL binaries (initdb, pg_ctl, postgres) were not found in PATH or standard system directories; " +
			"run ./install.sh to install them automatically, run \"docker compose up -d\" for a self-contained container stack, " +
			"or set DATABASE_URL to connect to an existing PostgreSQL server",
	)
}

func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	return info.Mode()&0o111 != 0
}

// StartPostgres initializes (on first run) and starts a private, isolated PostgreSQL
// cluster inside {dataDir}/postgres listening strictly on 127.0.0.1 on a free TCP port.
func StartPostgres(ctx context.Context, dataDir string) (*ManagedPostgres, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("start embedded postgres: %w", err)
	}

	if strings.TrimSpace(dataDir) == "" {
		dataDir = "./data"
	}
	absDataDir, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, fmt.Errorf("resolve data directory %q: %w", dataDir, err)
	}

	bins, err := FindPostgresBinaries(absDataDir)
	if err != nil {
		return nil, err
	}

	if err := os.MkdirAll(absDataDir, 0o750); err != nil {
		return nil, fmt.Errorf("create data directory %q: %w", absDataDir, err)
	}

	pgDir := filepath.Join(absDataDir, "postgres")
	if err := os.MkdirAll(pgDir, 0o700); err != nil {
		return nil, fmt.Errorf("create postgres cluster directory %q: %w", pgDir, err)
	}
	if err := os.Chmod(pgDir, 0o700); err != nil {
		return nil, fmt.Errorf("set permissions on postgres cluster directory %q: %w", pgDir, err)
	}

	pgVersionPath := filepath.Join(pgDir, "PG_VERSION")
	if _, statErr := os.Stat(pgVersionPath); errors.Is(statErr, os.ErrNotExist) {
		initCmd := exec.CommandContext(ctx, bins.InitDB,
			"-D", pgDir,
			"-U", "tersewire",
			"--auth=trust",
			"-E", "UTF8",
			"--no-instructions",
		)
		initCmd.Stdin = nil
		if out, initErr := initCmd.CombinedOutput(); initErr != nil {
			return nil, fmt.Errorf("initialize private postgres cluster (%s): %w: %s", pgDir, initErr, strings.TrimSpace(string(out)))
		}
	} else if statErr != nil {
		return nil, fmt.Errorf("inspect postgres cluster directory %q: %w", pgDir, statErr)
	}

	port, err := pickFreePort()
	if err != nil {
		return nil, fmt.Errorf("allocate localhost port for private postgres: %w", err)
	}

	logFile := filepath.Join(absDataDir, "postgres.log")
	pgOpts := fmt.Sprintf(
		"-h 127.0.0.1 -p %d -k %s -c max_connections=200 -c shared_buffers=128MB",
		port,
		quotePgOpt(pgDir),
	)

	startCmd := exec.CommandContext(ctx, bins.PgCtl,
		"-D", pgDir,
		"-l", logFile,
		"-w",
		"-o", pgOpts,
		"start",
	)
	startCmd.Stdin = nil
	if out, startErr := startCmd.CombinedOutput(); startErr != nil {
		return nil, fmt.Errorf("start private postgres cluster (log: %s): %w: %s", logFile, startErr, strings.TrimSpace(string(out)))
	}

	if err := ensureTersewireDatabase(ctx, port); err != nil {
		_ = stopPostgresCluster(bins.PgCtl, pgDir)
		return nil, fmt.Errorf("ensure tersewire database: %w", err)
	}

	return &ManagedPostgres{
		pgCtl:   bins.PgCtl,
		pgDir:   pgDir,
		logFile: logFile,
		port:    port,
	}, nil
}

// DSN returns the PostgreSQL connection string for the private tersewire database.
func (m *ManagedPostgres) DSN() string {
	if m == nil {
		return ""
	}
	return fmt.Sprintf("postgres://tersewire@127.0.0.1:%d/tersewire?sslmode=disable", m.port)
}

// Port returns the localhost TCP port bound by the private PostgreSQL instance.
func (m *ManagedPostgres) Port() int {
	if m == nil {
		return 0
	}
	return m.port
}

// DataDir returns the absolute path to the private PostgreSQL data directory.
func (m *ManagedPostgres) DataDir() string {
	if m == nil {
		return ""
	}
	return m.pgDir
}

// LogFile returns the path to the PostgreSQL server log file.
func (m *ManagedPostgres) LogFile() string {
	if m == nil {
		return ""
	}
	return m.logFile
}

// Close gracefully shuts down the private PostgreSQL cluster using fast mode.
func (m *ManagedPostgres) Close() error {
	if m == nil {
		return nil
	}
	m.closeOnce.Do(func() {
		m.closeErr = stopPostgresCluster(m.pgCtl, m.pgDir)
	})
	return m.closeErr
}

func stopPostgresCluster(pgCtl, pgDir string) error {
	if pgCtl == "" || pgDir == "" {
		return nil
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cmd := exec.CommandContext(stopCtx, pgCtl, "-D", pgDir, "-m", "fast", "-w", "stop")
	cmd.Stdin = nil
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("stop private postgres cluster: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func ensureTersewireDatabase(ctx context.Context, port int) error {
	adminDSN := fmt.Sprintf("postgres://tersewire@127.0.0.1:%d/postgres?sslmode=disable", port)

	var conn *pgx.Conn
	var lastErr error
	deadline := time.Now().Add(5 * time.Second)
	for {
		conn, lastErr = pgx.Connect(ctx, adminDSN)
		if lastErr == nil {
			break
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			return fmt.Errorf("connect to private postgres admin database: %w", lastErr)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("connect to private postgres admin database: %w", ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = conn.Close(closeCtx)
	}()

	var exists bool
	if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = 'tersewire')`).Scan(&exists); err != nil {
		return fmt.Errorf("check tersewire database existence: %w", err)
	}
	if !exists {
		if _, err := conn.Exec(ctx, `CREATE DATABASE tersewire`); err != nil {
			return fmt.Errorf("create tersewire database: %w", err)
		}
	}
	return nil
}

func pickFreePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		return 0, errors.New("unexpected listener address type")
	}
	port := addr.Port
	if err := ln.Close(); err != nil {
		return 0, err
	}
	return port, nil
}

func quotePgOpt(val string) string {
	if !strings.ContainsAny(val, " \t'\"") {
		return val
	}
	return "'" + strings.ReplaceAll(val, "'", `'\''`) + "'"
}
