package app

import (
	"context"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/theesfeld/tersewire/internal/config"
	"github.com/theesfeld/tersewire/internal/earlybird"
	"github.com/theesfeld/tersewire/internal/engagement"
	"github.com/theesfeld/tersewire/internal/flock"
	"github.com/theesfeld/tersewire/internal/gizmoduck"
	"github.com/theesfeld/tersewire/internal/media"
	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/notifications"
	"github.com/theesfeld/tersewire/internal/snowflake"
	"github.com/theesfeld/tersewire/internal/storage"
	"github.com/theesfeld/tersewire/internal/timeline"
	"github.com/theesfeld/tersewire/internal/tweetypie"
)

// App is the shared application container wiring PostgreSQL, Redis, Snowflake,
// all domain services, lifecycle hooks, and background workers for both the
// HTTP server (cmd/tersewire) and database seeder (cmd/seed).
type App struct {
	Config        *config.Config
	DB            *pgxpool.Pool
	Redis         *redis.Client
	Snowflake     *snowflake.Generator
	Gizmoduck     *gizmoduck.Service
	Flock         *flock.Service
	Media         *media.Service
	Notifications *notifications.Service
	Tweetypie     *tweetypie.Service
	Engagement    *engagement.Service
	Timeline      *timeline.Service
	Earlybird     *earlybird.Service

	flusherCancel context.CancelFunc
	flusherDone   <-chan struct{}
	closeOnce     sync.Once
}

// postLifecycleHook bridges Tweetypie lifecycle events to Timeline fan-out.
// Reply, quote, repost, and mention notifications are dispatched directly by
// Tweetypie via its wired NotifyHook to avoid duplicate inbox entries.
type postLifecycleHook struct {
	timeline *timeline.Service
}

func (h *postLifecycleHook) OnPostCreated(_ context.Context, post *model.Post, _ []int64) {
	if h.timeline == nil || post == nil {
		return
	}
	h.timeline.EnqueuePostCreated(post.ID, post.AuthorID, post.InReplyToPostID != nil)
}

func (h *postLifecycleHook) OnPostDeleted(_ context.Context, post *model.Post) {
	if h.timeline == nil || post == nil {
		return
	}
	h.timeline.EnqueuePostDeleted(post.ID, post.AuthorID)
}

// New initializes storage pools, runs idempotent SQL migrations, instantiates
// every domain service, wires hooks, and starts background workers.
func New(ctx context.Context, cfg *config.Config) (*App, error) {
	if cfg == nil {
		var err error
		cfg, err = config.Load()
		if err != nil {
			return nil, fmt.Errorf("load config: %w", err)
		}
	}

	db, err := storage.NewPostgresPool(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, fmt.Errorf("connect postgres: %w", err)
	}

	rdb, err := storage.NewRedisClient(ctx, cfg.RedisURL)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("connect redis: %w", err)
	}

	if err := storage.RunMigrations(ctx, db); err != nil {
		_ = rdb.Close()
		db.Close()
		return nil, fmt.Errorf("run migrations: %w", err)
	}

	sf, err := snowflake.New(cfg.DatacenterID, cfg.WorkerID)
	if err != nil {
		_ = rdb.Close()
		db.Close()
		return nil, fmt.Errorf("init snowflake generator: %w", err)
	}

	mediaSvc, err := media.New(db, sf, cfg.MediaDir)
	if err != nil {
		_ = rdb.Close()
		db.Close()
		return nil, fmt.Errorf("init media service: %w", err)
	}

	gizmoSvc := gizmoduck.New(db, rdb, sf, cfg)
	flockSvc := flock.New(db, rdb)
	notifSvc := notifications.New(db, rdb, sf)
	tweetSvc := tweetypie.New(db, rdb, sf, cfg, gizmoSvc, flockSvc, mediaSvc, nil, nil)
	engageSvc := engagement.New(db, rdb, flockSvc, nil)
	timelineSvc := timeline.New(db, rdb, flockSvc, tweetSvc, cfg)
	earlybirdSvc := earlybird.New(db, rdb, flockSvc, tweetSvc)

	// Wire cross-service dependencies and lifecycle hooks.
	notifSvc.SetDependencies(gizmoSvc, tweetSvc, flockSvc)
	tweetSvc.SetNotifyHook(notifSvc)
	engageSvc.SetNotifyHook(notifSvc)
	tweetSvc.SetPostHook(&postLifecycleHook{timeline: timelineSvc})

	// Start write-behind view counter flusher on a dedicated background context.
	flusherCtx, flusherCancel := context.WithCancel(context.Background())
	flusherDone := engageSvc.StartFlusher(flusherCtx, engagement.DefaultFlushInterval)

	return &App{
		Config:        cfg,
		DB:            db,
		Redis:         rdb,
		Snowflake:     sf,
		Gizmoduck:     gizmoSvc,
		Flock:         flockSvc,
		Media:         mediaSvc,
		Notifications: notifSvc,
		Tweetypie:     tweetSvc,
		Engagement:    engageSvc,
		Timeline:      timelineSvc,
		Earlybird:     earlybirdSvc,
		flusherCancel: flusherCancel,
		flusherDone:   flusherDone,
	}, nil
}

// Close drains background timeline fan-out workers and the engagement view
// counter flusher before closing Redis and PostgreSQL connections. Safe to call
// multiple times.
func (a *App) Close(ctx context.Context) error {
	if a == nil {
		return nil
	}

	var closeErr error
	a.closeOnce.Do(func() {
		// Signal the write-behind view flusher to perform its final flush.
		if a.flusherCancel != nil {
			a.flusherCancel()
		}

		// Drain all pending async timeline fan-out jobs while Redis & PG are open.
		if a.Timeline != nil {
			a.Timeline.Close()
		}

		// Wait for the final view flush to complete (bounded by ctx if provided).
		if a.flusherDone != nil {
			if ctx != nil {
				select {
				case <-a.flusherDone:
				case <-ctx.Done():
					closeErr = ctx.Err()
				}
			} else {
				<-a.flusherDone
			}
		}

		// Close Redis and PostgreSQL pools after all background work has drained.
		if a.Redis != nil {
			if err := a.Redis.Close(); err != nil && closeErr == nil {
				closeErr = err
			}
		}
		if a.DB != nil {
			a.DB.Close()
		}
	})

	return closeErr
}
