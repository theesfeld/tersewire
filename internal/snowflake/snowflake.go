package snowflake

import (
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"
)

// Exact Twitter Snowflake 64-bit layout:
//
//	1 bit  sign (always 0)
//	41 bits timestamp in milliseconds since Twepoch (Nov 04 2010 01:42:54.657 UTC)
//	5 bits  datacenter ID (0..31)
//	5 bits  worker ID (0..31)
//	12 bits per-millisecond sequence (0..4095)
const (
	Twepoch int64 = 1288834974657

	WorkerIDBits     uint8 = 5
	DatacenterIDBits uint8 = 5
	SequenceBits     uint8 = 12

	MaxWorkerID     int64 = -1 ^ (-1 << WorkerIDBits)     // 31
	MaxDatacenterID int64 = -1 ^ (-1 << DatacenterIDBits) // 31
	SequenceMask    int64 = -1 ^ (-1 << SequenceBits)     // 4095

	WorkerIDShift      = SequenceBits                          // 12
	DatacenterIDShift  = SequenceBits + WorkerIDBits           // 17
	TimestampLeftShift = SequenceBits + WorkerIDBits + DatacenterIDBits // 22

	// maxClockDriftWaitMs is the maximum backward NTP jitter we will spin through
	// before failing fast with ErrClockMovedBackwards.
	maxClockDriftWaitMs int64 = 5
)

var (
	ErrInvalidDatacenterID = errors.New("snowflake: datacenter ID must be between 0 and 31")
	ErrInvalidWorkerID     = errors.New("snowflake: worker ID must be between 0 and 31")
	ErrClockMovedBackwards = errors.New("snowflake: system clock moved backwards beyond tolerance")
	ErrInvalidID           = errors.New("snowflake: invalid snowflake ID")
)

// ParsedID holds the decoded components of a 64-bit Snowflake ID.
type ParsedID struct {
	ID              int64
	Timestamp       time.Time
	TimestampMillis int64
	DatacenterID    int64
	WorkerID        int64
	Sequence        int64
}

// Generator produces monotonically increasing 64-bit Snowflake IDs.
// It is safe for concurrent use by multiple goroutines.
type Generator struct {
	mu            sync.Mutex
	datacenterID  int64
	workerID      int64
	sequence      int64
	lastTimestamp int64
	nowFunc       func() int64
}

// New creates a Snowflake generator for the given datacenter and worker IDs (each 0..31).
func New(datacenterID, workerID int64) (*Generator, error) {
	if datacenterID < 0 || datacenterID > MaxDatacenterID {
		return nil, ErrInvalidDatacenterID
	}
	if workerID < 0 || workerID > MaxWorkerID {
		return nil, ErrInvalidWorkerID
	}
	return &Generator{
		datacenterID:  datacenterID,
		workerID:      workerID,
		lastTimestamp: -1,
		nowFunc:       defaultNowMillis,
	}, nil
}

func defaultNowMillis() int64 {
	return time.Now().UnixMilli()
}

// NextID generates the next unique, strictly increasing 64-bit Snowflake ID.
func (g *Generator) NextID() (int64, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	ts := g.nowFunc()
	if ts < g.lastTimestamp {
		drift := g.lastTimestamp - ts
		if drift <= maxClockDriftWaitMs {
			ts = g.waitUntil(g.lastTimestamp)
		} else {
			return 0, fmt.Errorf("%w: refused to generate ID for %dms drift", ErrClockMovedBackwards, drift)
		}
	}

	if ts == g.lastTimestamp {
		g.sequence = (g.sequence + 1) & SequenceMask
		if g.sequence == 0 {
			ts = g.tilNextMillis(g.lastTimestamp)
		}
	} else {
		g.sequence = 0
	}

	g.lastTimestamp = ts

	id := ((ts - Twepoch) << TimestampLeftShift) |
		(g.datacenterID << DatacenterIDShift) |
		(g.workerID << WorkerIDShift) |
		g.sequence

	return id, nil
}

// MustNextID generates the next Snowflake ID and panics if the system clock rolled back beyond tolerance.
func (g *Generator) MustNextID() int64 {
	id, err := g.NextID()
	if err != nil {
		panic(err)
	}
	return id
}

func (g *Generator) tilNextMillis(lastTimestamp int64) int64 {
	ts := g.nowFunc()
	for ts <= lastTimestamp {
		time.Sleep(100 * time.Microsecond)
		ts = g.nowFunc()
	}
	return ts
}

func (g *Generator) waitUntil(targetTimestamp int64) int64 {
	ts := g.nowFunc()
	for ts < targetTimestamp {
		time.Sleep(100 * time.Microsecond)
		ts = g.nowFunc()
	}
	return ts
}

// Parse decodes a 64-bit Snowflake ID into its timestamp, datacenter, worker, and sequence fields.
func Parse(id int64) ParsedID {
	tsMillis := (id >> TimestampLeftShift) + Twepoch
	return ParsedID{
		ID:              id,
		Timestamp:       time.UnixMilli(tsMillis).UTC(),
		TimestampMillis: tsMillis,
		DatacenterID:    (id >> DatacenterIDShift) & MaxDatacenterID,
		WorkerID:        (id >> WorkerIDShift) & MaxWorkerID,
		Sequence:        id & SequenceMask,
	}
}

// Timestamp extracts the UTC creation timestamp embedded in a Snowflake ID.
func Timestamp(id int64) time.Time {
	tsMillis := (id >> TimestampLeftShift) + Twepoch
	return time.UnixMilli(tsMillis).UTC()
}

// FormatID formats a Snowflake int64 as a base-10 string for safe JSON/JS transport.
func FormatID(id int64) string {
	return strconv.FormatInt(id, 10)
}

// ParseID parses a base-10 string Snowflake ID back into a positive int64.
func ParseID(s string) (int64, error) {
	if s == "" {
		return 0, ErrInvalidID
	}
	id, err := strconv.ParseInt(s, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("%w: %q", ErrInvalidID, s)
	}
	return id, nil
}
