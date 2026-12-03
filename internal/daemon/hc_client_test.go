package daemon

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
)

type fakeHCRunner struct {
	mu      sync.Mutex
	calls   [][]string
	handler func(args []string) ([]byte, []byte, int, error)
}

func (f *fakeHCRunner) LookPath(name string) (string, error) {
	if name == "hc" {
		return "/usr/local/bin/hc", nil
	}
	return "", errors.New("not found")
}

func (f *fakeHCRunner) Run(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
	f.mu.Lock()
	cp := append([]string(nil), args...)
	f.calls = append(f.calls, cp)
	h := f.handler
	f.mu.Unlock()
	if h == nil {
		return nil, nil, 1, errors.New("no handler")
	}
	return h(cp)
}

func TestExecHCClientRealWireSchemasAndEnrichment(t *testing.T) {
	// Exact wire fixtures observed from live `hc ls --json` and `hc get <addr> --json`.
	const hcLSFixture = `{
		"hidden_finished": 89,
		"machines": [{"name":"macbook","state":"connected"}],
		"terminals": [
			{"address":"t2f","agent":"antigravity","cwd":"/work/prodtasky","state":"live","status":"idle","turn":21,"where":"prodtasky / run"},
			{"address":"t1f","agent":"zsh","cwd":"/work/myCubeKub","state":"live","turn":0,"where":"myCubeKub / log_server"},
			{"address":"t9d","agent":"claude","cwd":"/work/done-repo","state":"live","status":"done","turn":4},
			{"address":"told","agent":"zsh","cwd":"/work/old","state":"finished","status":"done","turn":1}
		]
	}`
	const hcGetT2F = `{
		"address":"t2f",
		"argv":["/bin/zsh","-l"],
		"cwd":"/work/prodtasky",
		"foreground":{"argv":["/Users/u/.local/bin/agy-swap","run","--auto-swap"],"cwd":"/work/prodtasky","name":"agy-swap","pid":89285},
		"labels":{"agent.kind":"agy","agent.session":"sess-123","herdr.account":"alice@example.test","herdr.auto_swap":"on","herdr.failover_chain":"agy,claude"},
		"pid":1515,
		"state":"live",
		"status":{"app":"antigravity","state":"idle"},
		"turn":21
	}`
	const hcGetT1F = `{
		"address":"t1f",
		"argv":["/bin/zsh","-l"],
		"cwd":"/work/myCubeKub",
		"foreground":{"argv":["/bin/zsh","-l"],"cwd":"/work/myCubeKub","name":"zsh","pid":1497},
		"labels":{"where":"myCubeKub / log_server"},
		"pid":1497,
		"state":"live",
		"status":null,
		"turn":0
	}`

	runner := &fakeHCRunner{
		handler: func(args []string) ([]byte, []byte, int, error) {
			if len(args) >= 2 && args[0] == "ls" && args[1] == "--json" {
				return []byte(hcLSFixture), nil, 0, nil
			}
			if len(args) >= 3 && args[0] == "get" && args[2] == "--json" {
				switch args[1] {
				case "t2f":
					return []byte(hcGetT2F), nil, 0, nil
				case "t1f":
					return []byte(hcGetT1F), nil, 0, nil
				case "t9d":
					return nil, []byte("terminal closed"), 1, errors.New("exit 1")
				}
			}
			return nil, []byte("unexpected subcommand: " + strings.Join(args, " ")), 2, errors.New("exit 2")
		},
	}

	client := NewExecHCClient("", runner)
	terms, err := client.ListTerminals(context.Background())
	if err != nil {
		t.Fatalf("ListTerminals failed: %v", err)
	}
	// Finished terminal `told` must be excluded; live `t2f`, `t1f`, and fallback `t9d` remain.
	if len(terms) != 3 {
		t.Fatalf("expected 3 live terminals, got %d: %+v", len(terms), terms)
	}
	// Verify `hc ls --json` (and never `hc list --json`) was called.
	for _, call := range runner.calls {
		if len(call) > 0 && call[0] == "list" {
			t.Fatalf("ExecHCClient must invoke `hc ls`, never `hc list`: %v", call)
		}
	}

	t2f := terms[0]
	if t2f.Address != "t2f" || t2f.PID != 1515 || t2f.Foreground.PID != 89285 || t2f.EffectivePID() != 89285 {
		t.Fatalf("unexpected enriched t2f PIDs: %+v", t2f)
	}
	if t2f.Status.State != "idle" || t2f.Status.App != "antigravity" {
		t.Fatalf("unexpected enriched t2f status: %+v", t2f.Status)
	}
	if t2f.Labels["herdr.auto_swap"] != "on" || t2f.Labels["herdr.failover_chain"] != "agy,claude" || t2f.Labels["herdr.account"] != "alice@example.test" {
		t.Fatalf("expected enriched labels on t2f, got %+v", t2f.Labels)
	}

	t1f := terms[1]
	if t1f.Address != "t1f" || t1f.Status.State != "" || !t1f.IsIdleShell() {
		t.Fatalf("expected t1f null status + idle shell, got %+v", t1f)
	}

	// Fallback entry `t9d` retains compact string `status: "done"` and `agent: "claude"` when `hc get` fails transiently.
	t9d := terms[2]
	if t9d.Address != "t9d" || t9d.Status.State != "done" || t9d.Agent != "claude" {
		t.Fatalf("expected fallback summary for t9d, got %+v", t9d)
	}

	// Verify Supervisor.MergeFleet matches local telemetry on Foreground.PID (89285) before outer shell PID (1515).
	sup := NewSupervisor(client, nil, nil, nil, false)
	local := []FleetSession{
		{PID: 89285, Provider: "agy", Account: "fallback@example.test", RSSMB: 412, CPUPct: 3.5, SwapCount: 2},
		{PID: 99999, Provider: "agy", Account: "orphan@example.test", RSSMB: 120},
	}
	fleet := sup.MergeFleet(context.Background(), local)
	var foundT2F *FleetSession
	for i := range fleet {
		if fleet[i].TerminalID == "t2f" {
			foundT2F = &fleet[i]
			break
		}
	}
	if foundT2F == nil {
		t.Fatalf("expected t2f in merged fleet, got %+v", fleet)
	}
	if foundT2F.PID != 89285 || foundT2F.RSSMB != 412 || foundT2F.SwapCount != 2 || foundT2F.Account != "alice@example.test" {
		t.Fatalf("expected Foreground.PID telemetry merge for t2f, got %+v", *foundT2F)
	}
	// Ensure matched PID 89285 was NOT duplicated as an orphan local entry.
	for _, f := range fleet {
		if f.TerminalID == "" && f.PID == 89285 {
			t.Fatalf("matched foreground PID 89285 was duplicated in fleet: %+v", fleet)
		}
	}
}

func TestExecHCClientRunBackgroundParsesJSONAndPlainText(t *testing.T) {
	runner := &fakeHCRunner{
		handler: func(args []string) ([]byte, []byte, int, error) {
			joined := strings.Join(args, " ")
			if !strings.Contains(joined, "run --bg --keep --json") {
				t.Fatalf("expected --bg --keep --json flags, got %v", args)
			}
			return []byte(`{"address":"t77","pid":4242}`), nil, 0, nil
		},
	}
	client := NewExecHCClient("", runner)
	id, err := client.RunBackground(context.Background(), "/work/repo", []string{"claude", "hello"}, map[string]string{"herdr.provider": "claude"})
	if err != nil {
		t.Fatalf("RunBackground JSON failed: %v", err)
	}
	if id != "t77" {
		t.Fatalf("expected terminal id t77, got %q", id)
	}

	if plain := parseHCRunTerminalID([]byte("started t88\n")); plain != "t88" {
		t.Fatalf("expected plain text fallback t88, got %q", plain)
	}
}
