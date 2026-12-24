package selfhost

import (
	"context"
	"crypto/tls"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/theesfeld/tersewire/internal/storage"
	webassets "github.com/theesfeld/tersewire/web"
)

// Exact Lua scripts from internal/engagement/views.go to guarantee 100% behavioral
// parity when running against the embedded in-process Redis engine.
var (
	engagementRecordViewScript = redis.NewScript(`
local dirtyKey = KEYS[1]
local viewer = ARGV[1]
local ttl = tonumber(ARGV[2])
local accepted = 0
for i = 3, #ARGV do
	local pid = ARGV[i]
	local dedupKey = "view:dedup:" .. pid .. ":" .. viewer
	if redis.call("SET", dedupKey, "1", "NX", "EX", ttl) then
		redis.call("HINCRBY", dirtyKey, pid, 1)
		accepted = accepted + 1
	end
end
return accepted
`)

	engagementRenameDirtyViewsScript = redis.NewScript(`
if redis.call("EXISTS", KEYS[1]) == 0 then
	return 0
end
redis.call("RENAME", KEYS[1], KEYS[2])
return 1
`)
)

func TestManagedRedisWithGoRedis(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	mr, err := StartRedis(ctx)
	if err != nil {
		t.Fatalf("StartRedis: %v", err)
	}
	defer func() {
		if closeErr := mr.Close(); closeErr != nil {
			t.Errorf("ManagedRedis.Close: %v", closeErr)
		}
	}()

	if !strings.HasPrefix(mr.URL(), "redis://127.0.0.1:") || !strings.HasSuffix(mr.URL(), "/0") {
		t.Fatalf("unexpected ManagedRedis URL: %q", mr.URL())
	}

	rdb, err := storage.NewRedisClient(ctx, mr.URL())
	if err != nil {
		t.Fatalf("storage.NewRedisClient(%q): %v", mr.URL(), err)
	}
	defer func() { _ = rdb.Close() }()

	// 1. SET NX EX + real-time wall-clock TTL expiration
	t.Run("SetNX_EX_and_ClockTTL", func(t *testing.T) {
		ok, err := rdb.SetNX(ctx, "dedup:key1", "1", 5*time.Second).Result()
		if err != nil || !ok {
			t.Fatalf("first SetNX = (%v, %v), want (true, nil)", ok, err)
		}
		ok2, err := rdb.SetNX(ctx, "dedup:key1", "2", 5*time.Second).Result()
		if err != nil || ok2 {
			t.Fatalf("second SetNX = (%v, %v), want (false, nil)", ok2, err)
		}
		val, err := rdb.Get(ctx, "dedup:key1").Result()
		if err != nil || val != "1" {
			t.Fatalf("Get = (%q, %v), want (\"1\", nil)", val, err)
		}
		ttl, err := rdb.TTL(ctx, "dedup:key1").Result()
		if err != nil || ttl <= 0 || ttl > 5*time.Second {
			t.Fatalf("TTL = (%v, %v), want (0, 5s]", ttl, err)
		}

		// Short sub-second TTL should expire via wall clock (ClockTTL enabled).
		okShort, err := rdb.SetNX(ctx, "ephemeral:short", "v", 150*time.Millisecond).Result()
		if err != nil || !okShort {
			t.Fatalf("short SetNX = (%v, %v), want (true, nil)", okShort, err)
		}
		time.Sleep(250 * time.Millisecond)
		if _, err := rdb.Get(ctx, "ephemeral:short").Result(); err != redis.Nil {
			t.Fatalf("expected redis.Nil after TTL expiration, got err=%v", err)
		}
	})

	// 2. HINCRBY & RENAME
	t.Run("HIncrBy_and_Rename", func(t *testing.T) {
		v1, err := rdb.HIncrBy(ctx, "counts:live", "post:10", 2).Result()
		if err != nil || v1 != 2 {
			t.Fatalf("HIncrBy 1 = (%d, %v), want (2, nil)", v1, err)
		}
		v2, err := rdb.HIncrBy(ctx, "counts:live", "post:10", 3).Result()
		if err != nil || v2 != 5 {
			t.Fatalf("HIncrBy 2 = (%d, %v), want (5, nil)", v2, err)
		}
		if _, err := rdb.HIncrBy(ctx, "counts:live", "post:20", 1).Result(); err != nil {
			t.Fatalf("HIncrBy 3: %v", err)
		}

		if err := rdb.Rename(ctx, "counts:live", "counts:flushing").Err(); err != nil {
			t.Fatalf("Rename: %v", err)
		}
		exists, err := rdb.Exists(ctx, "counts:live").Result()
		if err != nil || exists != 0 {
			t.Fatalf("Exists(old key) = (%d, %v), want (0, nil)", exists, err)
		}
		all, err := rdb.HGetAll(ctx, "counts:flushing").Result()
		if err != nil {
			t.Fatalf("HGetAll: %v", err)
		}
		if all["post:10"] != "5" || all["post:20"] != "1" {
			t.Fatalf("HGetAll = %v, want post:10=5, post:20=1", all)
		}
	})

	// 3. ZADD / ZREVRANGEBYSCORE / ZREMRANGEBYRANK (timeline cache pattern)
	t.Run("SortedSet_TimelineOps", func(t *testing.T) {
		key := "tl:home:42"
		members := []redis.Z{
			{Score: 100, Member: "100"},
			{Score: 200, Member: "200"},
			{Score: 300, Member: "300"},
			{Score: 400, Member: "400"},
			{Score: 500, Member: "500"},
		}
		if err := rdb.ZAdd(ctx, key, members...).Err(); err != nil {
			t.Fatalf("ZAdd: %v", err)
		}

		page, err := rdb.ZRevRangeByScore(ctx, key, &redis.ZRangeBy{
			Max:   "(450",
			Min:   "-inf",
			Count: 2,
		}).Result()
		if err != nil {
			t.Fatalf("ZRevRangeByScore: %v", err)
		}
		if len(page) != 2 || page[0] != "400" || page[1] != "300" {
			t.Fatalf("ZRevRangeByScore = %v, want [400 300]", page)
		}

		// Keep only the newest 3 items (ranks -3..-1), removing ranks 0..-4.
		if err := rdb.ZRemRangeByRank(ctx, key, 0, -4).Err(); err != nil {
			t.Fatalf("ZRemRangeByRank: %v", err)
		}
		remaining, err := rdb.ZRevRangeByScore(ctx, key, &redis.ZRangeBy{
			Max: "+inf",
			Min: "-inf",
		}).Result()
		if err != nil {
			t.Fatalf("ZRevRangeByScore after trim: %v", err)
		}
		if len(remaining) != 3 || remaining[0] != "500" || remaining[1] != "400" || remaining[2] != "300" {
			t.Fatalf("remaining after ZRemRangeByRank = %v, want [500 400 300]", remaining)
		}
	})

	// 4. MGET
	t.Run("MGet", func(t *testing.T) {
		if err := rdb.Set(ctx, "post:1", `{"id":1}`, time.Minute).Err(); err != nil {
			t.Fatalf("Set post:1: %v", err)
		}
		if err := rdb.Set(ctx, "post:3", `{"id":3}`, time.Minute).Err(); err != nil {
			t.Fatalf("Set post:3: %v", err)
		}
		vals, err := rdb.MGet(ctx, "post:1", "post:2", "post:3").Result()
		if err != nil {
			t.Fatalf("MGet: %v", err)
		}
		if len(vals) != 3 || vals[0] != `{"id":1}` || vals[1] != nil || vals[2] != `{"id":3}` {
			t.Fatalf("MGet = %#v, want [{\"id\":1}, nil, {\"id\":3}]", vals)
		}
	})

	// 5. PUBLISH / SUBSCRIBE (SSE notification stream pattern)
	t.Run("PubSub", func(t *testing.T) {
		sub := rdb.Subscribe(ctx, "notif:user:99")
		defer func() { _ = sub.Close() }()

		// Wait for subscription handshake.
		if _, err := sub.ReceiveTimeout(ctx, 2*time.Second); err != nil {
			t.Fatalf("Subscribe handshake: %v", err)
		}

		payload := `{"type":"reply","post_id":"9001"}`
		if err := rdb.Publish(ctx, "notif:user:99", payload).Err(); err != nil {
			t.Fatalf("Publish: %v", err)
		}

		select {
		case msg := <-sub.Channel():
			if msg == nil || msg.Payload != payload {
				t.Fatalf("PubSub payload = %#v, want %q", msg, payload)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for PubSub message")
		}
	})

	// 6. Exact Lua dedup & dirty-views rotation scripts from internal/engagement/views.go
	t.Run("EngagementViewsLuaScripts", func(t *testing.T) {
		dirtyKey := "views:dirty"
		flushingKey := "views:flushing:test:1"

		// Rotating when views:dirty does not exist must return 0.
		rotatedEmpty, err := engagementRenameDirtyViewsScript.Run(ctx, rdb, []string{dirtyKey, flushingKey}).Int()
		if err != nil || rotatedEmpty != 0 {
			t.Fatalf("rename empty dirty views = (%d, %v), want (0, nil)", rotatedEmpty, err)
		}

		// Viewer u:7 views posts 101, 102, 103 -> all 3 accepted.
		accepted1, err := engagementRecordViewScript.Run(
			ctx, rdb, []string{dirtyKey},
			"u:7", 86400, "101", "102", "103",
		).Int()
		if err != nil || accepted1 != 3 {
			t.Fatalf("first recordViewScript = (%d, %v), want (3, nil)", accepted1, err)
		}

		// Same viewer u:7 views 101, 102 (duplicates) and 104 (new) -> only 1 accepted.
		accepted2, err := engagementRecordViewScript.Run(
			ctx, rdb, []string{dirtyKey},
			"u:7", 86400, "101", "102", "104",
		).Int()
		if err != nil || accepted2 != 1 {
			t.Fatalf("second recordViewScript = (%d, %v), want (1, nil)", accepted2, err)
		}

		// Different anonymous viewer a:abcdef views 101 and 104 -> 2 accepted.
		accepted3, err := engagementRecordViewScript.Run(
			ctx, rdb, []string{dirtyKey},
			"a:abcdef", 86400, "101", "104",
		).Int()
		if err != nil || accepted3 != 2 {
			t.Fatalf("third recordViewScript = (%d, %v), want (2, nil)", accepted3, err)
		}

		// Rotate dirty hash atomically.
		rotated, err := engagementRenameDirtyViewsScript.Run(ctx, rdb, []string{dirtyKey, flushingKey}).Int()
		if err != nil || rotated != 1 {
			t.Fatalf("rename populated dirty views = (%d, %v), want (1, nil)", rotated, err)
		}

		entries, err := rdb.HGetAll(ctx, flushingKey).Result()
		if err != nil {
			t.Fatalf("HGetAll(flushingKey): %v", err)
		}
		want := map[string]string{"101": "2", "102": "1", "103": "1", "104": "2"}
		if len(entries) != len(want) {
			t.Fatalf("flushing hash = %v, want %v", entries, want)
		}
		for k, v := range want {
			if entries[k] != v {
				t.Fatalf("flushing[%s] = %q, want %q", k, entries[k], v)
			}
		}
	})

	// 7. Idempotent Close()
	if err := mr.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := mr.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestStartRedisCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := StartRedis(ctx); err == nil {
		t.Fatalf("StartRedis with canceled context expected error, got nil")
	}
}

func TestFindPostgresBinaries(t *testing.T) {
	createFakeBins := func(t *testing.T, dir string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
		for _, name := range []string{"initdb", "pg_ctl", "postgres"} {
			p := filepath.Join(dir, name)
			if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), mode); err != nil {
				t.Fatalf("write %s: %v", p, err)
			}
		}
	}

	t.Run("FindsInDataDirPgBin", func(t *testing.T) {
		t.Setenv("PATH", "")
		dataDir := t.TempDir()
		pgBinDir := filepath.Join(dataDir, "pg-bin")
		createFakeBins(t, pgBinDir, 0o755)

		bins, err := FindPostgresBinaries(dataDir)
		if err != nil {
			t.Fatalf("FindPostgresBinaries(%q): %v", dataDir, err)
		}
		if bins.BinDir != pgBinDir {
			t.Fatalf("BinDir = %q, want %q", bins.BinDir, pgBinDir)
		}
		if bins.InitDB != filepath.Join(pgBinDir, "initdb") ||
			bins.PgCtl != filepath.Join(pgBinDir, "pg_ctl") ||
			bins.Postgres != filepath.Join(pgBinDir, "postgres") {
			t.Fatalf("unexpected binary paths: %+v", bins)
		}
	})

	t.Run("PicksNewestVersionFirst", func(t *testing.T) {
		root := t.TempDir()
		v9 := filepath.Join(root, "9", "bin")
		v15 := filepath.Join(root, "15", "bin")
		v17 := filepath.Join(root, "17", "bin")
		v16 := filepath.Join(root, "16", "bin")
		createFakeBins(t, v9, 0o755)
		createFakeBins(t, v15, 0o755)
		createFakeBins(t, v17, 0o755)
		createFakeBins(t, v16, 0o755)

		dirs := []string{v9, v15, v16, v17}
		sortDirsByVersionDesc(dirs)
		if dirs[0] != v17 || dirs[1] != v16 || dirs[2] != v15 || dirs[3] != v9 {
			t.Fatalf("sortDirsByVersionDesc = %v, want [17 16 15 9]", dirs)
		}

		bins, err := findPostgresBinariesInDirs(dirs)
		if err != nil {
			t.Fatalf("findPostgresBinariesInDirs: %v", err)
		}
		if bins.BinDir != v17 {
			t.Fatalf("BinDir = %q, want newest %q", bins.BinDir, v17)
		}
	})

	t.Run("SkipsNonExecutableAndReturnsActionableError", func(t *testing.T) {
		nonExecDir := filepath.Join(t.TempDir(), "nonexec")
		createFakeBins(t, nonExecDir, 0o644)

		_, err := findPostgresBinariesInDirs([]string{nonExecDir, filepath.Join(t.TempDir(), "missing")})
		if err == nil {
			t.Fatalf("expected error when no executable postgres binaries exist")
		}
		msg := err.Error()
		for _, substr := range []string{"./install.sh", "docker compose up -d", "DATABASE_URL"} {
			if !strings.Contains(msg, substr) {
				t.Fatalf("error %q missing actionable guidance %q", msg, substr)
			}
		}
	})

	t.Run("QuotePgOpt", func(t *testing.T) {
		if got := quotePgOpt("/var/lib/tersewire/postgres"); got != "/var/lib/tersewire/postgres" {
			t.Fatalf("quotePgOpt simple = %q", got)
		}
		if got := quotePgOpt("/tmp/my data/postgres"); got != "'/tmp/my data/postgres'" {
			t.Fatalf("quotePgOpt spaced = %q", got)
		}
	})
}

