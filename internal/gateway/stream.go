package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/theesfeld/tersewire/internal/model"
)

const (
	sseGlobalChannel = "sse:global"
	sseDedupRingSize = 64
	sseClientBufSize = 64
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

// globalSSEHub multiplexes a single Redis Pub/Sub subscription on "sse:global"
// across all connected in-process SSE clients. The background reader goroutine
// starts lazily when the first client connects and shuts down cleanly when the
// last client disconnects.
type globalSSEHub struct {
	rdb *redis.Client

	mu       sync.Mutex
	clients  map[chan string]struct{}
	running  bool
	readyCh  chan struct{}
	readyErr error
	cancel   context.CancelFunc
	doneCh   chan struct{}
	// subStarts tracks how many Redis Subscribe loops have been started (useful for observability & tests).
	subStarts atomic.Int64
}

func newGlobalSSEHub(rdb *redis.Client) *globalSSEHub {
	return &globalSSEHub{
		rdb:     rdb,
		clients: make(map[chan string]struct{}),
	}
}

func (h *globalSSEHub) subscribe(ctx context.Context) (ch chan string, done <-chan struct{}, unsub func(), err error) {
	ch = make(chan string, sseClientBufSize)

	h.mu.Lock()
	if h.clients == nil {
		h.clients = make(map[chan string]struct{})
	}
	h.clients[ch] = struct{}{}
	if !h.running {
		runCtx, cancel := context.WithCancel(context.Background())
		readyCh := make(chan struct{})
		doneCh := make(chan struct{})
		h.running = true
		h.cancel = cancel
		h.readyCh = readyCh
		h.readyErr = nil
		h.doneCh = doneCh
		h.subStarts.Add(1)
		go h.run(runCtx, readyCh, doneCh)
	}
	readyCh := h.readyCh
	doneCh := h.doneCh
	h.mu.Unlock()

	waitCtx, waitCancel := context.WithTimeout(ctx, 5*time.Second)
	defer waitCancel()

	select {
	case <-readyCh:
		h.mu.Lock()
		readyErr := h.readyErr
		h.mu.Unlock()
		if readyErr != nil {
			h.unsubscribe(ch)
			return nil, nil, nil, readyErr
		}
	case <-waitCtx.Done():
		h.unsubscribe(ch)
		return nil, nil, nil, waitCtx.Err()
	}

	var once sync.Once
	unsub = func() {
		once.Do(func() {
			h.unsubscribe(ch)
		})
	}
	return ch, doneCh, unsub, nil
}

func (h *globalSSEHub) unsubscribe(ch chan string) {
	h.mu.Lock()
	delete(h.clients, ch)
	if len(h.clients) == 0 && h.running {
		cancel := h.cancel
		h.running = false
		h.cancel = nil
		h.readyCh = nil
		h.readyErr = nil
		h.doneCh = nil
		h.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return
	}
	h.mu.Unlock()
}

func (h *globalSSEHub) run(runCtx context.Context, readyCh, doneCh chan struct{}) {
	pubsub := h.rdb.Subscribe(runCtx, sseGlobalChannel)
	defer func() {
		_ = pubsub.Close()
		close(doneCh)
	}()

	subCtx, subCancel := context.WithTimeout(runCtx, 5*time.Second)
	_, err := pubsub.Receive(subCtx)
	subCancel()
	if err != nil {
		h.mu.Lock()
		if h.readyCh == readyCh {
			h.readyErr = err
			h.running = false
			h.cancel = nil
			h.doneCh = nil
		}
		h.mu.Unlock()
		close(readyCh)
		return
	}

	close(readyCh)
	msgCh := pubsub.Channel()

	for {
		select {
		case <-runCtx.Done():
			return
		case msg, open := <-msgCh:
			if !open {
				h.mu.Lock()
				if h.readyCh == readyCh {
					h.running = false
					h.cancel = nil
					h.readyCh = nil
					h.doneCh = nil
				}
				h.mu.Unlock()
				return
			}
			h.broadcast(msg.Payload)
		}
	}
}

func (h *globalSSEHub) broadcast(payload string) {
	h.mu.Lock()
	for clientCh := range h.clients {
		select {
		case clientCh <- payload:
		default:
			// Drop frame for slow client so broadcast never stalls healthy tabs.
		}
	}
	h.mu.Unlock()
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
	if g.svc.Redis == nil || g.sseHub == nil {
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

	globalCh, globalDone, unsubGlobal, err := g.sseHub.subscribe(r.Context())
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		writeError(w, model.NewAppError(http.StatusServiceUnavailable, model.ErrCodeInternal, "Failed to subscribe to stream"))
		return
	}
	defer unsubGlobal()

	var userMsgCh <-chan *redis.Message
	if viewer := viewerFromContext(r.Context()); viewer != nil {
		userChannel := "sse:user:" + strconv.FormatInt(viewer.ID, 10)
		userPubSub := g.svc.Redis.Subscribe(r.Context(), userChannel)
		defer func() { _ = userPubSub.Close() }()

		subCtx, subCancel := context.WithTimeout(r.Context(), 5*time.Second)
		_, subErr := userPubSub.Receive(subCtx)
		subCancel()
		if subErr != nil {
			if r.Context().Err() != nil {
				return
			}
			writeError(w, model.NewAppError(http.StatusServiceUnavailable, model.ErrCodeInternal, "Failed to subscribe to user stream"))
			return
		}
		userMsgCh = userPubSub.Channel()
	}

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

	ticker := time.NewTicker(getSSEHeartbeatInterval())
	defer ticker.Stop()

	dedup := newSSEDedupRing()
	writePayload := func(raw string) bool {
		payload := strings.TrimSpace(raw)
		if payload == "" {
			return true
		}

		var ev model.TimelineEvent
		eventType := "message"
		if err := json.Unmarshal([]byte(payload), &ev); err == nil && ev.Type != "" {
			eventType = sanitizeSSEField(string(ev.Type))
			if dedup.seen(eventSignature(ev)) {
				return true
			}
		}

		// Guard against embedded newlines breaking SSE frame boundaries.
		cleanPayload := strings.ReplaceAll(payload, "\r", "")
		cleanPayload = strings.ReplaceAll(cleanPayload, "\n", "")

		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", eventType, cleanPayload); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	for {
		select {
		case <-r.Context().Done():
			return

		case <-globalDone:
			return

		case <-ticker.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()

		case payload := <-globalCh:
			if !writePayload(payload) {
				return
			}

		case msg, open := <-userMsgCh:
			if !open {
				return
			}
			if !writePayload(msg.Payload) {
				return
			}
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
