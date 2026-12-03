package providers

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"sort"
	"strings"
	"sync"
)

// OSCommandRunner executes real OS subprocesses with bounded context timeouts.
type OSCommandRunner struct{}

func (OSCommandRunner) Run(ctx context.Context, name string, args ...string) ([]byte, []byte, int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
		} else {
			code = 1
		}
	}
	return stdout.Bytes(), stderr.Bytes(), code, err
}

func (OSCommandRunner) LookPath(file string) (string, error) {
	return exec.LookPath(file)
}

// Registry coordinates all registered AI provider adapters and collects their
// snapshots concurrently with strict per-provider error isolation.
type Registry struct {
	mu       sync.RWMutex
	order    []string
	adapters map[string]ProviderAdapter
}

func NewRegistry(adapters ...ProviderAdapter) *Registry {
	r := &Registry{adapters: make(map[string]ProviderAdapter, len(adapters))}
	for _, a := range adapters {
		r.Register(a)
	}
	return r
}

func (r *Registry) Register(adapter ProviderAdapter) {
	if adapter == nil {
		return
	}
	id := strings.ToLower(strings.TrimSpace(adapter.ID()))
	if id == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.adapters[id]; !exists {
		r.order = append(r.order, id)
	}
	r.adapters[id] = adapter
}

func (r *Registry) Get(id string) (ProviderAdapter, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	a, ok := r.adapters[strings.ToLower(strings.TrimSpace(id))]
	return a, ok
}

func (r *Registry) List() []ProviderAdapter {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]ProviderAdapter, 0, len(r.order))
	for _, id := range r.order {
		if a, ok := r.adapters[id]; ok {
			out = append(out, a)
		}
	}
	return out
}

// CollectAll snapshots every registered provider in parallel while isolating
// per-provider failures so one degraded provider never breaks the snapshot.
func (r *Registry) CollectAll(ctx context.Context) ([]ProviderSnapshot, []string) {
	adapters := r.List()
	results := make([]ProviderSnapshot, len(adapters))
	warnings := make([]string, len(adapters))

	var wg sync.WaitGroup
	for i, adapter := range adapters {
		wg.Add(1)
		go func(idx int, a ProviderAdapter) {
			defer wg.Done()
			snap, err := a.Snapshot(ctx)
			if err != nil {
				results[idx] = ProviderSnapshot{
					ID:        a.ID(),
					Name:      a.ID(),
					Available: false,
					Health:    HealthUnknown,
					Accounts:  []AccountSnapshot{},
					Stale:     true,
					Warnings:  []string{err.Error()},
				}
				warnings[idx] = a.ID() + ": " + err.Error()
				return
			}
			if snap.Accounts == nil {
				snap.Accounts = []AccountSnapshot{}
			}
			results[idx] = snap
		}(i, adapter)
	}
	wg.Wait()

	var allWarnings []string
	for _, w := range warnings {
		if w != "" {
			allWarnings = append(allWarnings, w)
		}
	}
	sort.Strings(allWarnings)
	return results, allWarnings
}

// DefaultRegistry wires all standard providers (agy, claude, codex, gemini,
// plus declarative generic providers such as kimi/opencode).
func DefaultRegistry(bridge AgyBridge, homeDir, agyConfigDir string, runner CommandRunner) *Registry {
	if runner == nil {
		runner = OSCommandRunner{}
	}
	agy := NewAgyAdapter(bridge, homeDir, agyConfigDir, runner)
	claude := NewClaudeAdapter(runner)
	codex := NewCodexAdapter(homeDir, runner)
	gemini := NewGeminiAdapter(homeDir, agy, runner)

	reg := NewRegistry(agy, claude, codex, gemini)
	for _, spec := range LoadGenericSpecs(homeDir, agyConfigDir) {
		reg.Register(NewGenericAdapter(spec, runner))
	}
	return reg
}
