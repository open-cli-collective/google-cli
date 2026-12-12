package keychain

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/open-cli-collective/cli-common/profile"

	"github.com/open-cli-collective/google-cli/internal/config"
	"github.com/open-cli-collective/google-cli/internal/credtest"
)

// resetSelection keeps the package-level profile selection clean across
// tests so a leaked value can't tilt the next.
func resetSelection(t *testing.T) {
	t.Helper()
	ClearSelection()
	t.Cleanup(ClearSelection)
}

// TestCredentialRefEnvVar pins the retired env-var name the --profile guard
// refuses by name.
func TestCredentialRefEnvVar(t *testing.T) {
	if got := CredentialRefEnvVar(); got != "GOOGLE_READONLY_CREDENTIAL_REF" {
		t.Errorf("CredentialRefEnvVar() = %q, want %q", got, "GOOGLE_READONLY_CREDENTIAL_REF")
	}
}

// TestNoSelectionHasNoDefault proves there is no fallback profile: with
// nothing selected, every resolution fails with a usage error (exit 2) —
// even with the retired env var set, whose value is never read.
func TestNoSelectionHasNoDefault(t *testing.T) {
	credtest.Setup(t)
	resetSelection(t)
	t.Setenv(CredentialRefEnvVar(), "google-readonly/env")

	if _, err := ResolveEffectiveCredentialRef(); !errors.Is(err, profile.ErrProfile) {
		t.Errorf("ResolveEffectiveCredentialRef() err = %v, want a profile usage error", err)
	}
	for name, open := range map[string]func() (*Store, error){
		"Open":          Open,
		"OpenNoMigrate": OpenNoMigrate,
		"OpenRef(\"\")": func() (*Store, error) { return OpenRef("") },
	} {
		st, err := open()
		if err == nil {
			_ = st.Close()
			t.Errorf("%s with no profile selected succeeded; want ErrNoProfile", name)
			continue
		}
		var ue *profile.UsageError
		if !errors.As(err, &ue) || ue.ExitCode() != 2 {
			t.Errorf("%s err = %v, want a UsageError with exit 2", name, err)
		}
	}
}

// TestSelectResolvesSegment proves the selected ref is
// <service>/<credential segment>, never the bare name: a renamed profile
// keeps reaching its old keyring items.
func TestSelectResolvesSegment(t *testing.T) {
	credtest.Setup(t)
	resetSelection(t)

	if err := Select("work", "default"); err != nil {
		t.Fatal(err)
	}
	ref, err := ResolveEffectiveCredentialRef()
	if err != nil || ref != "google-readonly/default" {
		t.Fatalf("ref = %q, %v; want google-readonly/default", ref, err)
	}
	st, err := OpenNoMigrate()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if st.Ref() != "google-readonly/default" || st.ProfileName() != "work" {
		t.Errorf("store = (%q, %q), want (google-readonly/default, work)", st.Ref(), st.ProfileName())
	}

	if err := Select("bad", "no/slash"); err == nil {
		t.Error("Select with an invalid segment succeeded")
	}
}

// TestLegacyMigrationOnlyTargetsDefault pins that the one-time §1.8
// migration (pre-profile single-account data) only ever writes into the
// `default` credential segment.
func TestLegacyMigrationOnlyTargetsDefault(t *testing.T) {
	cases := map[string]bool{
		"google-readonly/default":  true,
		"google-readonly/work":     false,
		"google-readonly/defaultx": false,
		"not a ref":                false,
	}
	for ref, want := range cases {
		if got := legacyTarget(ref); got != want {
			t.Errorf("legacyTarget(%q) = %v, want %v", ref, got, want)
		}
	}
}

// TestOpenRefExplicitRef opens a ref other than the selected one under its
// segment, keeping the selected profile's name only when the refs match.
func TestOpenRefExplicitRef(t *testing.T) {
	credtest.Setup(t)
	resetSelection(t)
	if err := Select("home", "home"); err != nil {
		t.Fatal(err)
	}
	st, err := OpenRef("google-readonly/work")
	if err != nil {
		t.Fatal(err)
	}
	if st.Ref() != "google-readonly/work" || st.ProfileName() != "work" {
		t.Errorf("store = (%q, %q), want (google-readonly/work, work)", st.Ref(), st.ProfileName())
	}
	_ = st.Close()

	st, err = OpenRef("google-readonly/home")
	if err != nil {
		t.Fatal(err)
	}
	if st.ProfileName() != "home" {
		t.Errorf("ProfileName = %q, want home", st.ProfileName())
	}
	_ = st.Close()
}

// TestLegacyTokenHint: a non-default profile with no token is told where a
// pending pre-profile token goes; `default` (which migrates it) and a clean
// install get no hint.
func TestLegacyTokenHint(t *testing.T) {
	credtest.Setup(t)
	if got := LegacyTokenHint("google-readonly/work"); got != "" {
		t.Fatalf("hint with no legacy token = %q", got)
	}
	path, err := config.GetTokenPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"access_token":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got := LegacyTokenHint("google-readonly/work")
	if !strings.Contains(got, "--profile default") || !strings.Contains(got, "profiles rename default <name>") {
		t.Fatalf("hint = %q, want it to name --profile default and the rename", got)
	}
	if got := LegacyTokenHint("google-readonly/default"); got != "" {
		t.Fatalf("hint for default = %q, want none", got)
	}
}
