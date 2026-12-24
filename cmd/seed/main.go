package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"log"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/theesfeld/tersewire/internal/app"
	"github.com/theesfeld/tersewire/internal/config"
	"github.com/theesfeld/tersewire/internal/gizmoduck"
	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/tweetypie"
)

const demoPassword = "tersewire-demo"

type seedAccount struct {
	Handle      string
	Email       string
	DisplayName string
	Bio         string
	Location    string
	AccentA     color.RGBA
	AccentB     color.RGBA
	BgDark      color.RGBA
	Pattern     int
}

var demoAccounts = []seedAccount{
	{
		Handle:      "ada",
		Email:       "ada@tersewire.local",
		DisplayName: "Ada Lovelace",
		Bio:         "Systems programmer and engine notes. Building small, fast tools that respect your clock. #systems #golang",
		Location:    "London",
		AccentA:     color.RGBA{29, 155, 240, 255},
		AccentB:     color.RGBA{125, 211, 252, 255},
		BgDark:      color.RGBA{12, 24, 42, 255},
		Pattern:     0,
	},
	{
		Handle:      "linus",
		Email:       "linus@tersewire.local",
		DisplayName: "Linus Lindqvist",
		Bio:         "Kernel internals, lock-free queues, and profiling traces. If it allocates in a hot loop, I will find it. #systems",
		Location:    "Helsinki",
		AccentA:     color.RGBA{16, 185, 129, 255},
		AccentB:     color.RGBA{110, 231, 183, 255},
		BgDark:      color.RGBA{11, 28, 26, 255},
		Pattern:     1,
	},
	{
		Handle:      "karen",
		Email:       "karen@tersewire.local",
		DisplayName: "Karen Okafor",
		Bio:         "Database internals and Postgres query planner nerd. B-trees, WAL segments, and boring reliability. #postgres",
		Location:    "Toronto",
		AccentA:     color.RGBA{245, 158, 11, 255},
		AccentB:     color.RGBA{252, 211, 77, 255},
		BgDark:      color.RGBA{34, 18, 38, 255},
		Pattern:     2,
	},
	{
		Handle:      "diego",
		Email:       "diego@tersewire.local",
		DisplayName: "Diego Morales",
		Bio:         "Type designer and editorial grid obsessive. Crisp contrast, readable kerning, zero clutter. #typography #design",
		Location:    "Mexico City",
		AccentA:     color.RGBA{239, 68, 68, 255},
		AccentB:     color.RGBA{251, 146, 60, 255},
		BgDark:      color.RGBA{28, 20, 22, 255},
		Pattern:     3,
	},
	{
		Handle:      "maya",
		Email:       "maya@tersewire.local",
		DisplayName: "Maya Chen",
		Bio:         "Transit maps, rail timetables, and urban geometry. Trains should run on time and feeds should stay chronological. #transit",
		Location:    "Chicago",
		AccentA:     color.RGBA{250, 204, 21, 255},
		AccentB:     color.RGBA{56, 189, 248, 255},
		BgDark:      color.RGBA{15, 23, 42, 255},
		Pattern:     4,
	},
	{
		Handle:      "samir",
		Email:       "samir@tersewire.local",
		DisplayName: "Samir Patel",
		Bio:         "Embedded hardware, oscilloscopes, and custom mechanical keyboards. Soldering at midnight. #hardware",
		Location:    "Austin",
		AccentA:     color.RGBA{34, 211, 238, 255},
		AccentB:     color.RGBA{245, 158, 11, 255},
		BgDark:      color.RGBA{12, 29, 24, 255},
		Pattern:     5,
	},
	{
		Handle:      "claire",
		Email:       "claire@tersewire.local",
		DisplayName: "Claire Beaumont",
		Bio:         "Visual artist and minimalist photographer. Light, concrete, horizon lines, and quiet compositions. #design",
		Location:    "Montreal",
		AccentA:     color.RGBA{244, 114, 182, 255},
		AccentB:     color.RGBA{251, 146, 60, 255},
		BgDark:      color.RGBA{32, 20, 34, 255},
		Pattern:     6,
	},
	{
		Handle:      "ren",
		Email:       "ren@tersewire.local",
		DisplayName: "Ren Takahashi",
		Bio:         "Distributed systems and Go tooling. Writing plain software with zero bloat and readable logs. #golang #chronological",
		Location:    "Tokyo",
		AccentA:     color.RGBA{99, 102, 241, 255},
		AccentB:     color.RGBA{56, 189, 248, 255},
		BgDark:      color.RGBA{16, 20, 38, 255},
		Pattern:     7,
	},
}

func main() {
	reset := flag.Bool("reset", false, "wipe existing data and reseed from scratch")
	flag.Parse()

	if err := run(*reset); err != nil {
		log.Fatalf("seed: %v", err)
	}
}

