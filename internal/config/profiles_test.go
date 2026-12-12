package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
