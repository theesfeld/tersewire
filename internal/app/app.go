package app

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/theesfeld/tersewire/internal/config"
	"github.com/theesfeld/tersewire/internal/dm"
	"github.com/theesfeld/tersewire/internal/earlybird"
	"github.com/theesfeld/tersewire/internal/engagement"
	"github.com/theesfeld/tersewire/internal/flock"
	"github.com/theesfeld/tersewire/internal/geoip"
	"github.com/theesfeld/tersewire/internal/gizmoduck"
	"github.com/theesfeld/tersewire/internal/instance"
	"github.com/theesfeld/tersewire/internal/media"
	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/notifications"
	"github.com/theesfeld/tersewire/internal/power"
	"github.com/theesfeld/tersewire/internal/rss"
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
	GeoIP         *geoip.Service
	Power         *power.Service
	DM            *dm.Service
	RSS           *rss.Service

	managedPG      *selfhost.ManagedPostgres
	managedRedis   *selfhost.ManagedRedis
	flusherCancel  context.CancelFunc
	flusherDone    <-chan struct{}
	schedulerDone  <-chan struct{}
	autoDeleteDone <-chan struct{}
	closeOnce      sync.Once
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
		geoipSvc     *geoip.Service
	)

	cleanup := func() {
		if geoipSvc != nil {
			_ = geoipSvc.Close()
		}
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

	geoipSvc = geoip.New(cfg.DataDir, cfg.GeoIPDBPath)

	gizmoSvc := gizmoduck.New(db, rdb, sf, cfg)
	flockSvc := flock.New(db, rdb)
	notifSvc := notifications.New(db, rdb, sf)
	tweetSvc := tweetypie.New(db, rdb, sf, cfg, gizmoSvc, flockSvc, mediaSvc, nil, nil)
	engageSvc := engagement.New(db, rdb, flockSvc, nil)
	timelineSvc := timeline.New(db, rdb, flockSvc, tweetSvc, cfg)
	earlybirdSvc := earlybird.New(db, rdb, flockSvc, tweetSvc)
	powerSvc := power.New(db, sf)
	dmSvc := dm.New(db, rdb, sf, gizmoSvc, flockSvc)
	rssSvc := rss.New(db)

	// Wire cross-service dependencies, live policy checkers, and lifecycle hooks.
	notifSvc.SetDependencies(gizmoSvc, tweetSvc, flockSvc)
	tweetSvc.SetNotifyHook(notifSvc)
	engageSvc.SetNotifyHook(notifSvc)
	tweetSvc.SetPostHook(&postLifecycleHook{timeline: timelineSvc})
	tweetSvc.SetMaxCharsFunc(instSvc.MaxPostChars)
	tweetSvc.SetPolicyChecker(instSvc)
	gizmoSvc.SetPolicyChecker(instSvc)

	showCountryTagFn := func() bool {
		return instSvc.Policies().ShowAccountCountryTag
	}
	gizmoSvc.SetShowCountryTagFunc(showCountryTagFn)
	tweetSvc.SetShowCountryTagFunc(showCountryTagFn)

	// Start background workers on a dedicated background context drained in App.Close.
	bgCtx, bgCancel := context.WithCancel(context.Background())
	flusherDone := engageSvc.StartFlusher(bgCtx, engagement.DefaultFlushInterval)

	publishDraftFn := func(pubCtx context.Context, d model.PostDraft) (int64, error) {
		input := tweetypie.CreatePostInput{
			Body:            d.Body,
			InReplyToPostID: d.InReplyToPostID,
			QuoteOfID:       d.QuoteOfID,
		}
		if len(d.MediaIDs) > 0 {
			input.MediaIDs = make([]int64, 0, len(d.MediaIDs))
			for _, raw := range d.MediaIDs {
				mid, parseErr := snowflake.ParseID(strings.TrimSpace(raw))
				if parseErr != nil {
					return 0, fmt.Errorf("parse scheduled draft media_id %q: %w", raw, parseErr)
				}
				input.MediaIDs = append(input.MediaIDs, mid)
			}
		}
		if len(d.PollOptions) >= 2 && instSvc.Policies().EnablePolls {
			dur := d.PollDurationMin
			if dur <= 0 {
				dur = 1440
			}
			input.Poll = &model.CreatePollInput{
				Options:     d.PollOptions,
				DurationMin: dur,
			}
		}
		post, createErr := tweetSvc.CreatePost(pubCtx, d.AuthorID, input)
		if createErr != nil {
			return 0, createErr
		}
		return post.ID, nil
	}
	schedulerDone := powerSvc.StartScheduler(bgCtx, 15*time.Second, publishDraftFn)
	powerSvc.SetAutoDeleteHook(func(hookCtx context.Context, postID, authorID int64, relatedPostIDs []int64) {
		if rdb != nil {
			keys := make([]string, 0, 2+len(relatedPostIDs))
			keys = append(keys, fmt.Sprintf("post:%d", postID), fmt.Sprintf("user:%d", authorID))
			for _, relID := range relatedPostIDs {
				if relID > 0 {
					keys = append(keys, fmt.Sprintf("post:%d", relID))
				}
			}
			_ = rdb.Del(hookCtx, keys...).Err()
		}
		if timelineSvc != nil {
			timelineSvc.EnqueuePostDeleted(postID, authorID)
		}
	})
	autoDeleteDone := powerSvc.StartAutoDeleteWorker(bgCtx, 1*time.Hour)

	return &App{
		Config:         cfg,
		DB:             db,
		Redis:          rdb,
		Snowflake:      sf,
		Instance:       instSvc,
		DBMode:         dbMode,
		CacheMode:      cacheMode,
		Gizmoduck:      gizmoSvc,
		Flock:          flockSvc,
		Media:          mediaSvc,
		Notifications:  notifSvc,
		Tweetypie:      tweetSvc,
		Engagement:     engageSvc,
		Timeline:       timelineSvc,
		Earlybird:      earlybirdSvc,
		GeoIP:          geoipSvc,
		Power:          powerSvc,
		DM:             dmSvc,
		RSS:            rssSvc,
		managedPG:      managedPG,
		managedRedis:   managedRedis,
		flusherCancel:  bgCancel,
		flusherDone:    flusherDone,
		schedulerDone:  schedulerDone,
		autoDeleteDone: autoDeleteDone,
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

func waitDone(ctx context.Context, ch <-chan struct{}) error {
	if ch == nil {
		return nil
	}
	if ctx != nil {
		select {
		case <-ch:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	<-ch
	return nil
}

// Close drains background timeline fan-out workers, scheduled post publisher,
// auto-delete worker, and the engagement view counter flusher before closing
// GeoIP, Redis, PostgreSQL pools, and any self-managed embedded storage
// processes. Safe to call multiple times.
func (a *App) Close(ctx context.Context) error {
	if a == nil {
		return nil
	}

	var closeErr error
	a.closeOnce.Do(func() {
		// Signal background workers (view flusher, post scheduler, auto-delete) to stop.
		if a.flusherCancel != nil {
			a.flusherCancel()
		}

		// Drain all pending async timeline fan-out jobs while Redis & PG are open.
		if a.Timeline != nil {
			a.Timeline.Close()
		}

		// Wait for background workers to drain cleanly before closing pools.
		for _, ch := range []<-chan struct{}{a.flusherDone, a.schedulerDone, a.autoDeleteDone} {
			if err := waitDone(ctx, ch); err != nil && closeErr == nil {
				closeErr = err
			}
		}

		// Close offline GeoIP MMDB reader.
		if a.GeoIP != nil {
			if err := a.GeoIP.Close(); err != nil && closeErr == nil {
				closeErr = err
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
