package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/daemon/providers"
	"github.com/aklkbqx/agy-swap/v3/internal/store"
)

// ServerConfig configures the loopback-only unified multi-provider daemon.
type ServerConfig struct {
	Host           string
	Port           int
	Version        string
	HomeDir        string
	ConfigDir      string
	PollInterval   time.Duration
	CoalesceWindow time.Duration
	DryRun         bool
	Registry       *providers.Registry
	HC             HCClient
	Telemetry      TelemetryProvider
	AgyAdapter     *providers.AgyAdapter
	OnTrace        func(stage, event, account, target, outcome string, durationMs int64, data map[string]any)
}

// Server serves the loopback HTTP+WebSocket API and runs the 24/7 supervisor.
type Server struct {
	cfg        ServerConfig
	startedAt  time.Time
	token      string
	tokenPath  string
	discPath   string
	gov        *Governor
	handoff    *HandoffEngine
	supervisor *Supervisor
	hub        *WSHub

	mu              sync.RWMutex
	listener        net.Listener
	httpSrv         *http.Server
	instanceLock    store.FileLock
	lifecycleCtx    context.Context
	lifecycleCancel context.CancelFunc
	pollWG          sync.WaitGroup
	lastSnap        *Snapshot
	snapFlightMu    sync.Mutex
	snapFlight      *snapshotCall
}

type snapshotCall struct {
	done  chan struct{}
	snap  Snapshot
	terms []HCTerminal
}

// ValidateLoopbackHost enforces strictly loopback binding (127.0.0.1 / ::1 / localhost).
func ValidateLoopbackHost(host string) (string, error) {
	h := strings.TrimSpace(host)
	if h == "" {
		return "127.0.0.1", nil
	}
	if strings.EqualFold(h, "localhost") {
		return "127.0.0.1", nil
	}
	ip := net.ParseIP(h)
	if ip == nil || !ip.IsLoopback() {
		return "", fmt.Errorf("refusing non-loopback host %q (only 127.0.0.1 or ::1 allowed)", host)
	}
	return ip.String(), nil
}

func isLoopbackOrigin(origin string) bool {
	origin = strings.TrimSpace(origin)
	if origin == "" {
		return true // non-browser native/CLI/QuickJS clients omit Origin
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// isAllowedLocalRequest reports whether a request may reach the daemon at all.
// Browsers leave Origin out of plain cross-site GETs, so Sec-Fetch-Site is
// checked too. Native clients send neither header.
func isAllowedLocalRequest(r *http.Request) bool {
	return isLoopbackHostHeader(r.Host) && isLoopbackOrigin(r.Header.Get("Origin")) &&
		!strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "cross-site")
}

func generateBootToken() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate swapd token: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

// NewServer constructs a configured loopback daemon server.
func NewServer(cfg ServerConfig) (*Server, error) {
	host, err := ValidateLoopbackHost(cfg.Host)
	if err != nil {
		return nil, err
	}
	cfg.Host = host
	if cfg.Port < 0 || cfg.Port > 65535 {
		return nil, fmt.Errorf("invalid port %d", cfg.Port)
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = time.Duration(DefaultPollInterval) * time.Second
	}
	if cfg.CoalesceWindow <= 0 {
		cfg.CoalesceWindow = defaultCoalesceWindow
	}
	if cfg.Version == "" {
		cfg.Version = "3.0.0"
	}
	if cfg.ConfigDir == "" && cfg.HomeDir != "" {
		cfg.ConfigDir = filepath.Join(cfg.HomeDir, ".gemini", "agy-swap")
	}
	if cfg.Registry == nil {
		cfg.Registry = providers.DefaultRegistry(nil, cfg.HomeDir, cfg.ConfigDir, nil)
	}
	if cfg.AgyAdapter == nil {
		if a, ok := cfg.Registry.Get("agy"); ok {
			cfg.AgyAdapter, _ = a.(*providers.AgyAdapter)
		}
	}
	if cfg.HC == nil {
		cfg.HC = NewExecHCClient("", nil)
	}

	token, err := generateBootToken()
	if err != nil {
		return nil, err
	}
	gov := NewGovernor(cfg.HomeDir)
	handoff := NewHandoffEngine(cfg.HomeDir, cfg.ConfigDir)
	sup := NewSupervisor(cfg.HC, cfg.Registry, gov, handoff, cfg.DryRun)
	hub := NewWSHub(token, cfg.CoalesceWindow)
	hub.allowAuthTry = gov.AllowAuthAttempt
	hub.onAuthFailure = gov.RecordAuthFailure
	hub.onAuthSuccess = gov.RecordAuthSuccess
	sup.SetEventSink(hub.Publish)

	s := &Server{
		cfg:        cfg,
		startedAt:  time.Now().UTC(),
		token:      token,
		tokenPath:  filepath.Join(cfg.ConfigDir, "swapd.token"),
		discPath:   filepath.Join(cfg.ConfigDir, "swapd.json"),
		gov:        gov,
		handoff:    handoff,
		supervisor: sup,
		hub:        hub,
	}
	return s, nil
}

// Token returns the per-boot bearer token (for in-process tests only; never log).
func (s *Server) Token() string { return s.token }

// Governor returns the unified circuit-breaker and resource governor.
func (s *Server) Governor() *Governor { return s.gov }

// Supervisor returns the turn-boundary hc supervisor.
func (s *Server) Supervisor() *Supervisor { return s.supervisor }

// Addr returns the bound loopback address once Start has been called.
func (s *Server) Addr() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.listener == nil {
		return ""
	}
	return s.listener.Addr().String()
}

