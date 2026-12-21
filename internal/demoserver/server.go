package demoserver

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const (
	defaultMaxConnsPerMin = 12
	defaultConnBurst      = 4
)

type Config struct {
	Origin            string
	Binary            string
	TempRoot          string
	MaxSessions       int
	MaxPerIP          int
	TrustedProxyCIDRs []string
	MaxConnsPerMin    int
}

type connRateBucket struct {
	hits []time.Time
}

type Server struct {
	config         Config
	trustedProxies []*net.IPNet
	mu             sync.Mutex
	active         int
	perIP          map[string]int
	connRates      map[string]*connRateBucket
	now            func() time.Time
}

var defaultTrustedProxyCIDRs = []string{"127.0.0.0/8", "::1/128", "172.16.0.0/12"}

func parseTrustedProxyCIDRs(cidrs []string) []*net.IPNet {
	if len(cidrs) == 0 {
		cidrs = defaultTrustedProxyCIDRs
	}
	out := make([]*net.IPNet, 0, len(cidrs))
	for _, raw := range cidrs {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		_, ipNet, err := net.ParseCIDR(raw)
		if err == nil && ipNet != nil {
			out = append(out, ipNet)
		}
	}
	return out
}

func New(config Config) *Server {
	if config.MaxSessions <= 0 {
		config.MaxSessions = 8
	}
	if config.MaxPerIP <= 0 {
		config.MaxPerIP = min(2, config.MaxSessions)
	}
	if config.MaxConnsPerMin <= 0 {
		config.MaxConnsPerMin = defaultMaxConnsPerMin
	}
	return &Server{
		config:         config,
		trustedProxies: parseTrustedProxyCIDRs(config.TrustedProxyCIDRs),
		perIP:          make(map[string]int),
		connRates:      make(map[string]*connRateBucket),
		now:            time.Now,
	}
}

func isTrustedProxyIP(ip net.IP, nets []*net.IPNet) bool {
	if ip == nil {
		return false
	}
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func clientIPWithTrusted(r *http.Request, trusted []*net.IPNet) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = strings.TrimSpace(r.RemoteAddr)
	}
	if peer := net.ParseIP(host); peer != nil && isTrustedProxyIP(peer, trusted) {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			// Walk right-to-left skipping trusted proxy hops so client-injected
			// leftmost entries cannot spoof per-IP rate limits.
			parts := strings.Split(xff, ",")
			var fallback string
			for i := len(parts) - 1; i >= 0; i-- {
				parsed := net.ParseIP(strings.TrimSpace(parts[i]))
				if parsed == nil {
					continue
				}
				if fallback == "" {
					fallback = parsed.String()
				}
				if !isTrustedProxyIP(parsed, trusted) {
					return parsed.String()
				}
			}
			if fallback != "" {
				return fallback
			}
		}
		if parsed := net.ParseIP(strings.TrimSpace(r.Header.Get("X-Real-IP"))); parsed != nil {
			return parsed.String()
		}
	}
	return host
}

func clientIP(r *http.Request) string {
	return clientIPWithTrusted(r, parseTrustedProxyCIDRs(nil))
}

func (s *Server) allowConnRate(ip string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.now == nil {
		s.now = time.Now
	}
	if s.connRates == nil {
		s.connRates = make(map[string]*connRateBucket)
	}
	now := s.now()
	cutoff := now.Add(-time.Minute)
	if len(s.connRates) > 1024 {
		for k, b := range s.connRates {
			if len(b.hits) == 0 || !b.hits[len(b.hits)-1].After(cutoff) {
				delete(s.connRates, k)
			}
		}
	}
	bucket, ok := s.connRates[ip]
	if !ok {
		if len(s.connRates) >= 4096 {
			return false
		}
		bucket = &connRateBucket{}
		s.connRates[ip] = bucket
	}
	kept := bucket.hits[:0]
	for _, ts := range bucket.hits {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	limit := max(s.config.MaxConnsPerMin, defaultConnBurst)
	if len(kept) >= limit {
		bucket.hits = kept
		return false
	}
	kept = append(kept, now)
	bucket.hits = kept
	return true
}

func demoOriginPatterns(origin string) []string {
	u, err := url.Parse(strings.TrimSpace(origin))
	if err != nil || u.Host == "" {
		return nil
	}
	return []string{u.Host}
}

func (s *Server) acquire(ip string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active >= s.config.MaxSessions || s.perIP[ip] >= s.config.MaxPerIP {
		return false
	}
	s.active++
	s.perIP[ip]++
	return true
}

func (s *Server) release(ip string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active--
	s.perIP[ip]--
	if s.perIP[ip] == 0 {
		delete(s.perIP, ip)
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/demo/health" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"status":"ok"}`)
		}
		return
	}
	if r.URL.Path != "/demo/ws" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.config.Origin == "" || r.Header.Get("Origin") != s.config.Origin {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		http.Error(w, "websocket upgrade required", http.StatusBadRequest)
		return
	}
	ip := clientIPWithTrusted(r, s.trustedProxies)
	if !s.allowConnRate(ip) {
		http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
		return
	}
	if !s.acquire(ip) {
		http.Error(w, "demo is busy", http.StatusTooManyRequests)
		return
	}
	defer s.release(ip)
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: demoOriginPatterns(s.config.Origin)})
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(2048)
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Minute)
	defer cancel()
	terminal, err := startSession(ctx, s.config.Binary, s.config.TempRoot)
	if err != nil {
		_ = writeStatus(ctx, conn, "error", "Demo could not start")
		return
	}
	defer terminal.Close()
	if writeStatus(ctx, conn, "ready", "") != nil {
		return
	}
	outputDone := make(chan struct{})
	go func() {
		defer close(outputDone)
		buffer := make([]byte, 8192)
		for {
			n, readErr := terminal.ptmx.Read(buffer)
			if n > 0 {
				writeCtx, stop := context.WithTimeout(ctx, 5*time.Second)
				writeErr := conn.Write(writeCtx, websocket.MessageBinary, buffer[:n])
				stop()
				if writeErr != nil {
					cancel()
					return
				}
			}
			if readErr != nil {
				cancel()
				return
			}
		}
	}()
	defer func() { cancel(); terminal.Close(); <-outputDone }()
	window := time.Now()
	messageCount := 0
	for {
		readCtx, stop := context.WithTimeout(ctx, 5*time.Minute)
		kind, data, readErr := conn.Read(readCtx)
		stop()
		if readErr != nil {
			return
		}
		if time.Since(window) >= time.Second {
			window, messageCount = time.Now(), 0
		}
		messageCount++
		if messageCount > 128 {
			_ = conn.Close(websocket.StatusPolicyViolation, "input rate exceeded")
			return
		}
		switch kind {
		case websocket.MessageBinary:
			if len(data) == 0 || len(data) > 1024 {
				_ = conn.Close(websocket.StatusMessageTooBig, "invalid binary payload size")
				return
			}
			if _, err := terminal.ptmx.Write(data); err != nil {
				return
			}
		case websocket.MessageText:
			cols, rows, err := parseResize(data)
			if err != nil {
				_ = conn.Close(websocket.StatusInvalidFramePayloadData, "invalid resize frame")
				return
			}
			if terminal.resize(cols, rows) != nil {
				return
			}
		default:
			_ = conn.Close(websocket.StatusUnsupportedData, "unsupported frame type")
			return
		}
	}
}

func writeStatus(ctx context.Context, conn *websocket.Conn, kind, message string) error {
	data, _ := json.Marshal(map[string]string{"type": kind, "message": message})
	writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return conn.Write(writeCtx, websocket.MessageText, data)
}
