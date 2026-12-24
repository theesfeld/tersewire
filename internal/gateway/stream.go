package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/theesfeld/tersewire/internal/model"
)

const (
	sseGlobalChannel = "sse:global"
	sseDedupRingSize = 64
)

// sseHeartbeatNanos stores the heartbeat interval in nanoseconds (default 25s).
// Accessed atomically so tests can safely shorten it without data races.
var sseHeartbeatNanos atomic.Int64

func init() {
	sseHeartbeatNanos.Store(int64(25 * time.Second))
}

func getSSEHeartbeatInterval() time.Duration {
	d := time.Duration(sseHeartbeatNanos.Load())
	if d <= 0 {
		return 25 * time.Second
	}
	return d
}

// sseDedupRing tracks the most recent event signatures on a single SSE connection
// so duplicate broadcasts published to both sse:global and sse:user:{uid} are sent once.
type sseDedupRing struct {
	entries [sseDedupRingSize]string
	set     map[string]struct{}
	idx     int
}

func newSSEDedupRing() *sseDedupRing {
	return &sseDedupRing{
		set: make(map[string]struct{}, sseDedupRingSize),
	}
}

func (r *sseDedupRing) seen(sig string) bool {
	if sig == "" {
		return false
	}
	if _, ok := r.set[sig]; ok {
		return true
	}
	if old := r.entries[r.idx]; old != "" {
		delete(r.set, old)
	}
	r.entries[r.idx] = sig
	r.set[sig] = struct{}{}
	r.idx = (r.idx + 1) % sseDedupRingSize
	return false
}

func (g *gateway) handleStream(w http.ResponseWriter, r *http.Request) {
	if g.svc.Redis == nil {
		writeError(w, model.NewAppError(http.StatusServiceUnavailable, model.ErrCodeInternal, "Real-time stream unavailable"))
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, model.NewAppError(http.StatusInternalServerError, model.ErrCodeInternal, "Streaming unsupported"))
		return
	}

	// Clear any server-level write deadline so long-lived SSE connections stay open.
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	channels := []string{sseGlobalChannel}
	if viewer := viewerFromContext(r.Context()); viewer != nil {
		channels = append(channels, "sse:user:"+strconv.FormatInt(viewer.ID, 10))
	}

	pubsub := g.svc.Redis.Subscribe(r.Context(), channels...)
	defer func() { _ = pubsub.Close() }()

	// Confirm subscription activation before flushing headers so clients immediately
	// receive events published right after the stream opens.
	subCtx, subCancel := context.WithTimeout(r.Context(), 5*time.Second)
	for range len(channels) {
		if _, err := pubsub.Receive(subCtx); err != nil {
			subCancel()
			if r.Context().Err() != nil {
				return
			}
			writeError(w, model.NewAppError(http.StatusServiceUnavailable, model.ErrCodeInternal, "Failed to subscribe to stream"))
			return
		}
	}
	subCancel()

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	if _, err := fmt.Fprint(w, ": connected\n\n"); err != nil {
		return
	}
	flusher.Flush()

	msgCh := pubsub.Channel()
	ticker := time.NewTicker(getSSEHeartbeatInterval())
	defer ticker.Stop()

	dedup := newSSEDedupRing()

	for {
		select {
		case <-r.Context().Done():
			return

		case <-ticker.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()

		case msg, open := <-msgCh:
			if !open {
				return
			}
			payload := strings.TrimSpace(msg.Payload)
			if payload == "" {
				continue
			}

			var ev model.TimelineEvent
			eventType := "message"
			if err := json.Unmarshal([]byte(payload), &ev); err == nil && ev.Type != "" {
				eventType = sanitizeSSEField(string(ev.Type))
				if dedup.seen(eventSignature(ev)) {
					continue
				}
			}

			// Guard against embedded newlines breaking SSE frame boundaries.
			cleanPayload := strings.ReplaceAll(payload, "\r", "")
			cleanPayload = strings.ReplaceAll(cleanPayload, "\n", "")

			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", eventType, cleanPayload); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func eventSignature(ev model.TimelineEvent) string {
	if ev.Type == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString(string(ev.Type))
	b.WriteByte(':')
	if ev.NotificationID != nil {
		b.WriteString("n=")
		b.WriteString(strconv.FormatInt(*ev.NotificationID, 10))
	}
	if ev.PostID != nil {
		b.WriteString("p=")
		b.WriteString(strconv.FormatInt(*ev.PostID, 10))
	}
	if ev.AuthorID != nil {
		b.WriteString("a=")
		b.WriteString(strconv.FormatInt(*ev.AuthorID, 10))
	}
	return b.String()
}

func sanitizeSSEField(s string) string {
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", "")
	if s == "" {
		return "message"
	}
	return s
}