// Start binds the loopback TCP listener, writes atomic 0600 discovery + token
// files, and starts serving HTTP+WS plus the periodic supervisor loop.
func (s *Server) Start(ctx context.Context) (DiscoveryInfo, error) {
	var instLock store.FileLock
	if strings.TrimSpace(s.cfg.ConfigDir) != "" {
		lockPath := filepath.Join(s.cfg.ConfigDir, "swapd.lock")
		lck, lerr := store.TryAcquireFileLock(lockPath)
		if lerr != nil {
			if errors.Is(lerr, store.ErrLockBusy) {
				return DiscoveryInfo{}, errors.New("another agy-swap serve instance is already running")
			}
			return DiscoveryInfo{}, fmt.Errorf("acquire daemon lock: %w", lerr)
		}
		instLock = lck
	}

	addr := net.JoinHostPort(s.cfg.Host, fmt.Sprintf("%d", s.cfg.Port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		if instLock != nil {
			_ = instLock.Close()
		}
		return DiscoveryInfo{}, fmt.Errorf("listen %s: %w", addr, err)
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		if instLock != nil {
			_ = instLock.Close()
		}
		return DiscoveryInfo{}, errors.New("unexpected non-TCP listener")
	}

	info := DiscoveryInfo{
		Version:   DiscoveryVersion,
		PID:       os.Getpid(),
		Host:      s.cfg.Host,
		Port:      tcpAddr.Port,
		StartedAt: s.startedAt.Format(time.RFC3339),
		TokenFile: s.tokenPath,
	}
	if err := s.writeDiscoveryFiles(info); err != nil {
		_ = ln.Close()
		if instLock != nil {
			_ = instLock.Close()
		}
		return DiscoveryInfo{}, err
	}

	mux := s.routes()
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	lifecycleCtx, lifecycleCancel := context.WithCancel(ctx)
	s.mu.Lock()
	s.listener = ln
	s.httpSrv = srv
	s.instanceLock = instLock
	s.lifecycleCtx = lifecycleCtx
	s.lifecycleCancel = lifecycleCancel
	s.mu.Unlock()

	go func() {
		_ = srv.Serve(ln)
	}()
	s.pollWG.Add(1)
	go func() {
		defer s.pollWG.Done()
		s.runPollLoop(lifecycleCtx)
	}()

	return info, nil
}

// Shutdown gracefully drains HTTP/WS connections and cleans up swapd.json and swapd.token.
func (s *Server) Shutdown(ctx context.Context) error {
	s.hub.Close()
	s.mu.Lock()
	srv := s.httpSrv
	s.httpSrv = nil
	s.listener = nil
	cancel := s.lifecycleCancel
	s.lifecycleCancel = nil
	instLock := s.instanceLock
	s.instanceLock = nil
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}

	var err error
	if srv != nil {
		err = srv.Shutdown(ctx)
	}

	pollDone := make(chan struct{})
	go func() {
		s.pollWG.Wait()
		close(pollDone)
	}()
	select {
	case <-pollDone:
	case <-ctx.Done():
	}

	s.cleanupDiscoveryFiles()
	if instLock != nil {
		_ = instLock.Close()
	}
	return err
}