func run(reset bool) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	application, err := app.New(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer closeCancel()
		if closeErr := application.Close(closeCtx); closeErr != nil {
			log.Printf("seed: close warning: %v", closeErr)
		}
	}()

	if reset {
		log.Printf("Resetting database, Redis caches, and local media directory...")
		if err := resetAll(ctx, application); err != nil {
			return err
		}
	} else {
		_, err := application.Gizmoduck.GetByHandle(ctx, "ada")
		if err == nil {
			log.Printf("Seed data already present (@ada exists); skipping. Pass --reset to wipe and reseed.")
			return nil
		}
		var appErr *model.AppError
		if !errors.As(err, &appErr) || appErr.Code != model.ErrCodeNotFound {
			return fmt.Errorf("check existing seed state: %w", err)
		}
	}

	// 1. Register 8 authentic demo accounts with local procedural PNG avatars & banners.
	users := make(map[string]*model.User, len(demoAccounts))
	for _, acc := range demoAccounts {
		u, _, err := application.Gizmoduck.Register(ctx, acc.Handle, acc.Email, demoPassword, acc.DisplayName)
		if err != nil {
			return fmt.Errorf("register @%s: %w", acc.Handle, err)
		}

		avatarBytes, err := renderAvatarPNG(256, acc)
		if err != nil {
			return fmt.Errorf("render avatar for @%s: %w", acc.Handle, err)
		}
		avatarMedia, err := application.Media.SaveGeneratedPNG(
			ctx,
			u.ID,
			avatarBytes,
			fmt.Sprintf("Geometric avatar for %s", acc.DisplayName),
		)
		if err != nil {
			return fmt.Errorf("save avatar for @%s: %w", acc.Handle, err)
		}

		bannerBytes, err := renderBannerPNG(1200, 400, acc)
		if err != nil {
			return fmt.Errorf("render banner for @%s: %w", acc.Handle, err)
		}
		bannerMedia, err := application.Media.SaveGeneratedPNG(
			ctx,
			u.ID,
			bannerBytes,
			fmt.Sprintf("Minimalist banner for %s", acc.DisplayName),
		)
		if err != nil {
			return fmt.Errorf("save banner for @%s: %w", acc.Handle, err)
		}

		bio := acc.Bio
		loc := acc.Location
		avatarURL := avatarMedia.URL
		bannerURL := bannerMedia.URL
		updated, err := application.Gizmoduck.UpdateProfile(ctx, u.ID, gizmoduck.ProfilePatch{
			Bio:       &bio,
			Location:  &loc,
			AvatarURL: &avatarURL,
			BannerURL: &bannerURL,
		})
		if err != nil {
			return fmt.Errorf("update profile @%s: %w", acc.Handle, err)
		}
		users[acc.Handle] = updated
	}
	log.Printf("Created %d demo accounts with local PNG avatars and banners (password: %s)", len(users), demoPassword)

	// 2. Build realistic social graph BEFORE creating posts so live fan-out populates Redis home timelines.
	// @ada follows 6 accounts (leaving @ren unfollowed so Latest differs visibly from Following).
	follows := [][2]string{
		// @ada follows 6
		{"ada", "linus"},
		{"ada", "karen"},
		{"ada", "diego"},
		{"ada", "maya"},
		{"ada", "samir"},
		{"ada", "claire"},
		// All 7 others follow @ada (generates FOLLOW notifications for @ada)
		{"linus", "ada"},
		{"karen", "ada"},
		{"diego", "ada"},
		{"maya", "ada"},
		{"samir", "ada"},
		{"claire", "ada"},
		{"ren", "ada"},
		// Rich mutual cohort graph
		{"linus", "karen"},
		{"linus", "samir"},
		{"linus", "ren"},
		{"karen", "linus"},
		{"karen", "ren"},
		{"karen", "maya"},
		{"diego", "claire"},
		{"diego", "maya"},
		{"diego", "samir"},
		{"maya", "diego"},
		{"maya", "claire"},
		{"maya", "karen"},
		{"samir", "linus"},
		{"samir", "diego"},
		{"claire", "diego"},
		{"claire", "maya"},
		{"claire", "ren"},
		{"ren", "linus"},
		{"ren", "karen"},
		{"ren", "claire"},
	}

	for _, edge := range follows {
		src := users[edge[0]]
		dst := users[edge[1]]
		created, err := application.Flock.Follow(ctx, src.ID, dst.ID)
		if err != nil {
			return fmt.Errorf("follow @%s -> @%s: %w", edge[0], edge[1], err)
		}
		if created {
			if err := application.Timeline.OnFollow(ctx, src.ID, dst.ID); err != nil {
				return fmt.Errorf("timeline on-follow @%s -> @%s: %w", edge[0], edge[1], err)
			}
			if err := application.Notifications.Notify(ctx, dst.ID, src.ID, string(model.NotificationFollow), nil); err != nil {
				return fmt.Errorf("notify follow @%s -> @%s: %w", edge[0], edge[1], err)
			}
		}
	}
	log.Printf("Built social graph with %d follow edges", len(follows))

	// 3. Generate local PNG artworks for 1-image, 2-image, and 4-image grid posts.
	sunsetMedia, err := saveArtwork(
		ctx, application, users["claire"].ID,
		renderAlpineSunsetPNG(960, 600),
		"Minimalist alpine dusk study with four layered mountain silhouettes beneath a coral and indigo gradient sky reflecting over still water",
	)
	if err != nil {
		return err
	}

	benchChartMedia, err := saveArtwork(
		ctx, application, users["linus"].ID,
		renderLatencyChartPNG(960, 540),
		"Dark-mode systems benchmark chart showing sub-millisecond p50, p95, and p99 latencies across Redis fan-out and Postgres keyset queries",
	)
	if err != nil {
		return err
	}

	scopeMedia, err := saveArtwork(
		ctx, application, users["samir"].ID,
		renderOscilloscopePNG(800, 500),
		"Dual-channel dark phosphor oscilloscope trace displaying a cyan damped harmonic sine wave above an amber clock square wave",
	)
	if err != nil {
		return err
	}
	pcbMedia, err := saveArtwork(
		ctx, application, users["samir"].ID,
		renderCircuitTracePNG(800, 500),
		"Four-layer dark PCB routing diagram with 45-degree copper differential traces, gold via pads, and crisp IC silkscreen outlines",
	)
	if err != nil {
		return err
	}

	gridArchMedia, err := saveArtwork(
		ctx, application, users["diego"].ID,
		renderBrutalistArchPNG(800, 600),
		"Minimalist brutalist concrete architecture study with sharp diagonal morning sunlight and cool shadow planes",
	)
	if err != nil {
		return err
	}
	gridBauhausMedia, err := saveArtwork(
		ctx, application, users["diego"].ID,
		renderBauhausGridPNG(800, 600),
		"Swiss modular typographic grid composition featuring primary geometric blocks, golden-ratio arcs, and fine hairline guides",
	)
	if err != nil {
		return err
	}
	gridTransitMedia, err := saveArtwork(
		ctx, application, users["diego"].ID,
		renderTransitDiagramPNG(800, 600),
		"Schematic metro transit network with colored 45-degree rail lines, crisp white station rings, and central interchange nodes",
	)
	if err != nil {
		return err
	}
	gridPosterMedia, err := saveArtwork(
		ctx, application, users["diego"].ID,
		renderMonochromePosterPNG(800, 600),
		"Monochrome Swiss poster study with rhythmic vertical frequency bars and a single electric-cyan focal horizon",
	)
	if err != nil {
		return err
	}

	// 4. Create 32 chronological posts spanning the last 6 hours (oldest -> newest).
	type postSpec struct {
		key       string
		author    string
		body      string
		mediaIDs  []int64
		replyTo   string
		quoteOf   string
		repostOf  string
		ageOffset time.Duration
		views     int
	}

	specs := []postSpec{
		{
			key:       "p01",
			author:    "karen",
			body:      "Postgres 16 partial indexes on (id DESC) WHERE deleted_at IS NULL keep chronological timeline scans under 0.4ms even with millions of rows. Boring databases win. #postgres #systems",
			ageOffset: 6*time.Hour + 0*time.Minute,
			views:     94,
		},
		{
			key:       "p02",
			author:    "diego",
			body:      "Good UI is subtraction. When you strip away algorithmic carousels, badges, and promo banners, the typography finally has room to breathe. #design #typography",
			ageOffset: 5*time.Hour + 42*time.Minute,
			views:     112,
		},
		{
			key:       "p03",
			author:    "maya",
			body:      "Waiting for the Brown Line at Belmont and admiring how a 1970s Vignelli timetable communicates more in two columns than most modern apps do in ten tabs. #transit #typography",
			ageOffset: 5*time.Hour + 25*time.Minute,
			views:     83,
		},
		{
			key:       "p04",
			author:    "samir",
			body:      "Swapped the tactile switches on my split 40% board and flashed a clean QMK keymap. Zero RGB, matte black keycaps, crisp bottom-out. #hardware",
			ageOffset: 5*time.Hour + 5*time.Minute,
			views:     67,
		},
		{
			key:       "p05",
			author:    "ren",
			body:      "Go 1.24 + pgxpool statement caching + Redis 7 pipelining is an absurdly productive stack. One static binary, predictable tail latency, zero external glue. #golang #systems",
			ageOffset: 4*time.Hour + 48*time.Minute,
			views:     105,
		},
		{
			key:       "p06",
			author:    "claire",
			body:      "Morning light hitting poured concrete at 7:15 AM turns an ordinary stairwell into a study in three shades of grey. #design",
			ageOffset: 4*time.Hour + 30*time.Minute,
			views:     76,
		},
		{
			key:       "p07",
			author:    "linus",
			body:      "Rule of thumb for lock-free ring buffers: benchmark contention across 8 cores before celebrating single-threaded throughput. Cache-line bouncing humbles everyone. #systems",
			ageOffset: 4*time.Hour + 12*time.Minute,
			views:     128,
		},
		{
			key:       "p08",
			author:    "ada",
			body:      "There is something deeply calming about opening a feed and knowing the newest post is at the top and nothing was hidden or boosted behind your back. #chronological",
			ageOffset: 3*time.Hour + 55*time.Minute,
			views:     174,
		},
		{
			key:       "p09",
			author:    "karen",
			body:      "Reminder that keyset cursor pagination on 64-bit Snowflake IDs never suffers OFFSET drift and never skips rows when new posts arrive mid-scroll. #postgres #chronological",
			ageOffset: 3*time.Hour + 38*time.Minute,
			views:     88,
		},
		{
			key:       "p10",
			author:    "maya",
			body:      "A reliable 6-minute headway beats a flashy 20-minute express every single day. Consistency is the most underrated feature in #transit and software alike.",
			ageOffset: 3*time.Hour + 20*time.Minute,
			views:     96,
		},
		{
			key:       "p11",
			author:    "ren",
			body:      "Unpopular opinion: if your plain view counter opens an analytics modal with six charts, you built a slot machine, not a timeline. Just show the number. #chronological #design",
			ageOffset: 3*time.Hour + 4*time.Minute,
			views:     119,
		},
		{
			key:       "p12",
			author:    "diego",
			body:      "Tested 15px system sans with 20px line-height across 40+ posts today. Zero external font downloads means zero layout shift on first paint. #typography #design",
			ageOffset: 2*time.Hour + 46*time.Minute,
			views:     79,
		},
		{
			key:       "p13",
			author:    "samir",
			body:      "Probed the SPI bus after noticing sporadic 12us jitter. Turns out a single floating ground return was acting like an antenna. Always check the scope first. #hardware #systems",
			ageOffset: 2*time.Hour + 30*time.Minute,
			views:     71,
		},
		{
			key:       "thread_root",
			author:    "ada",
			body:      "Design question for @linus and @karen: for hybrid timeline fan-out, where do you draw the celebrity pull-merge threshold? We picked 500 followers so 99% push in O(1) pipelines while hot accounts merge on read. #systems #golang",
			ageOffset: 2*time.Hour + 15*time.Minute,
			views:     162,
		},
		{
			key:       "thread_r1",
			author:    "linus",
			body:      "@ada 500 is right in the sweet spot. Chunking Redis ZADD pipelines at 500 followers keeps each fan-out job under a single millisecond and protects tail latency during bursts. #systems",
			replyTo:   "thread_root",
			ageOffset: 2*time.Hour + 9*time.Minute,
			views:     84,
		},
		{
			key:       "thread_r2",
			author:    "karen",
			body:      "@linus @ada Agreed—plus keeping a bounded 800-post ZSET window in Redis with seamless Postgres keyset fallback means cold caches and deep scrolls never break chronological order. #postgres",
			replyTo:   "thread_r1",
			ageOffset: 2*time.Hour + 3*time.Minute,
			views:     77,
		},
		{
			key:       "thread_r3",
			author:    "ada",
			body:      "@karen @linus Exactly. And filtering by exact int64 Snowflake IDs in Go after reading Redis float64 scores avoids any same-millisecond precision loss. Clean all the way down. #golang",
			replyTo:   "thread_r2",
			ageOffset: 1*time.Hour + 56*time.Minute,
			views:     69,
		},
		{
			key:       "p18_sunset",
			author:    "claire",
			body:      "Finished tonight's alpine dusk study—four ridgelines, one fading horizon gradient, and quiet water below. Rendered locally with zero external assets. #design",
			mediaIDs:  []int64{sunsetMedia.ID},
			ageOffset: 1*time.Hour + 45*time.Minute,
			views:     156,
		},
		{
			key:       "p19_repost_sunset",
			author:    "ada",
			repostOf:  "p18_sunset",
			ageOffset: 1*time.Hour + 38*time.Minute,
			views:     48,
		},
		{
			key:       "p20",
			author:    "ren",
			body:      "Spent the afternoon auditing SQL with EXPLAIN (ANALYZE, BUFFERS). Replacing three per-post lookups with one ANY($1::bigint[]) batch dropped p99 by 14x. #postgres #golang",
			ageOffset: 1*time.Hour + 26*time.Minute,
			views:     104,
		},
		{
			key:       "p21_transit",
			author:    "maya",
			body:      "Mapped every transfer corridor where a 90-second platform walk saves riders 11 minutes across the loop. Small geometry fixes compound fast. #transit",
			ageOffset: 1*time.Hour + 14*time.Minute,
			views:     91,
		},
		{
			key:       "p22_repost_transit",
			author:    "diego",
			repostOf:  "p21_transit",
			ageOffset: 1*time.Hour + 2*time.Minute,
			views:     37,
		},
		{
			key:       "p23_bench",
			author:    "linus",
			body:      "Ran a 100-goroutine stress sweep on the local write-behind view counter and timeline hydrator. Sub-millisecond p50 across the board and zero Postgres lock spikes. #systems #golang",
			mediaIDs:  []int64{benchChartMedia.ID},
			ageOffset: 52 * time.Minute,
			views:     149,
		},
		{
			key:       "p24_repost_ada",
			author:    "karen",
			repostOf:  "p08",
			ageOffset: 44 * time.Minute,
			views:     41,
		},
		{
			key:       "p25_hardware_2img",
			author:    "samir",
			body:      "Bench notes from midnight: clean damped harmonic on channel 1, rock-solid clock edge on channel 2, and the matching 4-layer copper bus layout ready for fab. #hardware",
			mediaIDs:  []int64{scopeMedia.ID, pcbMedia.ID},
			ageOffset: 36 * time.Minute,
			views:     138,
		},
		{
			key:       "p26_quote_ada",
			author:    "linus",
			body:      "This is the whole thesis. Reverse-chronological order isn't nostalgia—it's an honest contract between the reader and the system. @ada nailed it. #chronological #systems",
			quoteOf:   "p08",
			ageOffset: 29 * time.Minute,
			views:     143,
		},
		{
			key:       "p27_grid_4img",
			author:    "diego",
			body:      "Four visual studies from this week's studio notebook: brutalist concrete shadows, a Swiss modular grid, a schematic metro loop, and a monochrome latency poster. #design #typography #transit",
			mediaIDs:  []int64{gridArchMedia.ID, gridBauhausMedia.ID, gridTransitMedia.ID, gridPosterMedia.ID},
			ageOffset: 22 * time.Minute,
			views:     168,
		},
		{
			key:       "p28_quote_diego",
			author:    "maya",
			body:      "That third frame—the 45-degree schematic metro interchange—belongs on an actual station platform. Crisp color coding without a single wasted pixel. @diego #transit #design",
			quoteOf:   "p27_grid_4img",
			ageOffset: 16 * time.Minute,
			views:     109,
		},
		{
			key:       "p29_mention_ada",
			author:    "ren",
			body:      "Shipping small tools with 256-character posts, zero bio links, and zero verification badges feels like stepping out of a noisy mall into a quiet library. @ada #chronological",
			ageOffset: 12 * time.Minute,
			views:     97,
		},
		{
			key:       "p30",
			author:    "karen",
			body:      "PostgreSQL GIN tsvector + pg_trgm search ordered strictly by Snowflake ID DESC gives you instant exact phrases, #hashtags, and from:handle filters without a separate search cluster. #postgres #golang",
			ageOffset: 8 * time.Minute,
			views:     116,
		},
		{
			key:       "p31",
			author:    "claire",
			body:      "Constraint sharpens craft. A 256-character limit and a 4-image grid force every sentence and every frame to earn its place on the screen. @diego #design #typography",
			ageOffset: 5 * time.Minute,
			views:     89,
		},
		{
			key:       "p32_launch",
			author:    "ada",
			body:      "Tersewire is live: 256 characters, strict reverse-chronological timelines, zero algorithmic feeds, zero bio links, and 100% self-hosted on Go, Postgres 16, and Redis 7. #chronological #systems #golang",
			ageOffset: 2 * time.Minute,
			views:     185,
		},
	}

	postsByKey := make(map[string]*model.Post, len(specs))
	allPostIDs := make([]int64, 0, len(specs))
	postAges := make(map[int64]time.Duration, len(specs))
	postViews := make(map[int64]int, len(specs))

	for _, sp := range specs {
		author := users[sp.author]
		var created *model.Post

		if sp.repostOf != "" {
			target := postsByKey[sp.repostOf]
			if target == nil {
				return fmt.Errorf("missing repost target %q", sp.repostOf)
			}
			created, err = application.Tweetypie.Repost(ctx, author.ID, target.ID)
			if err != nil {
				return fmt.Errorf("repost %s: %w", sp.key, err)
			}
		} else {
			if n := tweetypie.CountGraphemes(sp.body); n > cfg.PostMaxChars {
				return fmt.Errorf("seed post %s exceeds %d chars (%d)", sp.key, cfg.PostMaxChars, n)
			}
			in := tweetypie.CreatePostInput{
				Body:     sp.body,
				MediaIDs: sp.mediaIDs,
			}
			if sp.replyTo != "" {
				parent := postsByKey[sp.replyTo]
				if parent == nil {
					return fmt.Errorf("missing reply target %q", sp.replyTo)
				}
				in.InReplyToPostID = model.Int64Ptr(parent.ID)
			}
			if sp.quoteOf != "" {
				quoted := postsByKey[sp.quoteOf]
				if quoted == nil {
					return fmt.Errorf("missing quote target %q", sp.quoteOf)
				}
				in.QuoteOfID = model.Int64Ptr(quoted.ID)
			}
			created, err = application.Tweetypie.CreatePost(ctx, author.ID, in)
			if err != nil {
				return fmt.Errorf("create post %s: %w", sp.key, err)
			}
		}

		postsByKey[sp.key] = created
		allPostIDs = append(allPostIDs, created.ID)
		postAges[created.ID] = sp.ageOffset
		postViews[created.ID] = sp.views

		// Ensure strictly distinct millisecond timestamps between Snowflake IDs.
		time.Sleep(2 * time.Millisecond)
	}
	log.Printf("Created %d chronological posts (incl. 3-reply thread, 2 quotes, 3 reposts, and 1/2/4-image grids)", len(specs))

	// 5. Realistic likes (generates LIKE notifications for @ada and populates @ada's Likes tab).
	likePairs := [][2]string{
		// Likes on @ada's posts
		{"linus", "p08"},
		{"karen", "p08"},
		{"diego", "p08"},
		{"maya", "p08"},
		{"claire", "p08"},
		{"ren", "p08"},
		{"linus", "thread_root"},
		{"karen", "thread_root"},
		{"samir", "thread_root"},
		{"linus", "p32_launch"},
		{"karen", "p32_launch"},
		{"diego", "p32_launch"},
		{"maya", "p32_launch"},
		{"samir", "p32_launch"},
		{"claire", "p32_launch"},
		{"ren", "p32_launch"},
		// @ada's likes (populates @ada's Likes tab)
		{"ada", "p01"},
		{"ada", "p02"},
		{"ada", "p18_sunset"},
		{"ada", "p23_bench"},
		{"ada", "p25_hardware_2img"},
		{"ada", "p27_grid_4img"},
		{"ada", "p30"},
		// Cohort likes across the feed
		{"karen", "p05"},
		{"karen", "p23_bench"},
		{"karen", "p26_quote_ada"},
		{"linus", "p01"},
		{"linus", "p13"},
		{"linus", "p20"},
		{"linus", "p25_hardware_2img"},
		{"diego", "p03"},
		{"diego", "p18_sunset"},
		{"diego", "p28_quote_diego"},
		{"diego", "p31"},
		{"maya", "p02"},
		{"maya", "p18_sunset"},
		{"maya", "p27_grid_4img"},
		{"samir", "p07"},
		{"samir", "p23_bench"},
		{"samir", "p27_grid_4img"},
		{"claire", "p02"},
		{"claire", "p21_transit"},
		{"claire", "p27_grid_4img"},
		{"ren", "p01"},
		{"ren", "p23_bench"},
		{"ren", "p30"},
	}

	for _, lp := range likePairs {
		u := users[lp[0]]
		p := postsByKey[lp[1]]
		if _, _, err := application.Engagement.Like(ctx, u.ID, p.ID); err != nil {
			return fmt.Errorf("like @%s -> %s: %w", lp[0], lp[1], err)
		}
	}

	// 6. Bookmarks for @ada and cohort so /bookmarks is immediately rich.
	bookmarkPairs := [][2]string{
		{"ada", "p01"},
		{"ada", "p18_sunset"},
		{"ada", "p25_hardware_2img"},
		{"ada", "p27_grid_4img"},
		{"ada", "p30"},
		{"linus", "p09"},
		{"karen", "p20"},
		{"diego", "p18_sunset"},
	}
	for _, bp := range bookmarkPairs {
		u := users[bp[0]]
		p := postsByKey[bp[1]]
		if _, _, err := application.Engagement.Bookmark(ctx, u.ID, p.ID); err != nil {
			return fmt.Errorf("bookmark @%s -> %s: %w", bp[0], bp[1], err)
		}
	}

	// 7. Record realistic plain view counts via Redis Lua deduplication + flush to Postgres.
	maxViews := 0
	for _, v := range postViews {
		if v > maxViews {
			maxViews = v
		}
	}
	for viewerIdx := 1; viewerIdx <= maxViews; viewerIdx++ {
		batch := make([]int64, 0, len(allPostIDs))
		for _, pid := range allPostIDs {
			if viewerIdx <= postViews[pid] {
				batch = append(batch, pid)
			}
		}
		if len(batch) == 0 {
			continue
		}
		viewerKey := fmt.Sprintf("seed:v:%d", viewerIdx)
		if _, err := application.Engagement.RecordViews(ctx, batch, viewerKey); err != nil {
			return fmt.Errorf("record views for %s: %w", viewerKey, err)
		}
	}
	flushedViews, err := application.Engagement.FlushViews(ctx)
	if err != nil {
		return fmt.Errorf("flush seeded views: %w", err)
	}
	log.Printf("Recorded and flushed %d plain views to PostgreSQL", flushedViews)

	// 8. Apply staggered chronological timestamps over the last 6 hours while preserving
	// exact Snowflake ID order, and refresh cached post rows in Redis.
	now := time.Now().UTC()
	for _, pid := range allPostIDs {
		ts := now.Add(-postAges[pid])
		if _, err := application.DB.Exec(ctx, `UPDATE posts SET created_at = $1 WHERE id = $2`, ts, pid); err != nil {
			return fmt.Errorf("backdate post %d: %w", pid, err)
		}
		if _, err := application.DB.Exec(ctx, `UPDATE post_hashtags SET created_at = $1 WHERE post_id = $2`, ts, pid); err != nil {
			return fmt.Errorf("backdate post_hashtags %d: %w", pid, err)
		}
	}
	// Stagger @ada's notifications across the last 3 hours so the inbox reads naturally.
	if err := staggerNotifications(ctx, application, users["ada"].ID, now); err != nil {
		return err
	}
	application.Tweetypie.InvalidatePostCache(ctx, allPostIDs...)

	// 9. Drain async fan-out queue cleanly & warm caches so Redis + Postgres are 100% hot.
	// Note: warm timelines & active tags before App.Close drains workers.
	// Wait briefly for in-flight fanout workers on our 32 seeded posts before warming checks.
	time.Sleep(150 * time.Millisecond)

	adaID := users["ada"].ID
	if _, err := application.Timeline.GetLatestTimeline(ctx, &adaID, 0, 20); err != nil {
		return fmt.Errorf("warm latest timeline: %w", err)
	}
	if _, err := application.Timeline.GetFollowingTimeline(ctx, adaID, 0, 20); err != nil {
		return fmt.Errorf("warm following timeline: %w", err)
	}
	tags, err := application.Earlybird.GetActiveTags(ctx, 10)
	if err != nil {
		return fmt.Errorf("warm active tags: %w", err)
	}
	unread, err := application.Notifications.UnreadCount(ctx, adaID)
	if err != nil {
		return fmt.Errorf("check @ada unread notifications: %w", err)
	}

	log.Printf(
		"Seed complete: %d users, %d posts, %d active tags, %d unread notifications for @ada (login: ada / %s)",
		len(users), len(allPostIDs), len(tags), unread, demoPassword,
	)
	return nil
}

