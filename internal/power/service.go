package power

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/theesfeld/tersewire/internal/snowflake"
)

const (
	pgUniqueViolation     = "23505"
	pgForeignKeyViolation = "23503"

	defaultPageLimit = 20
	maxPageLimit     = 50

	maxPinnedLists = 5
)

// AutoDeleteHook is invoked after RunAutoDelete commits for each soft-deleted post
// so callers can invalidate caches (including referenced parent/target posts) and fanout timelines.
type AutoDeleteHook func(ctx context.Context, postID, authorID int64, relatedPostIDs []int64)

// Service provides Tersewire v2 power-user features backed strictly by local PostgreSQL 16
// with zero external services, zero algorithmic ranking, and strict reverse-chronological ordering.
type Service struct {
	db             *pgxpool.Pool
	sf             *snowflake.Generator
	hookMu         sync.RWMutex
	autoDeleteHook AutoDeleteHook
}

// New constructs a power-features Service.
func New(db *pgxpool.Pool, sf *snowflake.Generator) *Service {
	return &Service{
		db: db,
		sf: sf,
	}
}

// SetAutoDeleteHook registers a callback invoked for each post soft-deleted by RunAutoDelete.
func (s *Service) SetAutoDeleteHook(fn AutoDeleteHook) {
	s.hookMu.Lock()
	s.autoDeleteHook = fn
	s.hookMu.Unlock()
}

func (s *Service) nextID() (int64, error) {
	if s.sf == nil {
		return 0, errors.New("power: snowflake generator is not configured")
	}
	return s.sf.NextID()
}

func isPgErrCode(err error, code string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == code
}

func clampLimit(limit, def, maxVal int) int {
	if limit <= 0 {
		return def
	}
	if limit > maxVal {
		return maxVal
	}
	return limit
}

// escapeLike escapes PostgreSQL ILIKE wildcards (%, _, \) using backslash as the ESCAPE character.
func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}
