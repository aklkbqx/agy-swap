package daemon

import (
	"context"
	"crypto/subtle"
	"encoding/json"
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
	wsWriteTimeout        = 3 * time.Second
	wsClientQueueCap      = 4 // keeps well under QuickJS INCOMING_QUEUE_LIMIT = 8
	maxWSPendingAuth      = 8
	maxWSClients          = 32
)

type wsClient struct {
	send chan []byte
}

// WSHub manages authenticated WebSocket subscribers on /v1/events with
// >=250ms coalesced broadcasts so QuickJS clients never overflow their
// incoming frame queue.
type WSHub struct {
	token          string
	coalesceWindow time.Duration

	mu             sync.Mutex
	clients        map[*wsClient]struct{}
	clientsClosed  bool
	seq            atomic.Uint64
	broadcastMu    sync.Mutex
	pendingAuthSem chan struct{}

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
		pendingAuthSem: make(chan struct{}, maxWSPendingAuth),
	}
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
	if !isLoopbackOrigin(r.Header.Get("Origin")) {
		http.Error(w, "forbidden cross-origin websocket", http.StatusForbidden)
		return
	}
	if h.ClientCount() >= maxWSClients {
		http.Error(w, "too many websocket clients", http.StatusServiceUnavailable)
		return
	}

	headerAuthed := h.tokensMatch(r.Header.Get("X-Swap-Token"))
	if !headerAuthed && h.pendingAuthSem != nil {
		select {
		case h.pendingAuthSem <- struct{}{}:
			defer func() { <-h.pendingAuthSem }()
		default:
			http.Error(w, "too many pending websocket handshakes", http.StatusServiceUnavailable)
			return
		}
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true, // Origin explicitly verified by isLoopbackOrigin above
	})
	if err != nil {
		return
	}
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()

	ctx := r.Context()
	if !headerAuthed {
		if !h.awaitFirstFrameAuth(ctx, conn) {
			_ = conn.Close(websocket.StatusPolicyViolation, "unauthorized")
			return
		}
	}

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
	// are processed cleanly even if initialSnapshot takes time.
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for {
			if _, _, err := conn.Read(ctx); err != nil {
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
	authCtx, cancel := context.WithTimeout(ctx, wsAuthTimeout)
	defer cancel()
	_, raw, err := conn.Read(authCtx)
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
