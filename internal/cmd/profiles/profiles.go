// Package profiles is the config side of the `profiles list|add|rename|remove`
// command, which cli-common's profilecmd builds. A profile is one Google
// account: its entry under `profiles:` in config.yml (OAuth client path,
// granted scopes) and its token in the keyring under
// <service>/<credential segment>. Every command that touches an account
// names its profile with --profile; there is no default and no "current"
// profile, so nothing here switches one.
package profiles

import (
	"fmt"
	"io"
	"os"

	"github.com/open-cli-collective/google-cli/internal/config"
	"github.com/open-cli-collective/google-cli/internal/keychain"
)

// Host implements profilecmd.Host over config.yml and the keyring. Every
// change is a locked load-modify-save (config.UpdateConfig), so concurrent
// invocations cannot drop each other's profile entries.
type Host struct{}

// Stderr receives notes for the person (a var so tests can capture it).
var Stderr io.Writer = os.Stderr

// DeleteCredentials deletes the token stored under ref, treating an absent
// token as deleted. A var so tests can substitute.
var DeleteCredentials = func(ref string) error {
	st, err := keychain.OpenRef(ref)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	return st.DeleteToken()
}

// List returns the configured profile names. It reads config.yml only, never
// a keyring item.
func (Host) List() ([]string, error) {
	return config.ConfiguredProfileNames()
}

// Add records a new, signed-out profile in config.yml. Sign it in with
// `--profile <name> init` (or `--profile <name> set-credential`).
func (Host) Add(name string) error {
	return update(func(cfg *config.Config) error {
		return cfg.ProfileSet().Add(name)
	})
}

// Rename renames a profile in config.yml. Its token keeps its keyring name:
// the entry records credential_profile, so macOS asks for no new grant. When
// it does, the person is told that an older release cannot read it.
func (Host) Rename(from, to string) error {
	var segment string
	err := update(func(cfg *config.Config) error {
		if err := cfg.ProfileSet().Rename(from, to, config.ProductName()); err != nil {
			return err
		}
		segment = cfg.Profiles[to].CredentialProfile
		return nil
	})
	if err == nil && segment != "" {
		_, _ = fmt.Fprintf(Stderr, "profile %q keeps its token under its old keyring name %q (credential_profile in config.yml).\n"+
			"A %s release before 3.0 ignores credential_profile and would show %q signed out: "+
			"before downgrading, run `%s profiles rename %s %s`.\n",
			to, segment, config.ProductName(), to, config.ProductName(), to, segment)
	}
	return err
}

// Remove deletes the profile's token under its credential segment (an
// absent token counts as deleted), then its config entry, so a remove
// interrupted between the two finishes when run again.
//
// The keyring delete runs outside the config lock: it can wait on a
// Keychain unlock or a passphrase prompt for as long as the person takes,
// and holding the lock that long would block every other writer. The lock
// is held only to read the segment, and again to drop the entry. The second
// step refuses if the profile was renamed onto another segment, or replaced,
// in between, and treats a profile already removed by then as removed.
func (Host) Remove(name string) error {
	segment, err := segmentOf(name)
	if err != nil {
		return err
	}
	ref := config.ServiceName() + "/" + segment
	if err := DeleteCredentials(ref); err != nil {
		return fmt.Errorf("deleting the credentials of profile %q (%s): %w", name, ref, err)
	}
	return update(func(cfg *config.Config) error {
		set := cfg.ProfileSet()
		if _, ok := set[name]; !ok {
			return nil // removed by another invocation meanwhile
		}
		now, err := set.Segment(name, config.ProductName())
		if err != nil {
			return err
		}
		if now != segment {
			return fmt.Errorf("profile %q changed while it was being removed (its credential segment is now %q, was %q); its config entry is kept: run the remove again",
				name, now, segment)
		}
		_, err = set.Remove(name, config.ProductName())
		return err
	})
}

// segmentOf reads name's credential segment under the config lock, without
// changing config.yml. An unknown name is profile.Unknown (exit 2).
func segmentOf(name string) (string, error) {
	unlock, err := config.LockConfig()
	if err != nil {
		return "", err
	}
	defer unlock()
	cfg, err := config.LoadConfigForRuntime()
	if err != nil {
		return "", err
	}
	return cfg.ProfileSet().Segment(name, config.ProductName())
}

// update is config.UpdateConfig; profile usage errors pass through as they
// are, so they keep their exit code 2.
func update(fn func(*config.Config) error) error { return config.UpdateConfig(fn) }