func resetAll(ctx context.Context, application *app.App) error {
	_, err := application.DB.Exec(ctx, `
		TRUNCATE TABLE
			notifications,
			post_mentions,
			post_hashtags,
			bookmarks,
			likes,
			flock_edges,
			post_media,
			media,
			posts,
			sessions,
			users
		CASCADE
	`)
	if err != nil {
		return fmt.Errorf("truncate tables: %w", err)
	}

	if err := application.Redis.FlushDB(ctx).Err(); err != nil {
		return fmt.Errorf("flush redis: %w", err)
	}

	mediaDir := application.Media.MediaDir()
	entries, err := os.ReadDir(mediaDir)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read media dir %q: %w", mediaDir, err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		switch ext {
		case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg":
			_ = os.Remove(filepath.Join(mediaDir, entry.Name()))
		}
	}
	return nil
}

func staggerNotifications(ctx context.Context, application *app.App, recipientID int64, now time.Time) error {
	rows, err := application.DB.Query(ctx, `
		SELECT id FROM notifications WHERE recipient_id = $1 ORDER BY id DESC
	`, recipientID)
	if err != nil {
		return fmt.Errorf("query notifications for stagger: %w", err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	for i, id := range ids {
		age := time.Duration(3+i*7) * time.Minute
		if _, err := application.DB.Exec(ctx, `UPDATE notifications SET created_at = $1 WHERE id = $2`, now.Add(-age), id); err != nil {
			return fmt.Errorf("backdate notification %d: %w", id, err)
		}
	}
	return nil
}

func saveArtwork(ctx context.Context, application *app.App, ownerID int64, pngBytes []byte, altText string) (*model.Media, error) {
	m, err := application.Media.SaveGeneratedPNG(ctx, ownerID, pngBytes, altText)
	if err != nil {
		return nil, fmt.Errorf("save generated artwork (%s): %w", altText, err)
	}
	return m, nil
}

// ============================================================================
// 100% Local Procedural PNG Generators (stdlib image + image/png only)
// ============================================================================

func encodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func lerpColor(a, b color.RGBA, t float64) color.RGBA {
	t = clamp01(t)
	return color.RGBA{
		R: uint8(math.Round(float64(a.R)*(1-t) + float64(b.R)*t)),
		G: uint8(math.Round(float64(a.G)*(1-t) + float64(b.G)*t)),
		B: uint8(math.Round(float64(a.B)*(1-t) + float64(b.B)*t)),
		A: uint8(math.Round(float64(a.A)*(1-t) + float64(b.A)*t)),
	}
}

func blendPixel(img *image.RGBA, x, y int, src color.RGBA) {
	if !image.Pt(x, y).In(img.Bounds()) || src.A == 0 {
		return
	}
	if src.A == 255 {
		img.SetRGBA(x, y, src)
		return
	}
	dst := img.RGBAAt(x, y)
	sa := float64(src.A) / 255.0
	inv := 1.0 - sa
	img.SetRGBA(x, y, color.RGBA{
		R: uint8(math.Round(float64(src.R)*sa + float64(dst.R)*inv)),
		G: uint8(math.Round(float64(src.G)*sa + float64(dst.G)*inv)),
		B: uint8(math.Round(float64(src.B)*sa + float64(dst.B)*inv)),
		A: 255,
	})
}

func fillRectAlpha(img *image.RGBA, x0, y0, x1, y1 int, c color.RGBA) {
	b := img.Bounds()
	if x0 < b.Min.X {
		x0 = b.Min.X
	}
	if y0 < b.Min.Y {
		y0 = b.Min.Y
	}
	if x1 > b.Max.X {
		x1 = b.Max.X
	}
	if y1 > b.Max.Y {
		y1 = b.Max.Y
	}
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			blendPixel(img, x, y, c)
		}
	}
}

