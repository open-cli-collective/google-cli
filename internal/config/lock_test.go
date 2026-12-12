package config

import (
	"bufio"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

func shortLockWait(t *testing.T, wait time.Duration) {
	t.Helper()
	orig := lockWait
	t.Cleanup(func() { lockWait = orig })
	lockWait = wait
}

// TestHeldLockBlocksThenTimesOut: a second writer waits for a held lock and
// gives up after lockWait with the locked error; once the holder releases,
// the lock is free at once.
func TestHeldLockBlocksThenTimesOut(t *testing.T) {
	hermeticConfig(t)
	shortLockWait(t, 200*time.Millisecond)
	unlock, err := LockConfig()
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err = UpdateConfig(func(*Config) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "config.yml is locked by another") {
		unlock()
		t.Fatalf("UpdateConfig under a held lock = %v, want the locked error", err)
	}
	if waited := time.Since(start); waited < 200*time.Millisecond {
		t.Fatalf("gave up after %v, before lockWait", waited)
	}
	unlock()
	again, err := LockConfig()
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	again()
}

// TestLockFreeOnceTheHolderExits: the kernel releases the lock when its
// holder dies without unlocking, so the next writer gets it at once.
func TestLockFreeOnceTheHolderExits(t *testing.T) {
	if os.Getenv("GRO_TEST_LOCK_HOLDER") == "1" {
		return // the child half runs from TestMain
	}
	hermeticConfig(t)                                                             // its environment is inherited, so the child resolves the same config dir
	cmd := exec.Command(os.Args[0], "-test.run=^TestLockFreeOnceTheHolderExits$") //nolint:gosec // G204: re-runs this test binary
	cmd.Env = append(os.Environ(), "GRO_TEST_LOCK_HOLDER=1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "locked" {
		_ = cmd.Process.Kill()
		t.Fatalf("holder did not lock: %q, %v", line, err)
	}
	// Held by the live child.
	shortLockWait(t, 50*time.Millisecond)
	if unlock, err := LockConfig(); err == nil {
		unlock()
		_ = cmd.Process.Kill()
		t.Fatal("lock taken while the child held it")
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	shortLockWait(t, 0)
	unlock, err := LockConfig()
	if err != nil {
		t.Fatalf("lock after the holder died: %v", err)
	}
	unlock()
}

// holdLockAndHang is the child half of TestLockFreeOnceTheHolderExits: it
// takes the lock, says so, and waits to be killed without unlocking.
func holdLockAndHang() {
	if _, err := LockConfig(); err != nil {
		_, _ = os.Stderr.WriteString(err.Error() + "\n")
		os.Exit(1)
	}
	_, _ = os.Stdout.WriteString("locked\n")
	time.Sleep(time.Minute)
	os.Exit(0)
}

// TestLockFreeOnceTheDescriptorCloses: a holder that closes its descriptor
// (its release) frees the lock at once, and the lock file left in place does
// not block anyone.
func TestLockFreeOnceTheDescriptorCloses(t *testing.T) {
	hermeticConfig(t)
	shortLockWait(t, 0)
	for range 3 {
		unlock, err := LockConfig()
		if err != nil {
			t.Fatalf("lock: %v", err)
		}
		unlock()
	}
}

// TestConcurrentWritersAllLand: eight concurrent load-modify-saves each add
// a profile, and every one is in the saved config.
func TestConcurrentWritersAllLand(t *testing.T) {
	hermeticConfig(t)
	names := []string{"a", "b", "c", "d", "e", "f", "g", "h"}
	var wg sync.WaitGroup
	errs := make(chan error, len(names))
	for _, name := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- UpdateConfig(func(c *Config) error { return c.ProfileSet().Add(name) })
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(cfg.ProfileNames(), ","); got != strings.Join(names, ",") {
		t.Fatalf("profiles = %s, want %s", got, strings.Join(names, ","))
	}
}