func (s *Server) writeDiscoveryFiles(info DiscoveryInfo) error {
	if s.cfg.ConfigDir == "" {
		return nil
	}
	if err := store.EnsurePrivateDir(s.cfg.ConfigDir); err != nil {
		return err
	}
	if err := store.AtomicWrite(s.tokenPath, []byte(s.token+"\n"), 0o600); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	return store.AtomicWrite(s.discPath, append(raw, '\n'), 0o600)
}

func (s *Server) cleanupDiscoveryFiles() {
	if s.discPath != "" {
		if raw, err := os.ReadFile(s.discPath); err == nil {
			var info DiscoveryInfo
			if json.Unmarshal(raw, &info) == nil && info.PID > 0 && info.PID != os.Getpid() {
				return
			}
		}
		_ = os.Remove(s.discPath) // best-effort shutdown cleanup; file may already be removed
	}
	if s.tokenPath != "" {
		_ = os.Remove(s.tokenPath) // best-effort shutdown cleanup; token may already be removed
	}
}

func (s *Server) runPollLoop(ctx context.Context) {
	ticker := time.NewTicker(s.cfg.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			tickCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
			snap, terms := s.collectSnapshotWithTerms(tickCtx)
			if len(s.supervisor.EvaluateOnceWithTerminals(tickCtx, snap, terms)) > 0 {
				snap, _ = s.collectSnapshotWithTerms(tickCtx)
			}
			cancel()
			s.hub.Publish(Event{Type: "snapshot", Data: snap})
		}
	}
}

// CollectSnapshot gathers normalized state across all providers, merges hc
// fleet telemetry, syncs external breaker signals, and caches the result.
func (s *Server) CollectSnapshot(ctx context.Context) Snapshot {
	snap, _ := s.collectSnapshotWithTerms(ctx)
	return snap
}

