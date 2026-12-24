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
	"github.com/theesfeld/tersewire/internal/instance"
	"github.com/theesfeld/tersewire/internal/media"
	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/notifications"
	"github.com/theesfeld/tersewire/internal/seed"
	"github.com/theesfeld/tersewire/internal/selfhost"
	"github.com/theesfeld/tersewire/internal/snowflake"
	"github.com/theesfeld/tersewire/internal/storage"
	"github.com/theesfeld/tersewire/internal/timeline"
	"github.com/theesfeld/tersewire/internal/tweetypie"
)

// App is the shared application container wiring PostgreSQL, Redis, Snowflake,
// live instance configuration, all domain services, lifecycle hooks, and
// background workers for both the HTTP server (cmd/tersewire) and seeder (cmd/seed).
type App struct {
	Config        *config.Config
	DB            *pgxpool.Pool
	Redis         *redis.Client
	Snowflake     *snowflake.Generator
	Instance      *instance.Service
	DBMode        string
	CacheMode     string
	Gizmoduck     *gizmoduck.Service
	Flock         *flock.Service
	Media         *media.Service
	Notifications *notifications.Service
	Tweetypie     *tweetypie.Service
	Engagement    *engagement.Service
	Timeline      *timeline.Service
	Earlybird     *earlybird.Service

	managedPG     *selfhost.ManagedPostgres
	managedRedis  *selfhost.ManagedRedis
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

// New initializes storage engines (starting self-managed embedded PostgreSQL
// and/or in-process Redis when external URLs are unset), runs idempotent SQL
// migrations, instantiates every domain service, wires hooks, and starts
// background workers.
func New(ctx context.Context, cfg *config.Config) (*App, error) {
	if cfg == nil {
		var err error
		cfg, err = config.Load()
		if err != nil {
			return nil, fmt.Errorf("load config: %w", err)
		}
	}

	var (
		managedPG    *selfhost.ManagedPostgres
		managedRedis *selfhost.ManagedRedis
		db           *pgxpool.Pool
		rdb          *redis.Client
	)

	cleanup := func() {
		if rdb != nil {
			_ = rdb.Close()
		}
		if db != nil {
			db.Close()
		}
		if managedRedis != nil {
			_ = managedRedis.Close()
		}
		if managedPG != nil {
			_ = managedPG.Close()
		}
	}

	var (
		dbDSN  string
		dbMode string
		err    error
	)
	if cfg.UseEmbeddedPostgres() {
		managedPG, err = selfhost.StartPostgres(ctx, cfg.DataDir)
		if err != nil {
			cleanup()
			return nil, fmt.Errorf("start embedded postgres: %w", err)
		}
		dbDSN = managedPG.DSN()
		dbMode = "embedded_postgres"
	} else {
		dbDSN = cfg.DatabaseURL
		dbMode = "external_postgres"
	}

	db, err = storage.NewPostgresPool(ctx, dbDSN)
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("connect postgres: %w", err)
	}

	var (
		redisURL  string
		cacheMode string
	)
	if cfg.UseEmbeddedRedis() {
		managedRedis, err = selfhost.StartRedis(ctx)
		if err != nil {
			cleanup()
			return nil, fmt.Errorf("start embedded redis: %w", err)
		}
		redisURL = managedRedis.URL()
		cacheMode = "embedded_redis"
	} else {
		redisURL = cfg.RedisURL
		cacheMode = "external_redis"
	}

	rdb, err = storage.NewRedisClient(ctx, redisURL)
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("connect redis: %w", err)
	}

	if err := storage.RunMigrations(ctx, db); err != nil {
		cleanup()
		return nil, fmt.Errorf("run migrations: %w", err)
	}

	sf, err := snowflake.New(cfg.DatacenterID, cfg.WorkerID)
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("init snowflake generator: %w", err)
	}

	mediaSvc, err := media.New(db, sf, cfg.MediaDir)
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("init media service: %w", err)
	}

	instSvc, err := instance.New(
		ctx,
		db,
		cfg.DataDir,
		cfg.SetupToken,
		dbMode,
		cacheMode,
		cfg.MediaDir,
		cfg.PostMaxChars,
		cfg.TrustProxy,
	)
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("init instance service: %w", err)
	}
	instSvc.SetRedis(rdb)
	instSvc.SetSnowflake(sf)

	gizmoSvc := gizmoduck.New(db, rdb, sf, cfg)
	flockSvc := flock.New(db, rdb)
	notifSvc := notifications.New(db, rdb, sf)
	tweetSvc := tweetypie.New(db, rdb, sf, cfg, gizmoSvc, flockSvc, mediaSvc, nil, nil)
	engageSvc := engagement.New(db, rdb, flockSvc, nil)
	timelineSvc := timeline.New(db, rdb, flockSvc, tweetSvc, cfg)
	earlybirdSvc := earlybird.New(db, rdb, flockSvc, tweetSvc)

	// Wire cross-service dependencies, live policy checkers, and lifecycle hooks.
	notifSvc.SetDependencies(gizmoSvc, tweetSvc, flockSvc)
	tweetSvc.SetNotifyHook(notifSvc)
	engageSvc.SetNotifyHook(notifSvc)
	tweetSvc.SetPostHook(&postLifecycleHook{timeline: timelineSvc})
	tweetSvc.SetMaxCharsFunc(instSvc.MaxPostChars)
	tweetSvc.SetPolicyChecker(instSvc)
	gizmoSvc.SetPolicyChecker(instSvc)

	// Start write-behind view counter flusher on a dedicated background context.
	flusherCtx, flusherCancel := context.WithCancel(context.Background())
	flusherDone := engageSvc.StartFlusher(flusherCtx, engagement.DefaultFlushInterval)

	return &App{
		Config:        cfg,
		DB:            db,
		Redis:         rdb,
		Snowflake:     sf,
		Instance:      instSvc,
		DBMode:        dbMode,
		CacheMode:     cacheMode,
		Gizmoduck:     gizmoSvc,
		Flock:         flockSvc,
		Media:         mediaSvc,
		Notifications: notifSvc,
		Tweetypie:     tweetSvc,
		Engagement:    engageSvc,
		Timeline:      timelineSvc,
		Earlybird:     earlybirdSvc,
		managedPG:     managedPG,
		managedRedis:  managedRedis,
		flusherCancel: flusherCancel,
		flusherDone:   flusherDone,
	}, nil
}

// SeedDeps returns the domain service bundle required by internal/seed.Run.
func (a *App) SeedDeps() seed.Deps {
	mediaDir := ""
	if a.Config != nil {
		mediaDir = a.Config.MediaDir
	}
	return seed.Deps{
		DB:            a.DB,
		Redis:         a.Redis,
		Gizmoduck:     a.Gizmoduck,
		Flock:         a.Flock,
		Media:         a.Media,
		Tweetypie:     a.Tweetypie,
		Engagement:    a.Engagement,
		Timeline:      a.Timeline,
		Notifications: a.Notifications,
		MediaDir:      mediaDir,
	}
}

// Close drains background timeline fan-out workers and the engagement view
// counter flusher before closing Redis, PostgreSQL pools, and any self-managed
// embedded storage processes. Safe to call multiple times.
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

		// Stop any self-managed embedded Redis and PostgreSQL engines cleanly.
		if a.managedRedis != nil {
			if err := a.managedRedis.Close(); err != nil && closeErr == nil {
				closeErr = err
			}
		}
		if a.managedPG != nil {
			if err := a.managedPG.Close(); err != nil && closeErr == nil {
				closeErr = err
			}
		}
	})

	return closeErr
}
