package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type lockedCredentialBackend struct {
	mu    sync.Mutex
	token string
}

func (f *lockedCredentialBackend) Get(context.Context) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.token
}

func (f *lockedCredentialBackend) Set(_ context.Context, value string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.token = value
	return true
}

func (f *lockedCredentialBackend) Delete(context.Context) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.token = ""
	return true
}

func TestLoginCommandHelper(t *testing.T) {
	switch os.Getenv("AGY_SWAP_LOGIN_HELPER") {
	case "exit":
		fmt.Fprintln(os.Stdout, "interactive child stdout")
		fmt.Fprintln(os.Stderr, "interactive child stderr")
		os.Exit(23)
	case "wait-for-interrupt":
		interrupt := make(chan os.Signal, 1)
		signal.Notify(interrupt, os.Interrupt)
		if err := os.WriteFile(os.Getenv("AGY_SWAP_LOGIN_READY_FILE"), []byte("ready"), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(24)
		}
		<-interrupt
		fmt.Fprintln(os.Stdout, "interactive child cleaned up")
		os.Exit(0)
	default:
		return
	}
}

func TestAddLoginFlowAttachesIOAndStopsWhenAgyExits(t *testing.T) {
	paths := testPaths(t)
	input := bytes.NewBufferString("\n")
	var output, errorOutput bytes.Buffer
	previousToken := tokenBlob(t, "previous@example.com", true, "previous-refresh", time.Now().Add(time.Hour))
	backend := &fakeCredentialBackend{token: previousToken}
	credentials := NewCredentials(paths)
	credentials.backend = backend
	if !credentials.writeOAuthFiles(previousToken, "previous@example.com") {
		t.Fatal("could not seed previous OAuth files")
	}
	previousIDE, readErr := os.ReadFile(paths.IDEOAuthToken)
	if readErr != nil {
		t.Fatal(readErr)
	}
	previousJetski, readErr := os.ReadFile(paths.JetskiToken)
	if readErr != nil {
		t.Fatal(readErr)
	}
	store := NewStore(paths)
	accounts := NewAccounts()
	accounts.Set("previous@example.com", newAccount("previous@example.com", "Previous User", previousToken))
	if err := store.Save(accounts); err != nil {
		t.Fatal(err)
	}
	var command *exec.Cmd
	a := &Application{
		In:                input,
		Out:               &output,
		Err:               &errorOutput,
		lineReader:        bufio.NewReader(input),
		paths:             paths,
		store:             store,
		credentials:       credentials,
		p:                 makePalette(false),
		loginTimeout:      10 * time.Second,
		loginPollInterval: 10 * time.Millisecond,
		loginCommand: func(ctx context.Context) *exec.Cmd {
			if _, statErr := os.Stat(paths.IDEOAuthToken); !os.IsNotExist(statErr) {
				t.Errorf("IDEOAuthToken was not cleared before launching login command: %v", statErr)
			}
			if _, statErr := os.Stat(paths.JetskiToken); !os.IsNotExist(statErr) {
				t.Errorf("JetskiToken was not cleared before launching login command: %v", statErr)
			}
			command = exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLoginCommandHelper$")
			command.Env = append(os.Environ(), "AGY_SWAP_LOGIN_HELPER=exit")
			return command
		},
	}

	started := time.Now()
	if code := a.addLoginFlow(context.Background()); code != 1 {
		t.Fatalf("exit code = %d", code)
	}
	// Allow headroom for VM subprocess startup and durable session fsyncs while staying well below loginTimeout (10s).
	if elapsed := time.Since(started); elapsed >= 7*time.Second {
		t.Fatalf("waited for timeout after child exit: %s", elapsed)
	}
	if command == nil {
		t.Fatal("login command was not created")
	}
	if command.Stdin != a.In || command.Stdout != a.Out || command.Stderr != a.Err {
		t.Fatal("login command was not attached to application I/O")
	}
	if !strings.Contains(output.String(), "interactive child stdout") {
		t.Fatalf("child stdout was hidden: %q", output.String())
	}
	if !strings.Contains(errorOutput.String(), "interactive child stderr") {
		t.Fatalf("child stderr was hidden: %q", errorOutput.String())
	}
	if !strings.Contains(errorOutput.String(), "exited before saving a login credential") {
		t.Fatalf("missing early-exit error: %q", errorOutput.String())
	}
	if strings.Contains(output.String(), "Timed out waiting for login") {
		t.Fatalf("reported timeout after child exit: %q", output.String())
	}
	if backend.token != previousToken {
		t.Fatalf("previous credential was not restored: %q", backend.token)
	}
	restoredIDE, err := os.ReadFile(paths.IDEOAuthToken)
	if err != nil || !bytes.Equal(restoredIDE, previousIDE) {
		t.Fatalf("previous IDEOAuthToken was not restored: err=%v, got=%q", err, restoredIDE)
	}
	restoredJetski, err := os.ReadFile(paths.JetskiToken)
	if err != nil || !bytes.Equal(restoredJetski, previousJetski) {
		t.Fatalf("previous JetskiToken was not restored: err=%v, got=%q", err, restoredJetski)
	}
}