func (s *Server) collectSnapshotWithTerms(ctx context.Context) (Snapshot, []HCTerminal) {
	s.snapFlightMu.Lock()
	if call := s.snapFlight; call != nil {
		s.snapFlightMu.Unlock()
		select {
		case <-call.done:
			return call.snap, call.terms
		case <-ctx.Done():
			s.mu.RLock()
			last := s.lastSnap
			s.mu.RUnlock()
			if last != nil {
				return *last, nil
			}
			return Snapshot{}, nil
		}
	}
	call := &snapshotCall{done: make(chan struct{})}
	s.snapFlight = call
	s.snapFlightMu.Unlock()

	defer func() {
		s.snapFlightMu.Lock()
		if s.snapFlight == call {
			s.snapFlight = nil
		}
		s.snapFlightMu.Unlock()
		close(call.done)
	}()

	// Derive from server lifecycle with a bounded timeout instead of stripping
	// deadline/cancellation via WithoutCancel, so a cancelled HTTP client does
	// not abort shared collection for other waiters, while stuck subprocesses
	// still time out and Shutdown aborts in-flight collection promptly.
	s.mu.RLock()
	baseCtx := s.lifecycleCtx
	s.mu.RUnlock()
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	flightCtx, cancel := context.WithTimeout(baseCtx, 25*time.Second)
	defer cancel()
	provs, warnings := s.cfg.Registry.CollectAll(flightCtx)
	globalAgyAuto := false
	for _, p := range provs {
		if p.ID == "agy" {
			globalAgyAuto = p.AutoSwapEnabled
		}
		s.gov.SyncProviderBreaker(p.ID, p.BreakerOpen, p.BreakerReason)
	}

	var localSessions []FleetSession
	var memBudget MemoryBudget
	if s.cfg.Telemetry != nil {
		localSessions, memBudget = s.cfg.Telemetry.LocalSessions(flightCtx)
	}
	fleet, terms := s.supervisor.MergeFleetWithTerms(flightCtx, localSessions)
	if fleet == nil {
		fleet = []FleetSession{}
	}
	handoffs := s.handoff.ListHandoffs(20)
	if handoffs == nil {
		handoffs = []HandoffSummary{}
	}
	chains := s.handoff.ListChains(20)
	if chains == nil {
		chains = []HandoffChainSummary{}
	}

	snap := Snapshot{
		GeneratedAt:  time.Now().UTC().Format(time.RFC3339),
		Providers:    provs,
		Fleet:        fleet,
		MemoryBudget: memBudget,
		Handoffs:     handoffs,
		Chains:       chains,
		Breaker:      s.gov.State(),
		AutoSwap:     s.supervisor.Summary(globalAgyAuto, fleet),
		Warnings:     warnings,
	}
	s.mu.Lock()
	snapCopy := snap
	s.lastSnap = &snapCopy
	s.mu.Unlock()
	call.snap = snap
	call.terms = terms
	return snap, terms
}

func (s *Server) traceDaemon(event, account, target, outcome string, durationMs int64, data map[string]any) {
	if s == nil || s.cfg.OnTrace == nil {
		return
	}
	s.cfg.OnTrace("daemon", event, account, target, outcome, durationMs, data)
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/health", s.handleHealth)
	mux.HandleFunc("/v1/snapshot", s.requireAuth(s.handleSnapshot))
	mux.HandleFunc("/v1/refresh", s.requireAuth(s.handleRefresh))
	mux.HandleFunc("/v1/swap", s.requireAuth(s.handleSwap))
	mux.HandleFunc("/v1/auto-swap", s.requireAuth(s.handleAutoSwap))
	mux.HandleFunc("/v1/handoff", s.requireAuth(s.handleHandoff))
	mux.HandleFunc("/v1/breaker/reset", s.requireAuth(s.handleBreakerReset))
	mux.HandleFunc("/v1/history", s.requireAuth(s.handleHistory))
	mux.HandleFunc("/v1/doctor", s.requireAuth(s.handleDoctor))
	mux.HandleFunc("/v1/events", func(w http.ResponseWriter, r *http.Request) {
		s.hub.ServeWS(w, r, s.CollectSnapshot)
	})
	return mux
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isAllowedLocalRequest(r) {
			writeEnvelope(w, http.StatusForbidden, APIEnvelope{OK: false, Error: "cross-origin or non-loopback host rejected"})
			return
		}
		// Check the token first. The cooldown is for failed attempts, and any
		// local process can cause those, so it must not lock out a valid client.
		if !s.isAuthorizedRequest(r) {
			if s.gov != nil {
				if ok, wait := s.gov.AllowAuthAttempt(); !ok {
					writeEnvelope(w, http.StatusTooManyRequests, APIEnvelope{
						OK:    false,
						Error: fmt.Sprintf("too many failed auth attempts; retry in %s", wait.Round(time.Second)),
					})
					return
				}
				s.gov.RecordAuthFailure()
			}
			writeEnvelope(w, http.StatusUnauthorized, APIEnvelope{OK: false, Error: "unauthorized"})
			return
		}
		if s.gov != nil {
			s.gov.RecordAuthSuccess()
		}
		next(w, r)
	}
}

