package selfhost

import (
	"context"
	"fmt"
	"sync"

	"github.com/alicebob/miniredis/v2"
)

// ManagedRedis wraps an in-process, pure-Go Redis-compatible server bound strictly
// to loopback (127.0.0.1) so Tersewire runs with zero external cache daemons.
type ManagedRedis struct {
	server    *miniredis.Miniredis
	url       string
	closeOnce sync.Once
}

// StartRedis launches an in-process Redis-compatible server on an ephemeral
// localhost TCP port with real wall-clock TTL expiration enabled.
func StartRedis(ctx context.Context) (*ManagedRedis, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("start embedded redis: %w", err)
	}

	mr := miniredis.NewMiniRedis()
	// Enable real wall-clock TTL expiration so view dedup keys, session caches,
	// and rate-limit buckets expire naturally during long-running server uptime.
	mr.ClockTTL(true)

	if err := mr.StartAddr("127.0.0.1:0"); err != nil {
		return nil, fmt.Errorf("start embedded redis on 127.0.0.1:0: %w", err)
	}

	return &ManagedRedis{
		server: mr,
		url:    fmt.Sprintf("redis://127.0.0.1:%s/0", mr.Port()),
	}, nil
}

// URL returns the Redis connection URL (redis://127.0.0.1:<port>/0).
func (m *ManagedRedis) URL() string {
	if m == nil {
		return ""
	}
	return m.url
}

// Addr returns the host:port address of the embedded Redis server.
func (m *ManagedRedis) Addr() string {
	if m == nil || m.server == nil {
		return ""
	}
	return m.server.Addr()
}

// Close stops the in-process Redis server idempotently.
func (m *ManagedRedis) Close() error {
	if m == nil {
		return nil
	}
	m.closeOnce.Do(func() {
		if m.server != nil {
			m.server.Close()
		}
	})
	return nil
}
