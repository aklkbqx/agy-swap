package app

import (
	"context"
	"crypto/tls"
	"net/http"
	"sync"
	"time"
)

const defaultAccountTransportPoolCap = 64

type isolatedAccountTransportKey struct{}

// accountTransport holds per-account isolated HTTP clients so requests for one
// Google account can reuse HTTP/2 connections and TLS session tickets while
// never sharing TCP sockets, TLS caches, or DoH dialers across accounts.
type accountTransport struct {
	mu        sync.Mutex
	base      *http.Transport
	timeout   time.Duration
	client    *http.Client
	dohClient *http.Client
	insecure  *http.Client
	lastUsed  time.Time
	useSeq    uint64
}

func newAccountTransport(base *http.Transport, timeout time.Duration, enableSessionCache bool) *accountTransport {
	tr := base.Clone()
	tr.ForceAttemptHTTP2 = true
	tr.DisableKeepAlives = false
	tr.MaxIdleConns = 4
	tr.MaxIdleConnsPerHost = 2
	tr.IdleConnTimeout = 90 * time.Second
	if tr.TLSClientConfig != nil {
		tr.TLSClientConfig = tr.TLSClientConfig.Clone()
	} else {
		tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	if tr.TLSClientConfig.MinVersion == 0 {
		tr.TLSClientConfig.MinVersion = tls.VersionTLS12
	}
	if enableSessionCache {
		tr.TLSClientConfig.ClientSessionCache = tls.NewLRUClientSessionCache(4)
	} else {
		tr.TLSClientConfig.ClientSessionCache = nil
	}
	dohTr := newDoHBackedTransport(tr)
	return &accountTransport{
		base:      base,
		timeout:   timeout,
		client:    &http.Client{Transport: tr, Timeout: timeout, CheckRedirect: disallowHTTPRedirects},
		dohClient: &http.Client{Transport: dohTr, Timeout: timeout, CheckRedirect: disallowHTTPRedirects},
	}
}

func (a *accountTransport) insecureClient() *http.Client {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.insecure != nil {
		return a.insecure
	}
	var src *http.Transport
	if a.client != nil {
		src, _ = a.client.Transport.(*http.Transport)
	}
	if src == nil {
		src = a.base
	}
	if src == nil {
		return nil
	}
	tr := src.Clone()
	if tr.TLSClientConfig != nil {
		tr.TLSClientConfig = tr.TLSClientConfig.Clone()
	} else {
		tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	tr.TLSClientConfig.InsecureSkipVerify = true // explicit user opt-in only
	a.insecure = &http.Client{Transport: tr, Timeout: a.timeout, CheckRedirect: disallowHTTPRedirects}
	return a.insecure
}

func (a *accountTransport) closeIdle() {
	if a == nil {
		return
	}
	a.mu.Lock()
	client := a.client
	dohClient := a.dohClient
	insecure := a.insecure
	a.mu.Unlock()
	closeClientIdleConnections(client)
	closeClientIdleConnections(dohClient)
	closeClientIdleConnections(insecure)
}

func closeClientIdleConnections(client *http.Client) {
	if client != nil {
		client.CloseIdleConnections()
	}
}

type accountTransportPool struct {
	mu         sync.Mutex
	maxEntries int
	now        func() time.Time
	seq        uint64
	entries    map[string]*accountTransport
}

func (p *accountTransportPool) currentTime() time.Time {
	if p.now != nil {
		return p.now()
	}
	return time.Now()
}

func (p *accountTransportPool) capLimit() int {
	if p.maxEntries > 0 {
		return p.maxEntries
	}
	return defaultAccountTransportPoolCap
}

func (p *accountTransportPool) evictOldestLocked() *accountTransport {
	var oldestKey string
	var oldest *accountTransport
	for key, entry := range p.entries {
		if oldest == nil ||
			entry.lastUsed.Before(oldest.lastUsed) ||
			(entry.lastUsed.Equal(oldest.lastUsed) && entry.useSeq < oldest.useSeq) {
			oldestKey = key
			oldest = entry
		}
	}
	if oldest != nil {
		delete(p.entries, oldestKey)
	}
	return oldest
}

func (p *accountTransportPool) get(email string, base *http.Transport, timeout time.Duration) *accountTransport {
	var evicted []*accountTransport

	p.mu.Lock()
	now := p.currentTime()
	p.seq++
	seq := p.seq
	if p.entries == nil {
		p.entries = make(map[string]*accountTransport)
	}
	if existing, ok := p.entries[email]; ok {
		if existing.base == base && existing.timeout == timeout {
			existing.lastUsed = now
			existing.useSeq = seq
			p.mu.Unlock()
			return existing
		}
		delete(p.entries, email)
		evicted = append(evicted, existing)
	}
	limit := p.capLimit()
	for len(p.entries) >= limit {
		if old := p.evictOldestLocked(); old != nil {
			evicted = append(evicted, old)
		} else {
			break
		}
	}
	entry := newAccountTransport(base, timeout, true)
	entry.lastUsed = now
	entry.useSeq = seq
	p.entries[email] = entry
	p.mu.Unlock()

	for _, old := range evicted {
		old.closeIdle()
	}
	return entry
}

func (p *accountTransportPool) closeIdleAll() {
	p.mu.Lock()
	entries := make([]*accountTransport, 0, len(p.entries))
	for _, entry := range p.entries {
		entries = append(entries, entry)
	}
	p.mu.Unlock()
	for _, entry := range entries {
		entry.closeIdle()
	}
}

// withIsolatedAccountFor binds a pooled per-account transport to ctx so calls
// for the same account reuse HTTP/2 connections and TLS session tickets while
// distinct accounts never share sockets, TLS caches, or DoH dialers. When email
// is empty, it falls back to an ephemeral isolated transport.
func (h *HTTPService) withIsolatedAccountFor(ctx context.Context, email string) (context.Context, func()) {
	if h == nil || h.client == nil {
		return ctx, func() {}
	}
	key := normalizeEmail(email)
	if key == "" {
		return h.withIsolatedAccount(ctx)
	}
	base, ok := h.client.Transport.(*http.Transport)
	if !ok || base == nil {
		return ctx, func() {}
	}
	entry := h.accountPool.get(key, base, h.client.Timeout)
	return context.WithValue(ctx, isolatedAccountTransportKey{}, entry), func() {}
}

// CloseIdleAccountTransports closes idle connections across all pooled
// per-account transports.
func (h *HTTPService) CloseIdleAccountTransports() {
	if h == nil {
		return
	}
	h.accountPool.closeIdleAll()
}

// CloseIdleConnections closes idle connections on shared and per-account
// transports.
func (h *HTTPService) CloseIdleConnections() {
	if h == nil {
		return
	}
	h.CloseIdleAccountTransports()
	closeClientIdleConnections(h.client)
	closeClientIdleConnections(h.dohClient)
	closeClientIdleConnections(h.insecure)
}

func (h *HTTPService) activeAccountTransportFor(request *http.Request) *accountTransport {
	if request == nil {
		return nil
	}
	iso, _ := request.Context().Value(isolatedAccountTransportKey{}).(*accountTransport)
	return iso
}
