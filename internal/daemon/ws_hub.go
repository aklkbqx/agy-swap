package daemon

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

const (
	defaultCoalesceWindow = 250 * time.Millisecond
	wsAuthTimeout         = 5 * time.Second
	wsCooldownAuthWait    = 1 * time.Second
	wsPendingEvictGrace   = 250 * time.Millisecond
	wsWriteTimeout        = 3 * time.Second
	wsClientQueueCap      = 4 // keeps well under QuickJS INCOMING_QUEUE_LIMIT = 8
	maxWSPendingAuth      = 8
	maxWSClients          = 32
	maxWSReadFrameBytes   = 4096
	maxWSMessagesPerSec   = 32
)

type pendingWSAuth struct {
	cancel    context.CancelFunc
	startedAt time.Time
}

type wsClient struct {
	send chan []byte
}

// WSHub manages authenticated WebSocket subscribers on /v1/events with
// >=250ms coalesced broadcasts so QuickJS clients never overflow their
// incoming frame queue.
type WSHub struct {
	token          string
	coalesceWindow time.Duration
	allowAuthTry   func() (bool, time.Duration)
	onAuthSuccess  func()
	onAuthFailure  func()

	mu            sync.Mutex
	clients       map[*wsClient]struct{}
	clientsClosed bool
	seq           atomic.Uint64
	broadcastMu   sync.Mutex
	pendingAuthMu sync.Mutex
	pendingAuth   []*pendingWSAuth
	pendingClosed bool

	pendingMu  sync.Mutex
	pendingEvt *Event
	flushTimer *time.Timer
	closed     bool
}

func NewWSHub(token string, coalesceWindow time.Duration) *WSHub {
	if coalesceWindow <= 0 {
		coalesceWindow = defaultCoalesceWindow
	}
	return &WSHub{
		token:          token,
		coalesceWindow: coalesceWindow,
		clients:        map[*wsClient]struct{}{},
	}
}

func (h *WSHub) acquirePendingAuth(ctx context.Context) (context.Context, func(), bool) {
	timeout := wsAuthTimeout
	if h.allowAuthTry != nil {
		if ok, _ := h.allowAuthTry(); !ok {
			timeout = wsCooldownAuthWait
		}
	}
	now := time.Now()
	h.pendingAuthMu.Lock()
	if h.pendingClosed {
		h.pendingAuthMu.Unlock()
		return nil, nil, false
	}
	if len(h.pendingAuth) >= maxWSPendingAuth {
		oldest := h.pendingAuth[0]
		if now.Sub(oldest.startedAt) < wsPendingEvictGrace {
			h.pendingAuthMu.Unlock()
			return nil, nil, false
		}
		oldest.cancel()
		h.pendingAuth[0] = nil
		h.pendingAuth = h.pendingAuth[1:]
	}
	authCtx, cancel := context.WithTimeout(ctx, timeout)
	entry := &pendingWSAuth{cancel: cancel, startedAt: now}
	h.pendingAuth = append(h.pendingAuth, entry)
	h.pendingAuthMu.Unlock()

	var once sync.Once
	release := func() {
		once.Do(func() {
			cancel()
			h.pendingAuthMu.Lock()
			for i, cur := range h.pendingAuth {
				if cur == entry {
					copy(h.pendingAuth[i:], h.pendingAuth[i+1:])
					h.pendingAuth[len(h.pendingAuth)-1] = nil
					h.pendingAuth = h.pendingAuth[:len(h.pendingAuth)-1]
					break
				}
			}
			h.pendingAuthMu.Unlock()
		})
	}
	return authCtx, release, true
}

func (h *WSHub) tokensMatch(candidate string) bool {
	candidate = strings.TrimSpace(candidate)
	if h.token == "" || candidate == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(h.token)) == 1
}