func extractAuthToken(r *http.Request) string {
	if r == nil {
		return ""
	}
	if tok := strings.TrimSpace(r.Header.Get("X-Swap-Token")); tok != "" {
		return tok
	}
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(authz), "bearer ") {
		return strings.TrimSpace(authz[7:])
	}
	return ""
}

func (s *Server) isAuthorizedRequest(r *http.Request) bool {
	tok := extractAuthToken(r)
	if tok == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(tok), []byte(s.token)) == 1
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if !isAllowedLocalRequest(r) {
		writeEnvelope(w, http.StatusForbidden, APIEnvelope{OK: false, Error: "cross-origin or non-loopback host rejected"})
		return
	}
	if r.Method != http.MethodGet {
		writeEnvelope(w, http.StatusMethodNotAllowed, APIEnvelope{OK: false, Error: "method not allowed"})
		return
	}
	if s.gov != nil {
		if ok, wait := s.gov.AllowRoute("/v1/health"); !ok {
			writeEnvelope(w, http.StatusTooManyRequests, APIEnvelope{
				OK:    false,
				Error: fmt.Sprintf("health rate-limited; retry in %s", wait.Round(time.Second)),
			})
			return
		}
	}
	uptime := int64(time.Since(s.startedAt).Seconds())
	if uptime < 0 {
		uptime = 0
	}
	writeEnvelope(w, http.StatusOK, APIEnvelope{
		OK: true,
		Data: map[string]any{
			"status":     "ok",
			"version":    s.cfg.Version,
			"uptime_sec": uptime,
		},
	})
}

func (s *Server) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeEnvelope(w, http.StatusMethodNotAllowed, APIEnvelope{OK: false, Error: "method not allowed"})
		return
	}
	snap := s.CollectSnapshot(r.Context())
	writeEnvelope(w, http.StatusOK, APIEnvelope{OK: true, Data: snap, Warnings: snap.Warnings})
}

func (s *Server) handleRefresh(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeEnvelope(w, http.StatusMethodNotAllowed, APIEnvelope{OK: false, Error: "method not allowed"})
		return
	}
	var req RefreshRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	req.Provider = strings.TrimSpace(req.Provider)
	var singleAdapter providers.ProviderAdapter
	if req.Provider != "" {
		var ok bool
		singleAdapter, ok = s.cfg.Registry.Get(req.Provider)
		if !ok {
			writeEnvelope(w, http.StatusNotFound, APIEnvelope{OK: false, Error: "provider not found: " + req.Provider})
			return
		}
	}
	if ok, wait := s.gov.AllowRefresh(req.Provider); !ok {
		writeEnvelope(w, http.StatusTooManyRequests, APIEnvelope{
			OK:    false,
			Error: fmt.Sprintf("refresh rate-limited; retry in %s", wait.Round(time.Second)),
		})
		return
	}
	if req.Provider != "" {
		if _, err := singleAdapter.Refresh(r.Context()); err != nil {
			writeEnvelope(w, http.StatusBadGateway, APIEnvelope{OK: false, Error: err.Error()})
			return
		}
	} else {
		adapters := s.cfg.Registry.List()
		var wg sync.WaitGroup
		var errMu sync.Mutex
		var refreshErrs []string
		for _, adapter := range adapters {
			wg.Add(1)
			go func(a providers.ProviderAdapter) {
				defer wg.Done()
				if _, err := a.Refresh(r.Context()); err != nil {
					errMu.Lock()
					refreshErrs = append(refreshErrs, a.ID()+": "+err.Error())
					errMu.Unlock()
				}
			}(adapter)
		}
		wg.Wait()
		if len(refreshErrs) > 0 {
			writeEnvelope(w, http.StatusBadGateway, APIEnvelope{OK: false, Error: strings.Join(refreshErrs, "; ")})
			return
		}
	}
	snap := s.CollectSnapshot(r.Context())
	s.hub.Publish(Event{Type: "snapshot", Data: snap})
	writeEnvelope(w, http.StatusOK, APIEnvelope{OK: true, Data: snap, Warnings: snap.Warnings})
}