func TestAutoTLSConfig(t *testing.T) {
	ctx := context.Background()

	t.Run("ValidDomainAndCertsDir", func(t *testing.T) {
		certsDir := filepath.Join(t.TempDir(), "nested", "certs")
		mgr, tlsCfg, err := AutoTLSConfig("Wire.Example.Com.", certsDir)
		if err != nil {
			t.Fatalf("AutoTLSConfig: %v", err)
		}
		if mgr == nil || tlsCfg == nil {
			t.Fatalf("expected non-nil manager and tls.Config")
		}
		if tlsCfg.MinVersion != tls.VersionTLS12 {
			t.Fatalf("MinVersion = %#x, want TLS 1.2 (%#x)", tlsCfg.MinVersion, tls.VersionTLS12)
		}

		info, err := os.Stat(certsDir)
		if err != nil {
			t.Fatalf("stat certsDir: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o700 {
			t.Fatalf("certsDir perm = %o, want 0700", perm)
		}

		if err := mgr.HostPolicy(ctx, "wire.example.com"); err != nil {
			t.Fatalf("HostPolicy rejected whitelisted domain: %v", err)
		}
		if err := mgr.HostPolicy(ctx, "evil.example.com"); err == nil {
			t.Fatalf("HostPolicy accepted non-whitelisted domain")
		}
		if err := mgr.HostPolicy(ctx, "sub.wire.example.com"); err == nil {
			t.Fatalf("HostPolicy accepted non-whitelisted subdomain")
		}
	})

	t.Run("InvalidInputs", func(t *testing.T) {
		dir := t.TempDir()
		badCases := []struct {
			domain   string
			certsDir string
		}{
			{"", dir},
			{"   ", dir},
			{"localhost", dir},
			{"https://wire.example.com", dir},
			{"wire.example.com:443", dir},
			{"*.example.com", dir},
			{"wire.example.com/path", dir},
			{"wire.example.com", ""},
		}
		for _, tc := range badCases {
			if _, _, err := AutoTLSConfig(tc.domain, tc.certsDir); err == nil {
				t.Fatalf("AutoTLSConfig(%q, %q) expected error, got nil", tc.domain, tc.certsDir)
			}
		}
	})
}

func TestWebAssetsDistFS(t *testing.T) {
	fsys, ok := webassets.DistFS()
	if !ok {
		if fsys != nil {
			t.Fatalf("DistFS() returned non-nil fs with ok=false")
		}
		return
	}
	if fsys == nil {
		t.Fatalf("DistFS() returned nil fs with ok=true")
	}
	info, err := fs.Stat(fsys, "index.html")
	if err != nil {
		t.Fatalf("embedded DistFS missing index.html: %v", err)
	}
	if info.IsDir() || info.Size() == 0 {
		t.Fatalf("embedded index.html invalid: dir=%v size=%d", info.IsDir(), info.Size())
	}
}