// Publish enqueues an event for coalesced broadcast across connected clients.
// Snapshot/delta updates collapse inside the >=250ms debounce window; alert and
// swap_event messages flush immediately so urgent state transitions aren't delayed.
func (h *WSHub) Publish(evt Event) {
	if evt.Type == "alert" || evt.Type == "swap_event" {
		h.broadcastNow(evt)
		return
	}

	h.pendingMu.Lock()
	defer h.pendingMu.Unlock()
	if h.closed {
		return
	}
	evtCopy := evt
	h.pendingEvt = &evtCopy
	if h.flushTimer == nil {
		h.flushTimer = time.AfterFunc(h.coalesceWindow, h.flushPending)
	}
}

func (h *WSHub) flushPending() {
	h.pendingMu.Lock()
	evt := h.pendingEvt
	h.pendingEvt = nil
	h.flushTimer = nil
	closed := h.closed
	h.pendingMu.Unlock()
	if closed || evt == nil {
		return
	}
	h.broadcastNow(*evt)
}

func (h *WSHub) broadcastNow(evt Event) {
	h.broadcastMu.Lock()
	defer h.broadcastMu.Unlock()
	evt.Seq = h.seq.Add(1)
	payload, err := json.Marshal(evt)
	if err != nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		select {
		case c.send <- payload:
		default:
			// Drop oldest queued frame and replace with freshest state so
			// slow QuickJS consumers never stall or exceed INCOMING_QUEUE_LIMIT.
			select {
			case <-c.send:
			default:
			}
			select {
			case c.send <- payload:
			default:
			}
		}
	}
}

func (h *WSHub) Close() {
	h.pendingMu.Lock()
	h.closed = true
	if h.flushTimer != nil {
		h.flushTimer.Stop()
		h.flushTimer = nil
	}
	h.pendingEvt = nil
	h.pendingMu.Unlock()

	h.pendingAuthMu.Lock()
	h.pendingClosed = true
	for i, entry := range h.pendingAuth {
		entry.cancel()
		h.pendingAuth[i] = nil
	}
	h.pendingAuth = nil
	h.pendingAuthMu.Unlock()

	h.mu.Lock()
	h.clientsClosed = true
	for c := range h.clients {
		close(c.send)
		delete(h.clients, c)
	}
	h.mu.Unlock()
}

func (h *WSHub) ClientCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