func (s *Server) handleSwap(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeEnvelope(w, http.StatusMethodNotAllowed, APIEnvelope{OK: false, Error: "method not allowed"})
		return
	}
	if s.gov != nil {
		if ok, wait := s.gov.AllowRoute("/v1/swap"); !ok {
			writeEnvelope(w, http.StatusTooManyRequests, APIEnvelope{
				OK:    false,
				Error: fmt.Sprintf("swap rate-limited; retry in %s", wait.Round(time.Second)),
			})
			return
		}
	}
	var req providers.SwapRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	if req.Provider == "" {
		req.Provider = "agy"
	}
	if s.cfg.DryRun {
		req.DryRun = true
	}
	if err := s.gov.CheckSwapAllowed(req.Provider, req.Force); err != nil {
		writeEnvelope(w, http.StatusConflict, APIEnvelope{OK: false, Error: err.Error()})
		return
	}
	adapter, ok := s.cfg.Registry.Get(req.Provider)
	if !ok {
		writeEnvelope(w, http.StatusNotFound, APIEnvelope{OK: false, Error: "provider not found: " + req.Provider})
		return
	}

	// Active-Turn Guard for global swaps unless force=true.
	if !strings.EqualFold(req.Mode, "isolated") && !req.Force {
		snap := s.CollectSnapshot(r.Context())
		if working := CountWorkingPanes(snap.Fleet, req.Provider); working > 0 {
			writeEnvelope(w, http.StatusConflict, APIEnvelope{
				OK:    false,
				Error: fmt.Sprintf("%d %s pane(s) actively working; pass force=true or use POST /v1/handoff at turn boundary", working, req.Provider),
			})
			return
		}
	}

	res, err := adapter.Swap(r.Context(), req)
	if err != nil {
		writeEnvelope(w, http.StatusBadGateway, APIEnvelope{OK: false, Data: res, Error: err.Error()})
		return
	}
	s.hub.Publish(Event{Type: "swap_event", Data: res})
	snap := s.CollectSnapshot(r.Context())
	s.hub.Publish(Event{Type: "snapshot", Data: snap})
	writeEnvelope(w, http.StatusOK, APIEnvelope{OK: true, Data: res, Warnings: res.Warnings})
}

func (s *Server) handleAutoSwap(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeEnvelope(w, http.StatusMethodNotAllowed, APIEnvelope{OK: false, Error: "method not allowed"})
		return
	}
	if s.gov != nil {
		if ok, wait := s.gov.AllowRoute("/v1/auto-swap"); !ok {
			writeEnvelope(w, http.StatusTooManyRequests, APIEnvelope{
				OK:    false,
				Error: fmt.Sprintf("auto-swap rate-limited; retry in %s", wait.Round(time.Second)),
			})
			return
		}
	}
	var req AutoSwapRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	scope := strings.ToLower(strings.TrimSpace(req.Scope))
	if scope == "" {
		if req.TerminalID != "" {
			scope = "pane"
		} else {
			scope = "global"
		}
	}
	if scope == "pane" {
		if err := s.supervisor.TogglePaneAutoSwap(r.Context(), req); err != nil {
			writeEnvelope(w, http.StatusBadRequest, APIEnvelope{OK: false, Error: err.Error()})
			return
		}
	} else {
		if s.cfg.AgyAdapter == nil {
			writeEnvelope(w, http.StatusNotImplemented, APIEnvelope{OK: false, Error: "agy adapter unavailable"})
			return
		}
		if err := s.cfg.AgyAdapter.ToggleAutoSwap(r.Context(), req.Enabled); err != nil {
			writeEnvelope(w, http.StatusBadGateway, APIEnvelope{OK: false, Error: err.Error()})
			return
		}
	}
	snap := s.CollectSnapshot(r.Context())
	s.hub.Publish(Event{Type: "snapshot", Data: snap})
	writeEnvelope(w, http.StatusOK, APIEnvelope{
		OK: true,
		Data: map[string]any{
			"scope":          scope,
			"terminal_id":    req.TerminalID,
			"enabled":        req.Enabled,
			"failover_chain": req.FailoverChain,
		},
	})
}

