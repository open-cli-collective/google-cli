package profiles

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"

	"golang.org/x/oauth2"

	"github.com/open-cli-collective/cli-common/profile"

	"github.com/open-cli-collective/google-cli/internal/config"
	"github.com/open-cli-collective/google-cli/internal/credtest"
	"github.com/open-cli-collective/google-cli/internal/keychain"
)

func TestMain(m *testing.M) {
	config.RegisterForTest()
	os.Exit(m.Run())
}

func seedToken(t *testing.T, ref string) {
	t.Helper()
	st, err := keychain.OpenRef(ref)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.SetToken(&oauth2.Token{AccessToken: "A", RefreshToken: "R"}); err != nil {
		t.Fatal(err)
	}
}

func hasToken(t *testing.T, ref string) bool {
	t.Helper()
	st, err := keychain.OpenRef(ref)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	ok, err := st.HasToken()
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func saveProfiles(t *testing.T, profiles map[string]config.ProfileConfig) {
	t.Helper()
	if err := config.SaveConfig(&config.Config{Profiles: profiles}); err != nil {
		t.Fatal(err)
	}
}

func loadNames(t *testing.T) string {
	t.Helper()
	names, err := Host{}.List()
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(names, ",")
}

// TestListReadsConfigOnly: the list is config.yml's profiles, never the
// keyring's (a token with no config entry is not a profile).
func TestListReadsConfigOnly(t *testing.T) {
	credtest.Setup(t)
	if got := loadNames(t); got != "" {
		t.Fatalf("fresh install lists %q", got)
	}
	seedToken(t, "google-readonly/stray")
	saveProfiles(t, map[string]config.ProfileConfig{"work": {}, "home": {}})
	if got := loadNames(t); got != "home,work" {
		t.Fatalf("List = %q, want home,work", got)
	}
}

func TestAddKeepsOtherState(t *testing.T) {
	credtest.Setup(t)
	saveProfiles(t, map[string]config.ProfileConfig{
		"work": {OAuthClientPath: "/clients/work.json", GrantedScopes: []string{"s"}},
	})
	if err := (Host{}).Add("home"); err != nil {
		t.Fatal(err)
	}
	if err := (Host{}).Add("home"); !errors.Is(err, profile.ErrProfile) {
		t.Fatalf("second Add err = %v, want a profile usage error", err)
	}
	cfg, err := config.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Profiles["work"].OAuthClientPath; got != "/clients/work.json" {
		t.Errorf("work client = %q", got)
	}
	if _, ok := cfg.Profiles["home"]; !ok {
		t.Error("home not added")
	}
}

// TestRenameKeepsSegmentAndState: config moves, the token does not.
func TestRenameKeepsSegmentAndState(t *testing.T) {
	credtest.Setup(t)
	saveProfiles(t, map[string]config.ProfileConfig{
		"default": {OAuthClientPath: "/clients/default.json", GrantedScopes: []string{"s"}},
	})
	seedToken(t, "google-readonly/default")

	var note bytes.Buffer
	origStderr := Stderr
	Stderr = &note
	t.Cleanup(func() { Stderr = origStderr })
	if err := (Host{}).Rename("default", "work"); err != nil {
		t.Fatal(err)
	}
	// The person is told the rename is invisible to an older release.
	if !strings.Contains(note.String(), "before 3.0") || !strings.Contains(note.String(), "profiles rename work default") {
		t.Errorf("rename note = %q, want the downgrade warning", note.String())
	}
	cfg, err := config.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.Profiles["work"]
	if got.CredentialProfile != "default" || got.OAuthClientPath != "/clients/default.json" {
		t.Fatalf("work = %+v, want credential_profile default and the old client", got)
	}
	seg, err := cfg.ProfileSet().Segment("work", "gro")
	if err != nil || seg != "default" {
		t.Fatalf("Segment(work) = %q, %v; want default", seg, err)
	}
	// Per-profile state is still found through the ref (by segment).
	if p := cfg.OAuthClientPathForRef("google-readonly/default"); p != "/clients/default.json" {
		t.Errorf("OAuthClientPathForRef(default segment) = %q", p)
	}
	if !hasToken(t, "google-readonly/default") {
		t.Fatal("rename touched the token")
	}
	// Renaming back clears the pointer, and there is nothing to warn about.
	note.Reset()
	if err := (Host{}).Rename("work", "default"); err != nil {
		t.Fatal(err)
	}
	if note.Len() != 0 {
		t.Errorf("rename back printed %q, want nothing", note.String())
	}
	cfg, _ = config.LoadConfig()
	if cfg.Profiles["default"].CredentialProfile != "" {
		t.Errorf("rename back kept credential_profile %q", cfg.Profiles["default"].CredentialProfile)
	}
}

func TestRemoveDeletesTokenUnderSegmentThenEntry(t *testing.T) {
	credtest.Setup(t)
	saveProfiles(t, map[string]config.ProfileConfig{"default": {}, "home": {}})
	seedToken(t, "google-readonly/default")
	seedToken(t, "google-readonly/home")
	if err := (Host{}).Rename("default", "work"); err != nil {
		t.Fatal(err)
	}

	if err := (Host{}).Remove("work"); err != nil {
		t.Fatal(err)
	}
	if hasToken(t, "google-readonly/default") {
		t.Error("the removed profile's token (under its segment) is still stored")
	}
	if !hasToken(t, "google-readonly/home") {
		t.Error("another profile's token was deleted")
	}
	if got := loadNames(t); got != "home" {
		t.Errorf("profiles = %q, want home", got)
	}
	if err := (Host{}).Remove("work"); !errors.Is(err, profile.ErrProfile) {
		t.Errorf("second Remove err = %v, want unknown-profile usage error", err)
	}
}

// TestRemoveKeepsEntryWhenDeleteFails: credentials go first, so a failed
// delete leaves the profile listed and a re-run finishes the job.
func TestRemoveKeepsEntryWhenDeleteFails(t *testing.T) {
	credtest.Setup(t)
	saveProfiles(t, map[string]config.ProfileConfig{"home": {}})
	orig := DeleteCredentials
	t.Cleanup(func() { DeleteCredentials = orig })
	var deleted string
	DeleteCredentials = func(ref string) error {
		deleted = ref
		return errors.New("keyring locked")
	}
	if err := (Host{}).Remove("home"); err == nil || !strings.Contains(err.Error(), "keyring locked") {
		t.Fatalf("Remove err = %v, want the delete failure", err)
	}
	if deleted != "google-readonly/home" {
		t.Errorf("deleted %q, want google-readonly/home", deleted)
	}
	if got := loadNames(t); got != "home" {
		t.Errorf("profiles = %q, want home still listed", got)
	}
	DeleteCredentials = orig
	if err := (Host{}).Remove("home"); err != nil {
		t.Fatalf("re-run with no stored token: %v", err)
	}
	if got := loadNames(t); got != "" {
		t.Errorf("profiles = %q, want none", got)
	}
}

// TestRemoveDeletesCredentialsOutsideTheLock: the keyring delete (which can
// wait on a Keychain or passphrase prompt) runs without the config lock, so
// another writer can commit meanwhile and is kept.
func TestRemoveDeletesCredentialsOutsideTheLock(t *testing.T) {
	credtest.Setup(t)
	saveProfiles(t, map[string]config.ProfileConfig{"home": {}, "work": {}})
	orig := DeleteCredentials
	t.Cleanup(func() { DeleteCredentials = orig })
	DeleteCredentials = func(string) error {
		// Would wait out the lock (and fail) if Remove still held it.
		return config.UpdateConfig(func(c *config.Config) error { return c.ProfileSet().Add("other") })
	}
	if err := (Host{}).Remove("home"); err != nil {
		t.Fatal(err)
	}
	if got := loadNames(t); got != "other,work" {
		t.Errorf("profiles = %q, want other,work", got)
	}
}

// TestRemoveRefusesAProfileChangedMeanwhile: when another invocation
// removed the profile and renamed a different one onto its name while its
// credentials were being deleted, the entry now holds another account's
// segment and is not removed.
func TestRemoveRefusesAProfileChangedMeanwhile(t *testing.T) {
	credtest.Setup(t)
	saveProfiles(t, map[string]config.ProfileConfig{"home": {}, "q": {}})
	orig := DeleteCredentials
	t.Cleanup(func() { DeleteCredentials = orig })
	DeleteCredentials = func(string) error {
		return config.UpdateConfig(func(c *config.Config) error {
			set := c.ProfileSet()
			if _, err := set.Remove("home", "gro"); err != nil {
				return err
			}
			return set.Rename("q", "home", "gro")
		})
	}
	err := (Host{}).Remove("home")
	if err == nil || !strings.Contains(err.Error(), "changed while it was being removed") {
		t.Fatalf("Remove err = %v, want a changed-meanwhile refusal", err)
	}
	if got := loadNames(t); got != "home" {
		t.Errorf("profiles = %q, want home (segment q) kept", got)
	}
}

// TestRemoveOfAProfileRemovedMeanwhileSucceeds: another invocation that
// removed the same profile first leaves nothing to do.
func TestRemoveOfAProfileRemovedMeanwhileSucceeds(t *testing.T) {
	credtest.Setup(t)
	saveProfiles(t, map[string]config.ProfileConfig{"home": {}, "work": {}})
	orig := DeleteCredentials
	t.Cleanup(func() { DeleteCredentials = orig })
	DeleteCredentials = func(string) error {
		return config.UpdateConfig(func(c *config.Config) error {
			_, err := c.ProfileSet().Remove("home", "gro")
			return err
		})
	}
	if err := (Host{}).Remove("home"); err != nil {
		t.Fatalf("Remove = %v, want success", err)
	}
	if got := loadNames(t); got != "work" {
		t.Errorf("profiles = %q, want work", got)
	}
}
