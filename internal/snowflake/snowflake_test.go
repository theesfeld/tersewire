package snowflake

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestNewValidation(t *testing.T) {
	tests := []struct {
		name    string
		dc, wk  int64
		wantErr error
	}{
		{"valid zero", 0, 0, nil},
		{"valid max", 31, 31, nil},
		{"negative dc", -1, 0, ErrInvalidDatacenterID},
		{"overflow dc", 32, 0, ErrInvalidDatacenterID},
		{"negative worker", 0, -1, ErrInvalidWorkerID},
		{"overflow worker", 0, 32, ErrInvalidWorkerID},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g, err := New(tc.dc, tc.wk)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("New(%d, %d) err = %v, want %v", tc.dc, tc.wk, err, tc.wantErr)
			}
			if tc.wantErr == nil && g == nil {
				t.Fatal("expected non-nil generator")
			}
		})
	}
}

func TestParseAndRoundTrip(t *testing.T) {
	g, err := New(13, 27)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	fixedMs := Twepoch + 491234567890
	g.nowFunc = func() int64 { return fixedMs }

	id, err := g.NextID()
	if err != nil {
		t.Fatalf("NextID: %v", err)
	}
	if id <= 0 {
		t.Fatalf("expected positive ID, got %d", id)
	}

	parsed := Parse(id)
	if parsed.ID != id {
		t.Fatalf("parsed.ID = %d, want %d", parsed.ID, id)
	}
	if parsed.TimestampMillis != fixedMs {
		t.Fatalf("TimestampMillis = %d, want %d", parsed.TimestampMillis, fixedMs)
	}
	if !parsed.Timestamp.Equal(time.UnixMilli(fixedMs).UTC()) {
		t.Fatalf("Timestamp = %v, want %v", parsed.Timestamp, time.UnixMilli(fixedMs).UTC())
	}
	if !Timestamp(id).Equal(parsed.Timestamp) {
		t.Fatalf("Timestamp(id) mismatch: %v vs %v", Timestamp(id), parsed.Timestamp)
	}
	if parsed.DatacenterID != 13 {
		t.Fatalf("DatacenterID = %d, want 13", parsed.DatacenterID)
	}
	if parsed.WorkerID != 27 {
		t.Fatalf("WorkerID = %d, want 27", parsed.WorkerID)
	}
	if parsed.Sequence != 0 {
		t.Fatalf("Sequence = %d, want 0", parsed.Sequence)
	}

	formatted := FormatID(id)
	decoded, err := ParseID(formatted)
	if err != nil {
		t.Fatalf("ParseID(%q): %v", formatted, err)
	}
	if decoded != id {
		t.Fatalf("ParseID(%q) = %d, want %d", formatted, decoded, id)
	}

	for _, bad := range []string{"", "0", "-1", "abc", "99999999999999999999999"} {
		if _, err := ParseID(bad); !errors.Is(err, ErrInvalidID) {
			t.Fatalf("ParseID(%q) err = %v, want ErrInvalidID", bad, err)
		}
	}
}

func TestSequenceRolloverSpinsToNextMillis(t *testing.T) {
	g, err := New(1, 2)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	baseMs := Twepoch + 1000000
	var calls int32
	g.nowFunc = func() int64 {
		// Hold timestamp constant for 4097 calls (seq 0..4095 + first spin check),
		// then advance by 1ms.
		c := atomic.AddInt32(&calls, 1)
		if c <= 4097 {
			return baseMs
		}
		return baseMs + 1
	}

	var prev int64
	for i := 0; i < 4097; i++ {
		id, err := g.NextID()
		if err != nil {
			t.Fatalf("iteration %d: %v", i, err)
		}
		if id <= prev {
			t.Fatalf("non-monotonic ID at %d: %d <= %d", i, id, prev)
		}
		p := Parse(id)
		if i < 4096 {
			if p.TimestampMillis != baseMs || p.Sequence != int64(i) {
				t.Fatalf("i=%d: got ts=%d seq=%d, want ts=%d seq=%d", i, p.TimestampMillis, p.Sequence, baseMs, i)
			}
		} else {
			if p.TimestampMillis != baseMs+1 || p.Sequence != 0 {
				t.Fatalf("rollover: got ts=%d seq=%d, want ts=%d seq=0", p.TimestampMillis, p.Sequence, baseMs+1)
			}
		}
		prev = id
	}
}

func TestClockRollbackProtection(t *testing.T) {
	t.Run("rejects large rollback", func(t *testing.T) {
		g, _ := New(0, 0)
		now := Twepoch + 500000
		g.nowFunc = func() int64 { return now }

		if _, err := g.NextID(); err != nil {
			t.Fatalf("initial NextID: %v", err)
		}

		// Jump backward by 50ms (> 5ms tolerance)
		now -= 50
		if _, err := g.NextID(); !errors.Is(err, ErrClockMovedBackwards) {
			t.Fatalf("expected ErrClockMovedBackwards, got %v", err)
		}
	})

	t.Run("recovers from tiny jitter", func(t *testing.T) {
		g, _ := New(0, 0)
		base := Twepoch + 500000
		var step int32
		g.nowFunc = func() int64 {
			switch atomic.AddInt32(&step, 1) {
			case 1:
				return base
			case 2:
				return base - 2 // 2ms backward jitter
			default:
				return base
			}
		}

		id1, err := g.NextID()
		if err != nil {
			t.Fatalf("id1: %v", err)
		}
		id2, err := g.NextID()
		if err != nil {
			t.Fatalf("id2: %v", err)
		}
		if id2 <= id1 {
			t.Fatalf("expected id2 > id1 after jitter recovery: %d <= %d", id2, id1)
		}
	})
}

func TestConcurrentUniquenessAndMonotonicity(t *testing.T) {
	g, err := New(3, 7)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	const goroutines = 16
	const perGoroutine = 2000
	const total = goroutines * perGoroutine

	results := make([][]int64, goroutines)
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		idx := i
		results[idx] = make([]int64, perGoroutine)
		go func() {
			defer wg.Done()
			var prev int64
			for j := 0; j < perGoroutine; j++ {
				id, err := g.NextID()
				if err != nil {
					t.Errorf("NextID: %v", err)
					return
				}
				if id <= prev {
					t.Errorf("goroutine %d non-monotonic: %d <= %d", idx, id, prev)
					return
				}
				results[idx][j] = id
				prev = id
			}
		}()
	}
	wg.Wait()

	seen := make(map[int64]struct{}, total)
	for _, slice := range results {
		for _, id := range slice {
			if _, dup := seen[id]; dup {
				t.Fatalf("duplicate Snowflake ID detected: %d", id)
			}
			seen[id] = struct{}{}
		}
	}
	if len(seen) != total {
		t.Fatalf("got %d unique IDs, want %d", len(seen), total)
	}
}

func BenchmarkNextID(b *testing.B) {
	g, err := New(0, 0)
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := g.NextID(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkNextIDParallel(b *testing.B) {
	g, err := New(0, 0)
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, err := g.NextID(); err != nil {
				b.Fatal(err)
			}
		}
	})
}