func (s *Server) handleHandoff(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeEnvelope(w, http.StatusMethodNotAllowed, APIEnvelope{OK: false, Error: "method not allowed"})
		return
	}
	if s.gov != nil {
		if ok, wait := s.gov.AllowRoute("/v1/handoff"); !ok {
			writeEnvelope(w, http.StatusTooManyRequests, APIEnvelope{
				OK:    false,
				Error: fmt.Sprintf("handoff rate-limited; retry in %s", wait.Round(time.Second)),
			})
			return
		}
	}
	var req HandoffRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	if err := s.gov.CheckSwapAllowed(req.TargetProvider, req.Force); err != nil {
		writeEnvelope(w, http.StatusConflict, APIEnvelope{OK: false, Error: err.Error()})
		return
	}
	if !req.DryRun && !req.Force && isGlobalProviderAccount(req.TargetProvider, req.TargetAccount) {
		snap := s.CollectSnapshot(r.Context())
		if working := CountWorkingPanes(snap.Fleet, req.TargetProvider); working > 0 {
			writeEnvelope(w, http.StatusConflict, APIEnvelope{
				OK:    false,
				Error: fmt.Sprintf("refusing global %s handoff while %d pane(s) are working (set force:true to override)", req.TargetProvider, working),
			})
			return
		}
	}
	res, err := s.supervisor.ExecuteHandoff(r.Context(), req)
	if err != nil {
		s.traceDaemon("handoff", req.TargetProvider, req.TargetAccount, err.Error(), 0, map[string]any{
			"terminal_id": req.TerminalID,
			"dry_run":     req.DryRun,
		})
		writeEnvelope(w, http.StatusBadRequest, APIEnvelope{OK: false, Data: res, Error: err.Error()})
		return
	}
	s.traceDaemon("handoff", req.TargetProvider, req.TargetAccount, "ok", 0, map[string]any{
		"terminal_id": req.TerminalID,
		"dry_run":     req.DryRun,
		"placement":   res.Placement,
		"executed":    res.Executed,
	})
	snap := s.CollectSnapshot(r.Context())
	s.hub.Publish(Event{Type: "snapshot", Data: snap})
	writeEnvelope(w, http.StatusOK, APIEnvelope{OK: true, Data: res, Warnings: res.Warnings})
}

func (s *Server) handleBreakerReset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeEnvelope(w, http.StatusMethodNotAllowed, APIEnvelope{OK: false, Error: "method not allowed"})
		return
	}
	if s.gov != nil {
		if ok, wait := s.gov.AllowRoute("/v1/breaker/reset"); !ok {
			writeEnvelope(w, http.StatusTooManyRequests, APIEnvelope{
				OK:    false,
				Error: fmt.Sprintf("breaker reset rate-limited; retry in %s", wait.Round(time.Second)),
			})
			return
		}
	}
	var req BreakerResetRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	if (req.Provider == "" || strings.EqualFold(req.Provider, "agy")) && s.cfg.AgyAdapter != nil {
		if err := s.cfg.AgyAdapter.ResetBreaker(r.Context()); err != nil {
			s.traceDaemon("breaker_reset", req.Provider, "", "error", 0, map[string]any{"error": err.Error()})
			writeEnvelope(w, http.StatusInternalServerError, APIEnvelope{OK: false, Error: "breaker was not reset: " + err.Error()})
			return
		}
	}
	s.gov.Reset(req.Provider)
	st := s.gov.State()
	s.traceDaemon("breaker_reset", req.Provider, "", "ok", 0, map[string]any{
		"host_open": st.HostOpen,
	})
	s.hub.Publish(Event{Type: "alert", Data: map[string]any{"event": "breaker_reset", "breaker": st}})
	writeEnvelope(w, http.StatusOK, APIEnvelope{OK: true, Data: map[string]any{"reset": true, "breaker": st}})
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeEnvelope(w, http.StatusMethodNotAllowed, APIEnvelope{OK: false, Error: "method not allowed"})
		return
	}
	var events, forecast any
	if s.cfg.Telemetry != nil {
		var err error
		events, forecast, err = s.cfg.Telemetry.HistoryAndForecast(r.Context(), 50)
		if err != nil {
			writeEnvelope(w, http.StatusInternalServerError, APIEnvelope{OK: false, Error: err.Error()})
			return
		}
	}
	writeEnvelope(w, http.StatusOK, APIEnvelope{
		OK: true,
		Data: map[string]any{
			"events":   events,
			"history":  events,
			"forecast": forecast,
		},
	})
}