func fillCircleAA(img *image.RGBA, cx, cy, r float64, c color.RGBA) {
	minX := int(math.Floor(cx - r - 2))
	maxX := int(math.Ceil(cx + r + 2))
	minY := int(math.Floor(cy - r - 2))
	maxY := int(math.Ceil(cy + r + 2))
	for y := minY; y <= maxY; y++ {
		for x := minX; x <= maxX; x++ {
			d := math.Hypot(float64(x)+0.5-cx, float64(y)+0.5-cy)
			cov := clamp01(r + 0.75 - d)
			if cov > 0 {
				px := c
				px.A = uint8(math.Round(float64(c.A) * cov))
				blendPixel(img, x, y, px)
			}
		}
	}
}

func drawRingAA(img *image.RGBA, cx, cy, r, thickness float64, c color.RGBA) {
	half := thickness / 2.0
	outer := r + half
	minX := int(math.Floor(cx - outer - 2))
	maxX := int(math.Ceil(cx + outer + 2))
	minY := int(math.Floor(cy - outer - 2))
	maxY := int(math.Ceil(cy + outer + 2))
	for y := minY; y <= maxY; y++ {
		for x := minX; x <= maxX; x++ {
			d := math.Abs(math.Hypot(float64(x)+0.5-cx, float64(y)+0.5-cy) - r)
			cov := clamp01(half + 0.75 - d)
			if cov > 0 {
				px := c
				px.A = uint8(math.Round(float64(c.A) * cov))
				blendPixel(img, x, y, px)
			}
		}
	}
}