func TestStopLoginCommandLetsWrapperAndChildCleanUp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix shell wrapper regression")
	}
	tempDir := t.TempDir()
	readyPath := filepath.Join(tempDir, "child-ready")
	wrapperPath := filepath.Join(tempDir, "agy")
	wrapper := "#!/bin/sh\ntrap ':' INT\n\"$AGY_SWAP_TEST_BINARY\" -test.run=^TestLoginCommandHelper$\nstatus=$?\nprintf 'wrapper cleaned up\\n'\nexit \"$status\"\n"
	if err := os.WriteFile(wrapperPath, []byte(wrapper), 0o700); err != nil {
		t.Fatal(err)
	}

	var output bytes.Buffer
	command := exec.Command(wrapperPath)
	command.Env = append(os.Environ(),
		"AGY_SWAP_TEST_BINARY="+os.Args[0],
		"AGY_SWAP_LOGIN_HELPER=wait-for-interrupt",
		"AGY_SWAP_LOGIN_READY_FILE="+readyPath,
	)
	command.Stdout = &output
	command.Stderr = &output
	prepareLoginCommand(command)
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()

	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(readyPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			killLoginCommandTree(command)
			t.Fatal("wrapped child did not become ready")
		}
		time.Sleep(10 * time.Millisecond)
	}

	stopLoginCommand(command, done)
	if command.ProcessState == nil || !command.ProcessState.Success() {
		t.Fatalf("wrapper did not exit cleanly: %v; output=%q", command.ProcessState, output.String())
	}
	if got := output.String(); !strings.Contains(got, "interactive child cleaned up") || !strings.Contains(got, "wrapper cleaned up") {
		t.Fatalf("process tree did not clean up in order: %q", got)
	}
}