func (s *Server) handleDoctor(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeEnvelope(w, http.StatusMethodNotAllowed, APIEnvelope{OK: false, Error: "method not allowed"})
		return
	}
	checks := []providers.DoctorCheck{}
	healthy := true
	for _, adapter := range s.cfg.Registry.List() {
		for _, chk := range adapter.Doctor(r.Context()) {
			if chk.Status == "error" {
				healthy = false
			}
			checks = append(checks, chk)
		}
	}
	hcStatus, hcMsg := "ok", "herdr-core (hc) available"
	if s.cfg.HC == nil || !s.cfg.HC.Available() {
		hcStatus, hcMsg = "warning", "hc not found on PATH (pane supervision disabled)"
	}
	checks = append(checks, providers.DoctorCheck{Provider: "daemon", Name: "herdr-core", Status: hcStatus, Message: hcMsg})
	st := s.gov.State()
	if st.HostOpen {
		healthy = false
		checks = append(checks, providers.DoctorCheck{Provider: "daemon", Name: "breaker", Status: "error", Message: "host breaker open: " + st.HostReason})
	}
	writeEnvelope(w, http.StatusOK, APIEnvelope{
		OK: healthy,
		Data: map[string]any{
			"healthy": healthy,
			"breaker": st,
			"checks":  checks,
		},
	})
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	defer func() { _ = r.Body.Close() }()
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256*1024))
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("invalid JSON body: trailing content disallowed")
	}
	return nil
}

func writeDecodeError(w http.ResponseWriter, err error) {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		writeEnvelope(w, http.StatusRequestEntityTooLarge, APIEnvelope{OK: false, Error: "request body too large"})
		return
	}
	writeEnvelope(w, http.StatusBadRequest, APIEnvelope{OK: false, Error: err.Error()})
}

func writeEnvelope(w http.ResponseWriter, status int, env APIEnvelope) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(env)
}

func escapeXMLText(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// GenerateLaunchAgentPlist emits a ready-to-install macOS LaunchAgent plist XML
// for `agy-swap serve` (prints to stdout only — never loads via launchctl).
func GenerateLaunchAgentPlist(binaryPath, homeDir string, port int) string {
	if strings.TrimSpace(binaryPath) == "" {
		binaryPath = filepath.Join(homeDir, ".local", "bin", "agy-swap")
	}
	if port <= 0 {
		port = DefaultPort
	}
	logDir := filepath.Join(homeDir, ".gemini", "agy-swap", "logs")
	escBin := escapeXMLText(binaryPath)
	escHome := escapeXMLText(homeDir)
	escLogDir := escapeXMLText(logDir)
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>com.aklkbqx.agy-swapd</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>serve</string>
    <string>--host</string>
    <string>127.0.0.1</string>
    <string>--port</string>
    <string>%d</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>PATH</key>
    <string>%s/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin</string>
  </dict>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>StandardOutPath</key>
  <string>%s/swapd.out.log</string>
  <key>StandardErrorPath</key>
  <string>%s/swapd.err.log</string>
</dict>
</plist>
`, escBin, port, escHome, escLogDir, escLogDir)
}