func distPointSegment(px, py, x0, y0, x1, y1 float64) float64 {
	dx, dy := x1-x0, y1-y0
	l2 := dx*dx + dy*dy
	if l2 == 0 {
		return math.Hypot(px-x0, py-y0)
	}
	t := clamp01(((px-x0)*dx + (py-y0)*dy) / l2)
	return math.Hypot(px-(x0+t*dx), py-(y0+t*dy))
}

func drawLineAA(img *image.RGBA, x0, y0, x1, y1, thickness float64, c color.RGBA) {
	half := thickness / 2.0
	pad := int(math.Ceil(half + 2))
	minX := int(math.Floor(math.Min(x0, x1))) - pad
	maxX := int(math.Ceil(math.Max(x0, x1))) + pad
	minY := int(math.Floor(math.Min(y0, y1))) - pad
	maxY := int(math.Ceil(math.Max(y0, y1))) + pad
	b := img.Bounds()
	if minX < b.Min.X {
		minX = b.Min.X
	}
	if maxX >= b.Max.X {
		maxX = b.Max.X - 1
	}
	if minY < b.Min.Y {
		minY = b.Min.Y
	}
	if maxY >= b.Max.Y {
		maxY = b.Max.Y - 1
	}
	for y := minY; y <= maxY; y++ {
		for x := minX; x <= maxX; x++ {
			d := distPointSegment(float64(x)+0.5, float64(y)+0.5, x0, y0, x1, y1)
			cov := clamp01(half + 0.75 - d)
			if cov > 0 {
				px := c
				px.A = uint8(math.Round(float64(c.A) * cov))
				blendPixel(img, x, y, px)
			}
		}
	}
}