func TestAddLoginFlowSavesCredentialAndCleansUpWrapper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix shell wrapper regression")
	}
	paths := testPaths(t)
	tempDir := t.TempDir()
	readyPath := filepath.Join(tempDir, "child-ready")
	wrapperPath := filepath.Join(tempDir, "agy")
	wrapper := "#!/bin/sh\ntrap ':' INT\n\"$AGY_SWAP_TEST_BINARY\" -test.run=^TestLoginCommandHelper$\nstatus=$?\nprintf 'wrapper cleaned up\\n'\nexit \"$status\"\n"
	if err := os.WriteFile(wrapperPath, []byte(wrapper), 0o700); err != nil {
		t.Fatal(err)
	}

	var output, errorOutput bytes.Buffer
	backend := &lockedCredentialBackend{}
	credentials := NewCredentials(paths)
	credentials.backend = backend
	httpService := NewHTTPService(&errorOutput)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"email":"user@example.com","name":"New User","verified_email":true}`)
	}))
	defer server.Close()
	httpService.userInfoURL = server.URL
	vault := fakeAccountVault{}
	a := &Application{
		In:                bytes.NewBufferString("\n"),
		Out:               &output,
		Err:               &errorOutput,
		lineReader:        bufio.NewReader(bytes.NewBufferString("\n")),
		paths:             paths,
		store:             NewStore(paths),
		credentials:       credentials,
		vault:             vault,
		http:              httpService,
		p:                 makePalette(false),
		loginTimeout:      5 * time.Second,
		loginPollInterval: 10 * time.Millisecond,
		loginCommand: func(ctx context.Context) *exec.Cmd {
			command := exec.CommandContext(ctx, wrapperPath)
			command.Env = append(os.Environ(),
				"AGY_SWAP_TEST_BINARY="+os.Args[0],
				"AGY_SWAP_LOGIN_HELPER=wait-for-interrupt",
				"AGY_SWAP_LOGIN_READY_FILE="+readyPath,
			)
			return command
		},
	}
	a.lineReader = bufio.NewReader(a.In)
	token := tokenBlob(t, "user@example.com", true, "refresh", time.Now().Add(time.Hour))
	credentialSet := make(chan struct{})
	go func() {
		defer close(credentialSet)
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(readyPath); err == nil {
				backend.Set(context.Background(), token)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()

	if code := a.addLoginFlow(context.Background()); code != 0 {
		t.Fatalf("exit code=%d output=%q error=%q", code, output.String(), errorOutput.String())
	}
	<-credentialSet
	if got := output.String(); !strings.Contains(got, "interactive child cleaned up") || !strings.Contains(got, "wrapper cleaned up") {
		t.Fatalf("login process tree did not clean up: %q", got)
	}
	accounts, err := a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	account, ok := accounts.Get("user@example.com")
	if !ok {
		t.Fatalf("saved account missing: %#v", accounts)
	}
	ref := getString(account, "secret_ref")
	if ref == "" || getString(account, "token_data") != "" || vault[ref] != token {
		t.Fatalf("credential was not saved to the vault: account=%#v", account)
	}
}

func TestAddLoginFlowCanBeCancelledAtInitialPrompt(t *testing.T) {
	for _, cancelInput := range []string{"q\n", "cancel\n", "n\n"} {
		t.Run(strings.TrimSpace(cancelInput), func(t *testing.T) {
			paths := testPaths(t)
			var output, errorOutput bytes.Buffer
			previousToken := tokenBlob(t, "user@example.com", true, "refresh", time.Now().Add(time.Hour))
			backend := &fakeCredentialBackend{token: previousToken}
			credentials := NewCredentials(paths)
			credentials.backend = backend
			if !credentials.writeOAuthFiles(previousToken, "user@example.com") {
				t.Fatal("failed to seed oauth files")
			}
			store := NewStore(paths)
			if err := store.Save(&Accounts{
				Order:   []string{"user@example.com"},
				ByEmail: map[string]Account{"user@example.com": {"email": "user@example.com", "token_data": previousToken}},
			}); err != nil {
				t.Fatal(err)
			}
			launched := false
			a := &Application{
				In:          bytes.NewBufferString(cancelInput),
				Out:         &output,
				Err:         &errorOutput,
				paths:       paths,
				store:       store,
				credentials: credentials,
				http:        NewHTTPService(&errorOutput),
				p:           makePalette(false),
				loginCommand: func(ctx context.Context) *exec.Cmd {
					launched = true
					return exec.Command("true")
				},
			}
			a.lineReader = bufio.NewReader(a.In)

			code := a.addLoginFlow(context.Background())
			if code != 0 {
				t.Fatalf("code = %d, want 0; output = %q", code, output.String())
			}
			if launched {
				t.Fatal("login command should not have been launched")
			}
			if !strings.Contains(output.String(), "Login cancelled") {
				t.Fatalf("output missing 'Login cancelled': %q", output.String())
			}
			if credentials.readOAuthToken() == "" {
				t.Fatal("active session files should not have been cleared when cancelled at prompt")
			}
		})
	}
}

func TestAddLoginFlowCtrlCAtPromptRestoresAndReturns(t *testing.T) {
	paths := testPaths(t)
	var output, errorOutput bytes.Buffer
	previousToken := tokenBlob(t, "user@example.com", true, "refresh", time.Now().Add(time.Hour))
	credentials := NewCredentials(paths)
	credentials.backend = &fakeCredentialBackend{token: previousToken}
	if !credentials.writeOAuthFiles(previousToken, "user@example.com") {
		t.Fatal("failed to seed oauth files")
	}
	store := NewStore(paths)
	if err := store.Save(&Accounts{
		Order:   []string{"user@example.com"},
		ByEmail: map[string]Account{"user@example.com": {"email": "user@example.com", "token_data": previousToken}},
	}); err != nil {
		t.Fatal(err)
	}
	reader, writer := io.Pipe()
	defer func() { _ = reader.Close(); _ = writer.Close() }()
	var launched atomic.Bool
	a := &Application{
		In: reader, Out: &output, Err: &errorOutput,
		paths: paths, store: store, credentials: credentials,
		http: NewHTTPService(&errorOutput), p: makePalette(false),
		loginCommand: func(ctx context.Context) *exec.Cmd {
			launched.Store(true)
			return exec.Command("true")
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- a.addLoginFlow(ctx) }()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case code := <-done:
		if code != 1 {
			t.Fatalf("code = %d, want 1; output = %q", code, output.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("addLoginFlow kept waiting at the prompt after Ctrl+C")
	}
	if launched.Load() {
		t.Fatal("login command must not start after Ctrl+C at the prompt")
	}
	if !strings.Contains(output.String(), "Login cancelled") {
		t.Fatalf("output missing 'Login cancelled': %q", output.String())
	}
	if credentials.readOAuthToken() == "" {
		t.Fatal("previous session must stay in place")
	}
}

func TestAddLoginFlowContextCancellationAbortsCleanly(t *testing.T) {
	paths := testPaths(t)
	var output, errorOutput bytes.Buffer
	previousToken := tokenBlob(t, "user@example.com", true, "refresh", time.Now().Add(time.Hour))
	backend := &fakeCredentialBackend{token: previousToken}
	credentials := NewCredentials(paths)
	credentials.backend = backend
	if !credentials.writeOAuthFiles(previousToken, "user@example.com") {
		t.Fatal("failed to seed oauth files")
	}
	store := NewStore(paths)
	if err := store.Save(&Accounts{
		Order:   []string{"user@example.com"},
		ByEmail: map[string]Account{"user@example.com": {"email": "user@example.com", "token_data": previousToken}},
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	a := &Application{
		In:                bytes.NewBufferString("\n"),
		Out:               &output,
		Err:               &errorOutput,
		paths:             paths,
		store:             store,
		credentials:       credentials,
		http:              NewHTTPService(&errorOutput),
		p:                 makePalette(false),
		loginTimeout:      20 * time.Second,
		loginPollInterval: 10 * time.Millisecond,
		loginCommand: func(ctx context.Context) *exec.Cmd {
			// Simulates long-running agy process
			if runtime.GOOS == "windows" {
				return exec.CommandContext(ctx, "powershell", "-Command", "Start-Sleep -Seconds 20")
			}
			return exec.CommandContext(ctx, "sleep", "20")
		},
	}
	a.lineReader = bufio.NewReader(a.In)

	done := make(chan int, 1)
	go func() {
		done <- a.addLoginFlow(ctx)
	}()

	// Give it a brief moment to start and clear tokens, then cancel via context (like Ctrl+C)
	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case code := <-done:
		if code != 1 {
			t.Fatalf("code = %d, want 1; output = %q", code, output.String())
		}
		if !strings.Contains(output.String(), "Login cancelled") {
			t.Fatalf("output missing 'Login cancelled': %q", output.String())
		}
		// Session rollback should have restored the previous token
		if credentials.readOAuthToken() == "" {
			t.Fatal("previous session should have been restored after context cancellation")
		}
	// Allow slow-disk fsync rollback headroom while remaining strictly below sleep/loginTimeout (20s).
	case <-time.After(15 * time.Second):
		t.Fatal("addLoginFlow did not abort promptly on context cancellation")
	}
}

func TestAddLoginFlowOffersUnsavedIDESession(t *testing.T) {
	f := newCLIFixture(t, "user@example.com")
	if !f.a.credentials.writeOAuthFiles(f.tokens["user@example.com"], "user@example.com") {
		t.Fatal("failed to seed oauth files")
	}
	ideToken := tokenBlob(t, "ide@example.com", true, "refresh-ide", time.Now().Add(time.Hour))
	raw := []byte(ideToken)
	if strings.HasPrefix(ideToken, "go-keyring-base64:") {
		decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(ideToken, "go-keyring-base64:"))
		if err != nil {
			t.Fatal(err)
		}
		raw = decoded
	}
	if err := os.MkdirAll(filepath.Dir(f.paths.IDEOAuthToken), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.paths.IDEOAuthToken, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	f.userInfo = "ide@example.com"
	f.a.loginCommand = func(ctx context.Context) *exec.Cmd {
		t.Error("add must not start a browser login when the IDE session can be saved")
		return exec.Command("false")
	}
	f.a.In = strings.NewReader("y\n")
	f.a.lineReader = nil
	if code := f.a.addLoginFlow(context.Background()); code != 0 {
		t.Fatalf("code = %d; out = %q; err = %q", code, f.out.String(), f.errOut.String())
	}
	if !strings.Contains(f.out.String(), "not yet saved") {
		t.Fatalf("add did not offer to save the IDE session: %q", f.out.String())
	}
	saved := f.savedEmails(t)
	if len(saved) != 2 || !strings.Contains(strings.Join(saved, ","), "ide@example.com") {
		t.Fatalf("saved accounts = %v, want user@ and ide@", saved)
	}
}

func TestAddLoginFlowOffersUnsavedIDESessionWhenCLISessionMissing(t *testing.T) {
	for _, tc := range []struct {
		name     string
		cliBytes []byte
		email    string
	}{
		{name: "CLI session file missing", cliBytes: nil, email: "ide-missing-cli@example.com"},
		{name: "CLI session file empty JSON", cliBytes: []byte("{}"), email: "ide-empty-cli@example.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCLIFixture(t, "user@example.com")
			_ = os.Remove(f.paths.OAuthToken)
			_ = os.Remove(f.paths.JetskiToken)
			if tc.cliBytes != nil {
				if err := os.MkdirAll(filepath.Dir(f.paths.OAuthToken), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(f.paths.OAuthToken, tc.cliBytes, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			f.backend.token = ""
			ideToken := tokenBlob(t, tc.email, true, "refresh-"+tc.email, time.Now().Add(time.Hour))
			raw := []byte(ideToken)
			if strings.HasPrefix(ideToken, "go-keyring-base64:") {
				decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(ideToken, "go-keyring-base64:"))
				if err != nil {
					t.Fatal(err)
				}
				raw = decoded
			}
			if err := os.MkdirAll(filepath.Dir(f.paths.IDEOAuthToken), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(f.paths.IDEOAuthToken, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			f.userInfo = tc.email
			f.a.loginCommand = func(ctx context.Context) *exec.Cmd {
				t.Error("add must not start a browser login when the IDE session can be saved")
				return exec.Command("false")
			}
			f.a.In = strings.NewReader("y\n")
			f.a.lineReader = nil
			if code := f.a.addLoginFlow(context.Background()); code != 0 {
				t.Fatalf("code = %d; out = %q; err = %q", code, f.out.String(), f.errOut.String())
			}
			if !strings.Contains(f.out.String(), "not yet saved") {
				t.Fatalf("add did not offer to save the IDE session: %q", f.out.String())
			}
			saved := f.savedEmails(t)
			if len(saved) != 2 || !strings.Contains(strings.Join(saved, ","), tc.email) {
				t.Fatalf("saved accounts = %v, want user@ and %s", saved, tc.email)
			}
		})
	}
}
