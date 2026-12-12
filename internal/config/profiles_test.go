package config

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestConfigFromBeforeRequiredProfileLoads: a config written before the required-profile
// release (a retired credential_ref plus profiles, one of them literally
// named `default`) loads with every profile listed; credential_ref picks
// nothing and is dropped on the next save; `default` stays an ordinary
// profile whose token keeps its keyring name.
func TestConfigFromBeforeRequiredProfileLoads(t *testing.T) {
	hermeticConfig(t)
	dir := mustConfigDir(t)
	data := "credential_ref: google-readonly/work\nprofiles:\n" +
		"  default:\n    oauth_client_path: /clients/default.json\n    granted_scopes: [a]\n" +
		"  work:\n    oauth_client_path: /clients/work.json\n" +
		"  home: {}\n"
	if err := os.WriteFile(filepath.Join(dir, ConfigFileYAML), []byte(data), TokenPerm); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(cfg.ProfileNames(), ","); got != "default,home,work" {
		t.Fatalf("profiles = %s", got)
	}
	seg, err := cfg.ProfileSet().Segment("default", "gro")
	if err != nil || seg != "default" {
		t.Fatalf("Segment(default) = %q, %v", seg, err)
	}
	if got := cfg.OAuthClientPathForRef("google-readonly/default"); got != "/clients/default.json" {
		t.Errorf("default client = %q", got)
	}
	names, err := ConfiguredProfileNames()
	if err != nil || strings.Join(names, ",") != "default,home,work" {
		t.Fatalf("ConfiguredProfileNames = %v, %v", names, err)
	}

	if err := SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(filepath.Join(dir, ConfigFileYAML))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(saved), "credential_ref") {
		t.Errorf("saved config kept the retired credential_ref:\n%s", saved)
	}
	again, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if got := again.OAuthClientPathForRef("google-readonly/work"); got != "/clients/work.json" {
		t.Errorf("work client after save = %q", got)
	}
}

// TestLegacyTopLevelStateGoesToItsProfile: top-level oauth_client_path and
// granted_scopes (written before per-profile state) attach to the profile
// the retired credential_ref named, or to `default` when it named none.
func TestLegacyTopLevelStateGoesToItsProfile(t *testing.T) {
	for _, tc := range []struct{ yaml, owner string }{
		{"oauth_client_path: /legacy.json\ngranted_scopes: [s]\n", "default"},
		{"credential_ref: google-readonly/work\noauth_client_path: /legacy.json\ngranted_scopes: [s]\n", "work"},
	} {
		hermeticConfig(t)
		if err := os.WriteFile(filepath.Join(mustConfigDir(t), ConfigFileYAML), []byte(tc.yaml), TokenPerm); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(cfg.ProfileNames(), ","); got != tc.owner {
			t.Fatalf("%q: profiles = %s, want %s", tc.yaml, got, tc.owner)
		}
		if got := cfg.Profiles[tc.owner].OAuthClientPath; got != "/legacy.json" {
			t.Errorf("%q: %s client = %q", tc.yaml, tc.owner, got)
		}
	}
}

// TestRenamedProfileStateFollowsSegment: after a rename, state is found and
// written through the ref (the old segment) under the new name, and writing
// OAuth state keeps the credential record.
func TestRenamedProfileStateFollowsSegment(t *testing.T) {
	hermeticConfig(t)
	cfg := &Config{Profiles: map[string]ProfileConfig{"default": {OAuthClientPath: "/c.json"}}}
	if err := cfg.ProfileSet().Rename("default", "work", "gro"); err != nil {
		t.Fatal(err)
	}
	const ref = "google-readonly/default"
	if got := cfg.OAuthClientPathForRef(ref); got != "/c.json" {
		t.Fatalf("client via old segment = %q", got)
	}
	if err := cfg.SetProfileOAuth(ref, ProfileConfig{OAuthClientPath: "/new.json", GrantedScopes: []string{"s"}}); err != nil {
		t.Fatal(err)
	}
	got := cfg.Profiles["work"]
	if got.CredentialProfile != "default" || got.OAuthClientPath != "/new.json" {
		t.Fatalf("work = %+v, want credential_profile kept and the new client", got)
	}
	if _, ok := cfg.Profiles["default"]; ok {
		t.Fatal("SetProfileOAuth re-created the old name")
	}
	if err := SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Profiles["work"].CredentialProfile != "default" {
		t.Fatalf("credential_profile lost on save/load: %+v", loaded.Profiles["work"])
	}
}

