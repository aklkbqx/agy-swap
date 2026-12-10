package hudipc

import (
	"os"
	"os/exec"
	"runtime"
	"testing"
)

func TestIsLiveSupervisorAncestor(t *testing.T) {
	if IsLiveSupervisorAncestor(0) {
		t.Fatal("expected pid 0 to return false")
	}
	if IsLiveSupervisorAncestor(1) {
		t.Fatal("expected pid 1 to return false")
	}
	if IsLiveSupervisorAncestor(-5) {
		t.Fatal("expected negative pid to return false")
	}
	if IsLiveSupervisorAncestor(99999999) {
		t.Fatal("expected non-existent pid 99999999 to return false")
	}
	if !IsLiveSupervisorAncestor(os.Getpid()) {
		t.Fatalf("expected self pid %d to count as live ancestor", os.Getpid())
	}
	if ppid := os.Getppid(); ppid > 1 && !IsLiveSupervisorAncestor(ppid) {
		t.Fatalf("expected parent pid %d to count as live ancestor", ppid)
	}

	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		cmd := exec.Command("sleep", "5")
		if err := cmd.Start(); err != nil {
			t.Fatalf("start child sleep: %v", err)
		}
		t.Cleanup(func() {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			_ = cmd.Wait()
		})
		if IsLiveSupervisorAncestor(cmd.Process.Pid) {
			t.Fatalf("expected live non-ancestor child pid %d to return false", cmd.Process.Pid)
		}
	}
}