// renderAvatarPNG renders a crisp Swiss/Bauhaus geometric avatar (256x256).
func renderAvatarPNG(size int, acc seedAccount) ([]byte, error) {
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	fSize := float64(size)

	// Diagonal gradient background
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			t := (float64(x)*0.55 + float64(y)*0.45) / fSize
			bg := lerpColor(acc.BgDark, lerpColor(acc.BgDark, acc.AccentA, 0.28), t)
			img.SetRGBA(x, y, bg)
		}
	}

	cx, cy := fSize*0.5, fSize*0.5
	whiteSoft := color.RGBA{245, 248, 250, 220}

	switch acc.Pattern % 8 {
	case 0: // Concentric analytical rings (@ada)
		drawRingAA(img, cx, cy, fSize*0.36, 10, acc.AccentA)
		drawRingAA(img, cx, cy, fSize*0.23, 8, acc.AccentB)
		fillCircleAA(img, cx, cy, fSize*0.10, whiteSoft)
		drawLineAA(img, cx-fSize*0.36, cy, cx+fSize*0.36, cy, 4, color.RGBA{255, 255, 255, 90})
	case 1: // Modular kernel grid (@linus)
		for row := 0; row < 3; row++ {
			for col := 0; col < 3; col++ {
				x0 := 46 + col*58
				y0 := 46 + row*58
				c := acc.AccentA
				if (row+col)%2 == 0 {
					c = acc.AccentB
				}
				if row == 1 && col == 1 {
					c = whiteSoft
				}
				fillRectAlpha(img, x0, y0, x0+44, y0+44, c)
			}
		}
	case 2: // B-tree layered discs (@karen)
		drawLineAA(img, cx, 72, 74, 174, 8, color.RGBA{255, 255, 255, 110})
		drawLineAA(img, cx, 72, 182, 174, 8, color.RGBA{255, 255, 255, 110})
		fillCircleAA(img, cx, 72, 30, acc.AccentA)
		fillCircleAA(img, 74, 174, 26, acc.AccentB)
		fillCircleAA(img, 182, 174, 26, acc.AccentB)
		fillCircleAA(img, cx, 72, 11, whiteSoft)
	case 3: // Swiss diagonal slash + disc (@diego)
		fillCircleAA(img, cx+18, cy-16, 62, acc.AccentA)
		drawLineAA(img, 42, 212, 212, 42, 22, whiteSoft)
		fillCircleAA(img, 78, 176, 22, acc.AccentB)
	case 4: // Metro transit junction (@maya)
		drawLineAA(img, 36, 176, 132, 80, 16, acc.AccentA)
		drawLineAA(img, 132, 80, 224, 80, 16, acc.AccentA)
		drawLineAA(img, 36, 92, 148, 204, 16, acc.AccentB)
		drawLineAA(img, 148, 204, 224, 204, 16, acc.AccentB)
		fillCircleAA(img, 132, 80, 16, whiteSoft)
		drawRingAA(img, 132, 80, 16, 5, acc.BgDark)
		fillCircleAA(img, 102, 110, 13, whiteSoft)
	case 5: // Copper PCB trace + pads (@samir)
		drawLineAA(img, 48, 188, 112, 124, 10, acc.AccentA)
		drawLineAA(img, 112, 124, 204, 124, 10, acc.AccentA)
		drawLineAA(img, 64, 72, 136, 72, 10, acc.AccentB)
		drawLineAA(img, 136, 72, 184, 120, 10, acc.AccentB)
		for _, pt := range [][2]float64{{48, 188}, {204, 124}, {64, 72}} {
			fillCircleAA(img, pt[0], pt[1], 18, acc.AccentB)
			fillCircleAA(img, pt[0], pt[1], 8, acc.BgDark)
		}
	case 6: // Horizon disc & minimalist landscape (@claire)
		fillCircleAA(img, cx, cy-18, 56, acc.AccentB)
		fillRectAlpha(img, 0, int(cy+14), size, size, color.RGBA{22, 14, 26, 235})
		drawLineAA(img, 34, cy+14, fSize-34, cy+14, 4, acc.AccentA)
		drawLineAA(img, 64, cy+38, fSize-64, cy+38, 3, color.RGBA{244, 114, 182, 150})
		drawLineAA(img, 92, cy+58, fSize-92, cy+58, 2.5, color.RGBA{251, 146, 60, 120})
	default: // Frequency vertical bars (@ren)
		heights := []int{64, 122, 164, 108, 146, 84}
		for i, h := range heights {
			x0 := 42 + i*30
			y0 := (size - h) / 2
			c := acc.AccentA
			if i%2 == 1 {
				c = acc.AccentB
			}
			fillRectAlpha(img, x0, y0, x0+18, y0+h, c)
		}
	}

	return encodePNG(img)
}

// renderBannerPNG renders a clean 1200x400 editorial header banner.
func renderBannerPNG(w, h int, acc seedAccount) ([]byte, error) {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	fw, fh := float64(w), float64(h)

	endCol := lerpColor(acc.BgDark, acc.AccentA, 0.25)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			t := clamp01(float64(x)/fw*0.7 + float64(y)/fh*0.3)
			img.SetRGBA(x, y, lerpColor(acc.BgDark, endCol, t))
		}
	}

	// Subtle architectural grid lines
	gridCol := color.RGBA{255, 255, 255, 16}
	for x := 80; x < w; x += 80 {
		fillRectAlpha(img, x, 0, x+1, h, gridCol)
	}
	for y := 80; y < h; y += 80 {
		fillRectAlpha(img, 0, y, w, y+1, gridCol)
	}

	// Distinct flowing waveform / geometric accent per account
	phase := float64(acc.Pattern) * 0.85
	freq := 2.0 + float64(acc.Pattern%3)*0.6
	for x := 0; x < w-2; x += 2 {
		t0 := float64(x) / fw
		t1 := float64(x+2) / fw
		y0 := fh*0.56 + math.Sin(t0*math.Pi*freq+phase)*fh*0.18 + math.Cos(t0*math.Pi*4.0-phase)*fh*0.06
		y1 := fh*0.56 + math.Sin(t1*math.Pi*freq+phase)*fh*0.18 + math.Cos(t1*math.Pi*4.0-phase)*fh*0.06
		drawLineAA(img, float64(x), y0, float64(x+2), y1, 4.0, color.RGBA{acc.AccentA.R, acc.AccentA.G, acc.AccentA.B, 175})
		drawLineAA(img, float64(x), y0-28, float64(x+2), y1-28, 2.0, color.RGBA{acc.AccentB.R, acc.AccentB.G, acc.AccentB.B, 110})
	}

	// Subtle focal ring on the right third
	drawRingAA(img, fw*0.82, fh*0.42, 110, 3, color.RGBA{acc.AccentB.R, acc.AccentB.G, acc.AccentB.B, 90})
	fillCircleAA(img, fw*0.82, fh*0.42, 14, color.RGBA{acc.AccentA.R, acc.AccentA.G, acc.AccentA.B, 180})

	return encodePNG(img)
}

// renderAlpineSunsetPNG generates a serene layered mountain dusk artwork (1-image hero post).
func renderAlpineSunsetPNG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	fw, fh := float64(w), float64(h)
	horizon := int(fh * 0.68)

	skyTop := color.RGBA{18, 24, 58, 255}
	skyMid := color.RGBA{98, 49, 102, 255}
	skyWarm := color.RGBA{234, 104, 84, 255}
	skyGold := color.RGBA{252, 196, 114, 255}

	for y := 0; y < horizon; y++ {
		t := float64(y) / float64(horizon)
		var c color.RGBA
		switch {
		case t < 0.42:
			c = lerpColor(skyTop, skyMid, t/0.42)
		case t < 0.78:
			c = lerpColor(skyMid, skyWarm, (t-0.42)/0.36)
		default:
			c = lerpColor(skyWarm, skyGold, (t-0.78)/0.22)
		}
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}

	// Glowing sun disc
	sunX, sunY := fw*0.64, float64(horizon)-54
	fillCircleAA(img, sunX, sunY, 96, color.RGBA{255, 212, 142, 42})
	fillCircleAA(img, sunX, sunY, 64, color.RGBA{255, 224, 166, 85})
	fillCircleAA(img, sunX, sunY, 44, color.RGBA{255, 241, 206, 245})

	// Four atmospheric mountain ridgelines
	type ridge struct {
		baseY float64
		amp1  float64
		amp2  float64
		freq1 float64
		freq2 float64
		phase float64
		col   color.RGBA
	}
	ridges := []ridge{
		{fh * 0.46, 52, 22, 3.1, 7.4, 0.4, color.RGBA{76, 44, 88, 255}},
		{fh * 0.53, 46, 18, 2.5, 6.2, 1.9, color.RGBA{54, 34, 72, 255}},
		{fh * 0.59, 36, 15, 3.8, 9.0, 3.1, color.RGBA{34, 24, 54, 255}},
		{fh * 0.64, 24, 10, 2.2, 5.5, 4.7, color.RGBA{20, 17, 36, 255}},
	}
	for _, r := range ridges {
		for x := 0; x < w; x++ {
			nx := float64(x) / fw
			crest := r.baseY -
				math.Abs(math.Sin(nx*math.Pi*r.freq1+r.phase))*r.amp1 -
				math.Sin(nx*math.Pi*r.freq2+r.phase*1.7)*r.amp2
			startY := int(crest)
			if startY < 0 {
				startY = 0
			}
			for y := startY; y < horizon; y++ {
				img.SetRGBA(x, y, r.col)
			}
		}
	}

	// Calm reflective water below horizon
	waterTop := color.RGBA{28, 24, 48, 255}
	waterBot := color.RGBA{12, 16, 30, 255}
	for y := horizon; y < h; y++ {
		t := float64(y-horizon) / float64(h-horizon)
		base := lerpColor(waterTop, waterBot, t)
		for x := 0; x < w; x++ {
			c := base
			// Sun shimmer path on water
			dx := math.Abs(float64(x) - sunX)
			shimmerWidth := 34.0 + t*78.0
			if dx < shimmerWidth {
				ripple := 0.5 + 0.5*math.Sin(float64(y)*0.55+math.Sin(float64(x)*0.08)*2.0)
				strength := (1.0 - dx/shimmerWidth) * (1.0 - t*0.55) * ripple * 0.72
				c = lerpColor(c, color.RGBA{255, 210, 148, 255}, strength)
			}
			img.SetRGBA(x, y, c)
		}
	}

	data, _ := encodePNG(img)
	return data
}

