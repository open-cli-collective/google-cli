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

	"github.com/open-cli-collective/google-cli/internal/config"
	"github.com/open-cli-collective/google-cli/internal/keychain"
)

// Host implements profilecmd.Host over config.yml and the keyring.
type Host struct{}

// LoadConfig and SaveConfig are the config seams (vars so tests can
// substitute).
var (
	LoadConfig = config.LoadConfigForRuntime
	SaveConfig = config.SaveConfig
)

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
	cfg, err := LoadConfig()
	if err != nil {
		return nil, err
	}
	return cfg.ProfileNames(), nil
}

// Add records a new, signed-out profile in config.yml. Sign it in with
// `init --profile <name>` (or `set-credential --profile <name>`).
func (Host) Add(name string) error {
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}
	if err := cfg.ProfileSet().Add(name); err != nil {
		return err
	}
	return save(cfg)
}

// Rename renames a profile in config.yml. Its token keeps its keyring name:
// the entry records credential_profile, so macOS asks for no new grant.
func (Host) Rename(from, to string) error {
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}
	if err := cfg.ProfileSet().Rename(from, to, config.ProductName()); err != nil {
		return err
	}
	return save(cfg)
}

// Remove deletes the profile's token under its credential segment (an
// absent token counts as deleted), then its config entry, so a remove
// interrupted between the two finishes when run again.
func (Host) Remove(name string) error {
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}
	segment, err := cfg.ProfileSet().Remove(name, config.ProductName())
	if err != nil {
		return err
	}
	ref := config.ServiceName() + "/" + segment
	if err := DeleteCredentials(ref); err != nil {
		return fmt.Errorf("deleting the credentials of profile %q (%s): %w", name, ref, err)
	}
	return save(cfg)
}

func save(cfg *config.Config) error {
	if err := SaveConfig(cfg); err != nil {
		return fmt.Errorf("saving config: %w", err)
	}
	return nil
}