// ServeWS upgrades /v1/events, enforces loopback-only Origin + token auth
// (either `X-Swap-Token` upgrade header OR first-frame JSON `{"type":"auth","token":"..."}`),
// sends an initial snapshot frame, and streams coalesced updates until disconnect.
func (h *WSHub) ServeWS(w http.ResponseWriter, r *http.Request, initialSnapshot func(context.Context) Snapshot) {
	if !isAllowedLocalRequest(r) {
		http.Error(w, "forbidden cross-origin websocket", http.StatusForbidden)
		return
	}
	if h.ClientCount() >= maxWSClients {
		http.Error(w, "too many websocket clients", http.StatusServiceUnavailable)
		return
	}

	headerTok := extractAuthToken(r)
	headerAuthed := h.tokensMatch(headerTok)
	if !headerAuthed && headerTok != "" {
		if h.allowAuthTry != nil {
			if ok, _ := h.allowAuthTry(); !ok {
				http.Error(w, "too many failed auth attempts", http.StatusTooManyRequests)
				return
			}
		}
		if h.onAuthFailure != nil {
			h.onAuthFailure()
		}
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	// A client without a header token may still send a valid one in its first
	// frame, so the cooldown does not block the upgrade. A bounded FIFO queue
	// evicts stale pending handshakes after wsPendingEvictGrace, and cooldown
	// shortens the first-frame deadline.
	ctx := r.Context()
	authCtx := ctx
	releasePendingAuth := func() {}
	if !headerAuthed {
		var ok bool
		authCtx, releasePendingAuth, ok = h.acquirePendingAuth(ctx)
		if !ok {
			http.Error(w, "too many pending websocket handshakes", http.StatusServiceUnavailable)
			return
		}
		defer releasePendingAuth()
	}
	if rc := http.NewResponseController(w); rc != nil {
		_ = rc.SetReadDeadline(time.Time{})
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true, // Origin and Host explicitly verified by isLoopback* checks above
	})
	if err != nil {
		return
	}
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()

	if !headerAuthed {
		authed := h.awaitFirstFrameAuth(authCtx, conn)
		releasePendingAuth()
		if !authed {
			h.pendingAuthMu.Lock()
			shuttingDown := h.pendingClosed
			h.pendingAuthMu.Unlock()
			if shuttingDown {
				_ = conn.Close(websocket.StatusGoingAway, "server shutting down")
				return
			}
			if h.allowAuthTry != nil {
				if ok, _ := h.allowAuthTry(); !ok {
					_ = conn.Close(websocket.StatusTryAgainLater, "too many failed auth attempts")
					return
				}
			}
			if h.onAuthFailure != nil {
				h.onAuthFailure()
			}
			_ = conn.Close(websocket.StatusPolicyViolation, "unauthorized")
			return
		}
	}
	if h.onAuthSuccess != nil {
		h.onAuthSuccess()
	}

	conn.SetReadLimit(1024)
	client := &wsClient{send: make(chan []byte, wsClientQueueCap)}
	h.mu.Lock()
	if h.clientsClosed {
		h.mu.Unlock()
		_ = conn.Close(websocket.StatusGoingAway, "server shutting down")
		return
	}
	if len(h.clients) >= maxWSClients {
		h.mu.Unlock()
		_ = conn.Close(websocket.StatusTryAgainLater, "too many websocket clients")
		return
	}
	h.clients[client] = struct{}{}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.clients, client)
		h.mu.Unlock()
	}()

	// Drain client reads before initialSnapshot so control frames (pings/close)
	// are processed cleanly even if initialSnapshot takes time, while capping message burst rate.
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		winStart := time.Now()
		msgCount := 0
		for {
			if _, _, err := conn.Read(ctx); err != nil {
				return
			}
			now := time.Now()
			if now.Sub(winStart) >= time.Second {
				winStart, msgCount = now, 0
			}
			msgCount++
			if msgCount > maxWSMessagesPerSec {
				_ = conn.Close(websocket.StatusPolicyViolation, "read rate exceeded")
				return
			}
		}
	}()

	// Send initial snapshot immediately upon authentication.
	if initialSnapshot != nil {
		initEvt := Event{
			Type: "snapshot",
			Seq:  h.seq.Add(1),
			Data: initialSnapshot(ctx),
		}
		if raw, mErr := json.Marshal(initEvt); mErr == nil {
			wctx, cancel := context.WithTimeout(ctx, wsWriteTimeout)
			writeErr := conn.Write(wctx, websocket.MessageText, raw)
			cancel()
			if writeErr != nil {
				return
			}
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-readDone:
			return
		case msg, ok := <-client.send:
			if !ok {
				return
			}
			wctx, cancel := context.WithTimeout(ctx, wsWriteTimeout)
			writeErr := conn.Write(wctx, websocket.MessageText, msg)
			cancel()
			if writeErr != nil {
				return
			}
		}
	}
}

func (h *WSHub) awaitFirstFrameAuth(ctx context.Context, conn *websocket.Conn) bool {
	conn.SetReadLimit(maxWSReadFrameBytes)
	_, raw, err := conn.Read(ctx)
	if err != nil {
		return false
	}
	var frame struct {
		Type  string `json:"type"`
		Token string `json:"token"`
	}
	if json.Unmarshal(raw, &frame) != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(frame.Type), "auth") && h.tokensMatch(frame.Token)
}

// isLoopbackHostHeader checks that an HTTP Host header targets loopback (fail-closed when empty).
func isLoopbackHostHeader(rawHost string) bool {
	h := strings.TrimSpace(rawHost)
	if h == "" {
		return false
	}
	if host, port, err := net.SplitHostPort(h); err == nil {
		if port == "" {
			return false
		}
		h = host
	} else {
		h = strings.TrimPrefix(strings.TrimSuffix(h, "]"), "[")
	}
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