// renderOscilloscopePNG generates a dark phosphor dual-channel oscilloscope image.
func renderOscilloscopePNG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	bg := color.RGBA{9, 14, 20, 255}
	fillRectAlpha(img, 0, 0, w, h, bg)

	// 10x6 graticule grid
	gridMinor := color.RGBA{34, 54, 68, 255}
	gridAxis := color.RGBA{56, 86, 104, 255}
	padX, padY := 48, 40
	gw, gh := w-2*padX, h-2*padY

	for i := 0; i <= 10; i++ {
		x := padX + i*gw/10
		c := gridMinor
		if i == 5 {
			c = gridAxis
		}
		fillRectAlpha(img, x, padY, x+1, padY+gh, c)
	}
	for j := 0; j <= 6; j++ {
		y := padY + j*gh/6
		c := gridMinor
		if j == 3 {
			c = gridAxis
		}
		fillRectAlpha(img, padX, y, padX+gw, y+1, c)
	}

	// Channel 1: Damped harmonic cyan sine wave with phosphor glow
	ch1Glow := color.RGBA{34, 211, 238, 65}
	ch1Core := color.RGBA{103, 232, 249, 255}
	baseY1 := float64(padY) + float64(gh)*0.35
	prevX, prevY := float64(padX), baseY1
	for i := 1; i <= gw; i += 2 {
		t := float64(i) / float64(gw)
		env := math.Exp(-1.35 * t)
		y := baseY1 - math.Sin(t*math.Pi*12.0)*float64(gh)*0.24*env
		x := float64(padX + i)
		drawLineAA(img, prevX, prevY, x, y, 8.0, ch1Glow)
		drawLineAA(img, prevX, prevY, x, y, 2.6, ch1Core)
		prevX, prevY = x, y
	}

	// Channel 2: Clean amber clock square wave
	ch2Glow := color.RGBA{245, 158, 11, 60}
	ch2Core := color.RGBA{252, 211, 77, 255}
	highY := float64(padY) + float64(gh)*0.68
	lowY := float64(padY) + float64(gh)*0.84
	periods := 6
	stepW := float64(gw) / float64(periods*2)
	for s := 0; s < periods*2; s++ {
		x0 := float64(padX) + float64(s)*stepW
		x1 := x0 + stepW
		y := highY
		if s%2 == 1 {
			y = lowY
		}
		drawLineAA(img, x0, y, x1, y, 7.0, ch2Glow)
		drawLineAA(img, x0, y, x1, y, 2.4, ch2Core)
		if s < periods*2-1 {
			nextY := lowY
			if s%2 == 1 {
				nextY = highY
			}
			drawLineAA(img, x1, y, x1, nextY, 7.0, ch2Glow)
			drawLineAA(img, x1, y, x1, nextY, 2.4, ch2Core)
		}
	}

	data, _ := encodePNG(img)
	return data
}

// renderCircuitTracePNG generates a dark minimalist PCB copper-trace artwork.
func renderCircuitTracePNG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	bg := color.RGBA{11, 24, 21, 255}
	fillRectAlpha(img, 0, 0, w, h, bg)

	// Subtle PCB silkscreen dot grid
	for y := 24; y < h; y += 32 {
		for x := 24; x < w; x += 32 {
			fillRectAlpha(img, x, y, x+2, y+2, color.RGBA{34, 66, 58, 255})
		}
	}

	// Central QFN IC package outline
	cx, cy := w/2, h/2
	fillRectAlpha(img, cx-92, cy-76, cx+92, cy+76, color.RGBA{19, 36, 32, 255})
	silk := color.RGBA{148, 196, 182, 200}
	fillRectAlpha(img, cx-92, cy-76, cx+92, cy-73, silk)
	fillRectAlpha(img, cx-92, cy+73, cx+92, cy+76, silk)
	fillRectAlpha(img, cx-92, cy-76, cx-89, cy+76, silk)
	fillRectAlpha(img, cx+89, cy-76, cx+92, cy+76, silk)
	fillCircleAA(img, float64(cx-72), float64(cy-56), 6, silk)

	// 45-degree routed copper bus traces + gold vias
	copperA := color.RGBA{217, 138, 62, 240}
	copperB := color.RGBA{45, 198, 168, 220}
	gold := color.RGBA{245, 198, 92, 255}

	for i := 0; i < 6; i++ {
		off := float64(i-2) * 20
		// Left bus
		drawLineAA(img, float64(cx-92), float64(cy)+off, float64(cx-190), float64(cy)+off, 4.5, copperA)
		drawLineAA(img, float64(cx-190), float64(cy)+off, float64(cx-260), float64(cy)+off-55, 4.5, copperA)
		drawLineAA(img, float64(cx-260), float64(cy)+off-55, 64, float64(cy)+off-55, 4.5, copperA)
		fillCircleAA(img, 64, float64(cy)+off-55, 10, gold)
		fillCircleAA(img, 64, float64(cy)+off-55, 4.5, bg)

		// Right bus
		drawLineAA(img, float64(cx+92), float64(cy)+off, float64(cx+180), float64(cy)+off, 4.5, copperB)
		drawLineAA(img, float64(cx+180), float64(cy)+off, float64(cx+255), float64(cy)+off+52, 4.5, copperB)
		drawLineAA(img, float64(cx+255), float64(cy)+off+52, float64(w-64), float64(cy)+off+52, 4.5, copperB)
		fillCircleAA(img, float64(w-64), float64(cy)+off+52, 10, gold)
		fillCircleAA(img, float64(w-64), float64(cy)+off+52, 4.5, bg)
	}

	data, _ := encodePNG(img)
	return data
}

// renderLatencyChartPNG generates a dark Swiss-editorial telemetry bar & percentile chart.
func renderLatencyChartPNG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	bg := color.RGBA{10, 13, 18, 255}
	fillRectAlpha(img, 0, 0, w, h, bg)

	padL, padR, padT, padB := 72, 56, 64, 72
	chartW := w - padL - padR
	chartH := h - padT - padB

	// Horizontal reference rules
	for i := 0; i <= 5; i++ {
		y := padT + i*chartH/5
		fillRectAlpha(img, padL, y, padL+chartW, y+1, color.RGBA{36, 44, 56, 255})
	}

	// Latency distribution bars (sub-ms tail profile)
	vals := []float64{
		0.14, 0.28, 0.56, 0.88, 0.96, 0.82, 0.64, 0.48,
		0.36, 0.29, 0.23, 0.19, 0.15, 0.12, 0.09, 0.07,
		0.05, 0.04, 0.03, 0.025, 0.02, 0.015,
	}
	barStep := float64(chartW) / float64(len(vals))
	barW := int(barStep * 0.68)
	for i, v := range vals {
		x0 := padL + int(float64(i)*barStep+barStep*0.16)
		bh := int(v * float64(chartH-12))
		y0 := padT + chartH - bh
		c := color.RGBA{29, 155, 240, 235}
		if i == 4 {
			c = color.RGBA{125, 211, 252, 255} // p50 peak
		} else if i == 11 {
			c = color.RGBA{16, 185, 129, 245} // p95 marker
		} else if i == 16 {
			c = color.RGBA{245, 158, 11, 245} // p99 marker
		}
		fillRectAlpha(img, x0, y0, x0+barW, padT+chartH, c)
	}

	// Smooth CDF curve overlay
	prevX := float64(padL)
	prevY := float64(padT + chartH)
	for i := 1; i <= 60; i++ {
		t := float64(i) / 60.0
		cdf := 1.0 - math.Exp(-4.8*t)
		x := float64(padL) + t*float64(chartW)
		y := float64(padT+chartH) - cdf*float64(chartH)*0.92
		drawLineAA(img, prevX, prevY, x, y, 3.0, color.RGBA{241, 245, 249, 210})
		prevX, prevY = x, y
	}

	// Highlighted percentile markers on CDF
	for _, m := range []struct {
		t float64
		c color.RGBA
	}{
		{0.18, color.RGBA{125, 211, 252, 255}},
		{0.52, color.RGBA{16, 185, 129, 255}},
		{0.76, color.RGBA{245, 158, 11, 255}},
	} {
		cdf := 1.0 - math.Exp(-4.8*m.t)
		x := float64(padL) + m.t*float64(chartW)
		y := float64(padT+chartH) - cdf*float64(chartH)*0.92
		fillCircleAA(img, x, y, 8, m.c)
		fillCircleAA(img, x, y, 3.5, bg)
	}

	data, _ := encodePNG(img)
	return data
}