// TestLegacyTopLevelStateNeverResurrectsAProfile: a pre-profiles config
// (top-level oauth_client_path / granted_scopes, no credential_ref) loads
// into `default`; renaming or removing `default` and saving must not bring a
// `default` profile back, and no two profiles may share a credential segment.
func TestLegacyTopLevelStateNeverResurrectsAProfile(t *testing.T) {
	write := func(t *testing.T) {
		t.Helper()
		hermeticConfig(t)
		data := "oauth_client_path: /legacy.json\ngranted_scopes: [s]\n"
		if err := os.WriteFile(filepath.Join(mustConfigDir(t), ConfigFileYAML), []byte(data), TokenPerm); err != nil {
			t.Fatal(err)
		}
	}
	segments := func(t *testing.T, cfg *Config) {
		t.Helper()
		seen := map[string]string{}
		for name, p := range cfg.Profiles {
			seg := p.CredentialSegment(name)
			if other, dup := seen[seg]; dup {
				t.Fatalf("profiles %q and %q share credential segment %q", name, other, seg)
			}
			seen[seg] = name
		}
	}

	t.Run("rename", func(t *testing.T) {
		write(t)
		if err := UpdateConfig(func(c *Config) error { return c.ProfileSet().Rename("default", "work", "gro") }); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(cfg.ProfileNames(), ","); got != "work" {
			t.Fatalf("profiles after rename = %s, want work", got)
		}
		w := cfg.Profiles["work"]
		if w.CredentialProfile != "default" || w.OAuthClientPath != "/legacy.json" {
			t.Fatalf("work = %+v", w)
		}
		segments(t, cfg)
		// A second save must not re-attribute anything either.
		if err := SaveConfig(cfg); err != nil {
			t.Fatal(err)
		}
		again, _ := LoadConfig()
		if got := strings.Join(again.ProfileNames(), ","); got != "work" {
			t.Fatalf("profiles after re-save = %s, want work", got)
		}
	})

	t.Run("remove", func(t *testing.T) {
		write(t)
		if err := UpdateConfig(func(c *Config) error {
			_, err := c.ProfileSet().Remove("default", "gro")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if len(cfg.Profiles) != 0 {
			t.Fatalf("profiles after remove = %v, want none", cfg.ProfileNames())
		}
	})
}

// TestUpdateConfigLock: UpdateConfig holds the write lock, a held lock makes
// a second writer wait (and fail after lockWait), and a stale lock is taken
// over.
func TestUpdateConfigLock(t *testing.T) {
	hermeticConfig(t)
	origWait, origStale := lockWait, lockStale
	t.Cleanup(func() { lockWait, lockStale = origWait, origStale })
	lockWait = 200 * time.Millisecond

	unlock, err := LockConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := UpdateConfig(func(*Config) error { return nil }); err == nil || !strings.Contains(err.Error(), "locked") {
		t.Fatalf("UpdateConfig under a held lock = %v, want a locked error", err)
	}
	unlock()

	// Concurrent adds both land.
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	lockWait = 5 * time.Second
	for _, name := range []string{"a", "b"} {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			errs <- UpdateConfig(func(c *Config) error { return c.ProfileSet().Add(name) })
		}(name)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	cfg, _ := LoadConfig()
	if got := strings.Join(cfg.ProfileNames(), ","); got != "a,b" {
		t.Fatalf("profiles after concurrent adds = %s, want a,b", got)
	}

	// A lock left by a crashed process is taken over once stale.
	path := filepath.Join(mustConfigDir(t), lockFileName)
	if err := os.WriteFile(path, []byte("1\n"), TokenPerm); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if err := UpdateConfig(func(c *Config) error { return c.ProfileSet().Add("c") }); err != nil {
		t.Fatalf("stale lock not taken over: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("lock file left behind: %v", err)
	}
}

func shortLockTimings(t *testing.T, wait, stale time.Duration) {
	t.Helper()
	origWait, origStale := lockWait, lockStale
	t.Cleanup(func() { lockWait, lockStale = origWait, origStale })
	lockWait, lockStale = wait, stale
}

// TestLockHeldPastStaleIsNotTakenOver: a holder still running after
// lockStale keeps its lock (it refreshes the lock file), so a second writer
// waits instead of taking it over.
func TestLockHeldPastStaleIsNotTakenOver(t *testing.T) {
	hermeticConfig(t)
	shortLockTimings(t, 500*time.Millisecond, 150*time.Millisecond)
	unlock, err := LockConfig()
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // twice lockStale, holder still running
	if second, err := LockConfig(); err == nil {
		second()
		unlock()
		t.Fatal("a live holder's lock was taken over after lockStale")
	}
	unlock()
	second, err := LockConfig()
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	second()
}

// TestReleaseKeepsAnotherHoldersLock: a holder whose lock was taken over
// (it stalled past lockStale) does not remove the new holder's lock file on
// release.
func TestReleaseKeepsAnotherHoldersLock(t *testing.T) {
	hermeticConfig(t)
	unlock, err := LockConfig()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(mustConfigDir(t), lockFileName)
	other := []byte("99999 another-holder\n")
	if err := os.WriteFile(path, other, TokenPerm); err != nil {
		t.Fatal(err)
	}
	unlock()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(other) {
		t.Fatalf("after the old holder released: %q, %v; want the new holder's lock kept", got, err)
	}
}

// TestStaleTakeoverAdmitsOneWriter: several waiters that all find the same
// stale lock never hold the lock at the same time.
func TestStaleTakeoverAdmitsOneWriter(t *testing.T) {
	hermeticConfig(t)
	shortLockTimings(t, 10*time.Second, 200*time.Millisecond)
	path := filepath.Join(mustConfigDir(t), lockFileName)
	if err := os.WriteFile(path, []byte("1 crashed\n"), TokenPerm); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	var inside, most atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			unlock, err := LockConfig()
			if err != nil {
				errs <- err
				return
			}
			n := inside.Add(1)
			for {
				m := most.Load()
				if n <= m || most.CompareAndSwap(m, n) {
					break
				}
			}
			time.Sleep(20 * time.Millisecond)
			inside.Add(-1)
			unlock()
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if m := most.Load(); m != 1 {
		t.Fatalf("%d writers held the lock at once, want 1", m)
	}
	matches, _ := filepath.Glob(path + "*")
	if len(matches) != 0 {
		t.Fatalf("lock files left behind: %v", matches)
	}
}