// renderBrutalistArchPNG generates a minimalist sunlit concrete architecture study.
func renderBrutalistArchPNG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	skyTop := color.RGBA{34, 62, 98, 255}
	skyBot := color.RGBA{142, 180, 212, 255}
	for y := 0; y < h; y++ {
		c := lerpColor(skyTop, skyBot, float64(y)/float64(h))
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}

	// Concrete architectural volumes with warm sunlit face & cool shadow face
	sunlit := color.RGBA{226, 222, 214, 255}
	midGrey := color.RGBA{154, 158, 166, 255}
	deepShadow := color.RGBA{58, 64, 76, 255}

	// Main right monolith
	fillRectAlpha(img, 360, 96, w, h, sunlit)
	// Angled roof shadow plane
	for y := 96; y < h; y++ {
		for x := 140; x < 360; x++ {
			if float64(y) > 96+float64(360-x)*0.55 {
				img.SetRGBA(x, y, midGrey)
			}
		}
	}
	// Deep brutalist recessed window bays
	for row := 0; row < 4; row++ {
		for col := 0; col < 3; col++ {
			x0 := 412 + col*114
			y0 := 152 + row*104
			fillRectAlpha(img, x0, y0, x0+78, y0+66, deepShadow)
			fillRectAlpha(img, x0+64, y0, x0+78, y0+66, color.RGBA{32, 37, 46, 255})
		}
	}
	// Foreground cantilevered dark concrete ledge
	fillRectAlpha(img, 0, 448, 430, h, color.RGBA{42, 47, 56, 255})
	fillRectAlpha(img, 0, 448, 430, 462, color.RGBA{186, 184, 178, 255})

	data, _ := encodePNG(img)
	return data
}

// renderBauhausGridPNG generates a crisp Swiss modular geometric composition.
func renderBauhausGridPNG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	cream := color.RGBA{244, 240, 230, 255}
	ink := color.RGBA{20, 22, 26, 255}
	crimson := color.RGBA{214, 54, 48, 255}
	cobalt := color.RGBA{28, 92, 178, 255}
	ochre := color.RGBA{234, 174, 34, 255}

	fillRectAlpha(img, 0, 0, w, h, cream)

	// Modular grid hairlines
	for x := 80; x < w; x += 80 {
		fillRectAlpha(img, x, 0, x+1, h, color.RGBA{20, 22, 26, 28})
	}
	for y := 75; y < h; y += 75 {
		fillRectAlpha(img, 0, y, w, y+1, color.RGBA{20, 22, 26, 28})
	}

	// Primary geometric planes
	fillRectAlpha(img, 80, 75, 320, 300, crimson)
	fillRectAlpha(img, 320, 300, 640, 525, ink)
	fillRectAlpha(img, 560, 75, 720, 225, ochre)
	fillCircleAA(img, 480, 260, 128, cobalt)
	fillCircleAA(img, 480, 260, 54, cream)
	drawLineAA(img, 80, 525, 720, 75, 10, ink)
	fillRectAlpha(img, 80, 375, 240, 450, ochre)

	data, _ := encodePNG(img)
	return data
}

// renderTransitDiagramPNG generates a clean 45-degree schematic metro map artwork.
func renderTransitDiagramPNG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	bg := color.RGBA{247, 248, 250, 255}
	fillRectAlpha(img, 0, 0, w, h, bg)

	// Faint map coordinate grid
	for x := 64; x < w; x += 64 {
		fillRectAlpha(img, x, 0, x+1, h, color.RGBA{226, 232, 240, 255})
	}
	for y := 64; y < h; y += 64 {
		fillRectAlpha(img, 0, y, w, y+1, color.RGBA{226, 232, 240, 255})
	}

	// Metro lines
	redLine := color.RGBA{220, 38, 38, 255}
	blueLine := color.RGBA{29, 155, 240, 255}
	greenLine := color.RGBA{16, 163, 106, 255}
	amberLine := color.RGBA{234, 156, 18, 255}

	// Red line (vertical + 45 deg diagonal)
	drawLineAA(img, 240, 60, 240, 280, 14, redLine)
	drawLineAA(img, 240, 280, 440, 480, 14, redLine)
	drawLineAA(img, 440, 480, 440, 560, 14, redLine)

	// Blue line (horizontal loop)
	drawLineAA(img, 70, 280, 560, 280, 14, blueLine)
	drawLineAA(img, 560, 280, 700, 140, 14, blueLine)

	// Green line
	drawLineAA(img, 110, 490, 320, 280, 14, greenLine)
	drawLineAA(img, 320, 280, 320, 140, 14, greenLine)
	drawLineAA(img, 320, 140, 660, 140, 14, greenLine)

	// Amber line
	drawLineAA(img, 560, 520, 560, 280, 14, amberLine)
	drawLineAA(img, 560, 280, 420, 140, 14, amberLine)

	// Station circles + central interchange rings
	ink := color.RGBA{15, 23, 42, 255}
	white := color.RGBA{255, 255, 255, 255}
	stations := [][2]float64{
		{240, 110}, {240, 195}, {140, 280}, {450, 280},
		{440, 480}, {180, 420}, {480, 140}, {630, 210}, {560, 420},
	}
	for _, st := range stations {
		fillCircleAA(img, st[0], st[1], 10, white)
		drawRingAA(img, st[0], st[1], 10, 3.5, ink)
	}
	interchanges := [][2]float64{
		{240, 280}, {320, 280}, {560, 280}, {420, 140}, {320, 140},
	}
	for _, ic := range interchanges {
		fillCircleAA(img, ic[0], ic[1], 16, white)
		drawRingAA(img, ic[0], ic[1], 16, 5.0, ink)
	}

	data, _ := encodePNG(img)
	return data
}

// renderMonochromePosterPNG generates a crisp monochrome + cyan graphic poster study.
func renderMonochromePosterPNG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	bg := color.RGBA{14, 16, 20, 255}
	fillRectAlpha(img, 0, 0, w, h, bg)

	// Rhythmic vertical frequency stripes
	for i := 0; i < 28; i++ {
		x := 64 + i*24
		t := float64(i) / 27.0
		barH := int(120 + math.Sin(t*math.Pi*2.4)*140 + math.Cos(t*math.Pi*5.0)*48)
		if barH < 40 {
			barH = 40
		}
		y0 := (h - barH) / 2
		shade := uint8(120 + int(115*math.Sin(t*math.Pi)))
		c := color.RGBA{shade, shade, shade + 6, 255}
		if i == 17 {
			c = color.RGBA{29, 155, 240, 255}
		}
		fillRectAlpha(img, x, y0, x+12, y0+barH, c)
	}

	// Crisp electric cyan horizon rule
	fillRectAlpha(img, 64, h/2-2, w-64, h/2+2, color.RGBA{29, 155, 240, 235})

	data, _ := encodePNG(img)
	return data
}
