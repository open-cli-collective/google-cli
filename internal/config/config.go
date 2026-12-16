// Package config provides centralized configuration management for the application.
// It has no external dependency on other internal packages to avoid import cycles.
//
// Per the Open CLI Collective Secret-Handling Standard §1.2 / §2.3, no access
// secret is ever written here. The per-user OAuth token lives only in the OS
// keyring (via cli-common's credstore). The OAuth client JSON is deployment
// material (§1.2) and lives in a plain file referenced by oauth_client_path.
// This file owns config.yml: the configured profiles (each one account, with
// its OAuth client JSON path and granted scopes) and the optional §1.4
// file-backend opt-in.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/open-cli-collective/cli-common/credstore"
	"github.com/open-cli-collective/cli-common/profile"
	"github.com/open-cli-collective/cli-common/statedir"
	"gopkg.in/yaml.v3"
)

const (
	// CredentialsFile is the legacy OAuth client JSON filename (deployment
	// material). Superseded by OAuthClientFile; retained so the one-time
	// migration can find and relocate it.
	CredentialsFile = "credentials.json"
	// OAuthClientFile is the post-migration OAuth client JSON filename
	// (deployment material per §1.2 — not a secret, not in the keyring).
	OAuthClientFile = "oauth_client.json"
	// TokenFile is the legacy OAuth token fallback filename. Superseded by
	// the keyring; retained so the one-time migration can find it.
	TokenFile = "token.json"
	// ConfigFile is the legacy JSON config filename, read once for
	// transparent upgrade to ConfigFileYAML.
	ConfigFile = "config.json"
	// ConfigFileYAML is the authoritative config filename.
	ConfigFileYAML = "config.yml"
)

// File and directory permission constants for consistent security settings.
const (
	// DirPerm is the permission for config directories (owner rwx only).
	DirPerm = 0700
	// TokenPerm is the permission for the config file (owner rw only). The
	// config holds no secret, but there is no reason for it to be world
	// readable.
	TokenPerm = 0600
	// OutputDirPerm is the permission for output directories.
	OutputDirPerm = 0755
	// OutputFilePerm is the permission for output files, and for the OAuth
	// client JSON (deployment material — non-secret, org-internal).
	OutputFilePerm = 0644
)

// Config is google-readonly's config.yml. Everything here is safe for an org
// to ship via MDM (§1.2); none of it is an access secret. JSON tags are
// retained so a legacy config.json is read transparently for one upgrade.
//
// The pre-MON-5371 `cache_ttl_hours` field is gone — cache TTL is now
// hard-coded per resource per cli-common/docs/working-with-state.md §4.4. An
// older config.yml that still contains `cache_ttl_hours: N` continues to
// load cleanly (yaml.v3 silently ignores unknown fields); the value is just
// inert post-port.
type Config struct {
	// LegacyCredentialRef is the retired top-level credential_ref. It no
	// longer selects an account: every command that touches one names it with
	// --profile. It is read on load only to attribute the legacy top-level
	// oauth_client_path / granted_scopes (written before per-profile state
	// existed) to the profile they belonged to, and SaveConfig drops it.
	LegacyCredentialRef string `yaml:"credential_ref,omitempty" json:"credential_ref,omitempty"`
	// OAuthClientPath is the legacy top-level path accepted while loading
	// older config files. Canonical saves store it under Profiles instead.
	OAuthClientPath string `yaml:"oauth_client_path,omitempty" json:"oauth_client_path,omitempty"`
	// GrantedScopes is the legacy top-level scope record accepted during
	// migration. Canonical saves store it under Profiles instead.
	GrantedScopes []string `yaml:"granted_scopes,omitempty" json:"granted_scopes,omitempty"`
	// Profiles is the configured profiles, by name: each one account, with
	// its OAuth client JSON path, granted scopes and (after a rename) the
	// credstore segment its token lives under. Use ProfileSet to add,
	// rename or remove one, so no two profiles ever share a segment.
	Profiles map[string]ProfileConfig `yaml:"profiles,omitempty" json:"profiles,omitempty"`
	// Keyring carries the optional §1.4 explicit file-backend opt-in.
	Keyring KeyringConfig `yaml:"keyring,omitempty" json:"-"`
}

// ProfileConfig is the non-secret state owned by one profile. Its access
// token remains in the keyring under <service>/<credential segment>.
type ProfileConfig struct {
	// Record carries credential_profile: the credstore segment the token
	// lives under when the profile was renamed after signing in.
	profile.Record  `yaml:",inline"`
	OAuthClientPath string   `yaml:"oauth_client_path,omitempty" json:"oauth_client_path,omitempty"`
	GrantedScopes   []string `yaml:"granted_scopes,omitempty" json:"granted_scopes,omitempty"`
}

// ProfileSet is the configured profiles as a cli-common profile.Set, which
// keeps every profile's credential segment its own across add and rename.
type ProfileSet = profile.Set[ProfileConfig, *ProfileConfig]

// ProfileSet returns c's profiles as a profile.Set sharing c.Profiles, so
// Add, Rename and Remove change c in place. A nil map is created first.
func (c *Config) ProfileSet() ProfileSet {
	if c.Profiles == nil {
		c.Profiles = make(map[string]ProfileConfig)
	}
	return ProfileSet(c.Profiles)
}

// ProfileNames returns the configured profile names, sorted.
func (c *Config) ProfileNames() []string {
	if c == nil {
		return nil
	}
	return ProfileSet(c.Profiles).Names()
}

// ConfiguredProfileNames loads config.yml and returns its profile names. It
// reads no keyring item: it is the --profile guard's list of what exists.
func ConfiguredProfileNames() ([]string, error) {
	cfg, err := LoadConfigForRuntime()
	if err != nil {
		return nil, err
	}
	return cfg.ProfileNames(), nil
}

// ProfileNameForRef validates a full credential ref and returns its bare
// profile segment. It is the segment the token lives under, which is the
// profile's name unless the profile was renamed; Config.profileKeyForRef
// maps it back to the configured name.
func ProfileNameForRef(ref string) (string, error) {
	_, segment, err := credstore.ParseRef(ref)
	if err != nil {
		return "", fmt.Errorf("invalid credential ref %q: %w", ref, err)
	}
	return segment, nil
}

// profileKeyForRef returns the configured profile name whose credentials
// live under ref's segment. A renamed profile keeps its old segment, so the
// name can differ from the segment; profile.Set guarantees at most one
// profile holds a segment. With no profile holding it, the segment itself is
// the key (a profile not yet configured, or a legacy attribution).
func (c *Config) profileKeyForRef(ref string) (string, error) {
	segment, err := ProfileNameForRef(ref)
	if err != nil {
		return "", err
	}
	for name, state := range c.Profiles {
		if state.CredentialSegment(name) == segment {
			return name, nil
		}
	}
	return segment, nil
}

// ProfileOAuthForRef returns the exact profile-owned state for ref. It never
// falls back to legacy top-level fields or another profile.
func (c *Config) ProfileOAuthForRef(ref string) (ProfileConfig, bool, error) {
	if c == nil {
		return ProfileConfig{}, false, nil
	}
	name, err := c.profileKeyForRef(ref)
	if err != nil {
		return ProfileConfig{}, false, err
	}
	state, ok := c.Profiles[name]
	if !ok {
		return ProfileConfig{}, false, nil
	}
	state.OAuthClientPath = ExpandPath(state.OAuthClientPath)
	state.GrantedScopes = append([]string(nil), state.GrantedScopes...)
	return state, true, nil
}

// OAuthClientPathForRef returns the selected profile's client path, or an
// empty string when that profile has no owned client.
func (c *Config) OAuthClientPathForRef(ref string) string {
	state, ok, err := c.ProfileOAuthForRef(ref)
	if err != nil || !ok {
		return ""
	}
	return state.OAuthClientPath
}

// GrantedScopesForRef returns only the selected profile's recorded scopes.
// An unconfigured profile returns nil.
func (c *Config) GrantedScopesForRef(ref string) []string {
	state, ok, err := c.ProfileOAuthForRef(ref)
	if err != nil || !ok {
		return nil
	}
	return state.GrantedScopes
}

// SetProfileOAuth stores the OAuth client path and granted scopes of the
// profile whose credentials live under ref. Paths are expanded before
// persistence. The profile's credential record (credential_profile) is kept:
// it is not the caller's to change.
func (c *Config) SetProfileOAuth(ref string, state ProfileConfig) error {
	name, err := c.profileKeyForRef(ref)
	if err != nil {
		return err
	}
	if c.Profiles == nil {
		c.Profiles = make(map[string]ProfileConfig)
	}
	if prev, ok := c.Profiles[name]; ok {
		state.Record = prev.Record
	}
	state.OAuthClientPath = ExpandPath(state.OAuthClientPath)
	state.GrantedScopes = append([]string(nil), state.GrantedScopes...)
	c.Profiles[name] = state
	return nil
}

// ProfileOAuthClientPath returns the managed path for a new profile. The
// caller still needs to import/validate the JSON before associating it.
func ProfileOAuthClientPath(profile string) (string, error) {
	if _, err := credstore.FormatRef(serviceName(), profile); err != nil {
		return "", fmt.Errorf("invalid profile %q: %w", profile, err)
	}
	dir, err := GetConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "oauth_clients", profile+".json"), nil
}

func serviceName() string { return ServiceName() }

// KeyringConfig is the §1.4 backend selector. Backend == "file" forces the
// encrypted-file backend; empty means OS default selection (fail-closed on
// Linux when no Secret Service is available).
type KeyringConfig struct {
	Backend string `yaml:"backend,omitempty" json:"-"`
}

// legacyCacheSubdir is the pre-B2b cache location: a "cache" subdir inside the
// config dir. Retained only so the one-time relocation can find and remove it.
// A local literal (not cache.CacheDir) — internal/config must not import
// internal/cache.
const legacyCacheSubdir = "cache"

// configScope is the cli-common state-scope for the registered CLI's config
// dir. The scope name is the CLI's `DirName`; the resolver returns the native
// per-OS user config dir (Linux $XDG_CONFIG_HOME or ~/.config; macOS
// ~/Library/Application Support; Windows %APPDATA%) plus that scope. A relative
// $XDG_CONFIG_HOME on Linux now yields an error (intentional tightening per
// cli-common/docs/working-with-state.md §1.1). It is a function, not a
// package var, so it reads DirName after Register has populated it rather than
// capturing an empty value at package-init time.
func configScope() statedir.Scope { return statedir.Scope{Name: DirName} }

// configDirPath resolves the configuration directory WITHOUT creating it.
// Delegated to cli-common/statedir so the per-OS dir is native everywhere.
func configDirPath() (string, error) {
	return configScope().ConfigDir()
}

// GetConfigDir returns the configuration directory, creating it if needed.
func GetConfigDir() (string, error) {
	return configScope().ConfigDirEnsured()
}

// GetConfigDirNoCreate resolves the configuration directory WITHOUT creating
// it — for side-effect-free callers such as `config clear --all` (incl.
// `--dry-run`). Symmetric with GetConfigPathNoCreate.
func GetConfigDirNoCreate() (string, error) {
	return configDirPath()
}

// CacheDirPath resolves the OS-designated cache directory WITHOUT creating it
// (used by `config clear --all --dry-run` and tests). os.UserCacheDir gives
// the canonical per-OS root: Linux $XDG_CACHE_HOME or ~/.cache, macOS
// ~/Library/Caches, Windows %LocalAppData%. We append only DirName — no
// platform-specific suffix — to keep all three consistent.
func CacheDirPath() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, DirName), nil
}

// GetCacheDir returns the cache directory, creating it if needed.
func GetCacheDir() (string, error) {
	cacheDir, err := CacheDirPath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(cacheDir, DirPerm); err != nil { //nolint:gosec // not user-controlled
		return "", err
	}
	return cacheDir, nil
}

// LegacyCacheDir resolves the pre-B2b cache directory (a "cache" subdir of the
// config dir) WITHOUT creating anything — for the one-time relocation only.
func LegacyCacheDir() (string, error) {
	configDir, err := configDirPath()
	if err != nil {
		return "", err
	}
	return filepath.Join(configDir, legacyCacheSubdir), nil
}

// GetCredentialsPath returns the path to the LEGACY credentials.json
// (deployment material). Used by the one-time migration to relocate it to
// OAuthClientPath; not the runtime client-JSON source post-migration.
func GetCredentialsPath() (string, error) { return inDir(CredentialsFile) }

// GetTokenPath returns the path to the LEGACY token.json fallback. Used only
// by the one-time migration into the keyring.
func GetTokenPath() (string, error) { return inDir(TokenFile) }

// GetConfigPath returns the authoritative config file path (config.yml).
func GetConfigPath() (string, error) { return inDir(ConfigFileYAML) }

// GetConfigPathNoCreate is GetConfigPath WITHOUT creating the config dir —
// for side-effect-free paths such as `config clear --dry-run`.
func GetConfigPathNoCreate() (string, error) {
	dir, err := configDirPath()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, ConfigFileYAML), nil
}

// LegacyConfigJSONPath returns the pre-migration config.json path.
func LegacyConfigJSONPath() (string, error) { return inDir(ConfigFile) }

// DefaultOAuthClientPath is the expanded absolute default for
// OAuthClientPath: <configdir>/oauth_client.json.
func DefaultOAuthClientPath() (string, error) { return inDir(OAuthClientFile) }

func inDir(name string) (string, error) {
	dir, err := GetConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name), nil
}

// ExpandPath resolves a leading ~ and makes the path absolute. Stored config
// values are always expanded; ~ is for display only (ShortenPath).
func ExpandPath(p string) string {
	if p == "" {
		return p
	}
	if p == "~" || (len(p) >= 2 && p[:2] == "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, p[1:])
		}
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

// ShortenPath replaces the home directory prefix with ~ for display, so
// errors and `config show` do not expose usernames.
func ShortenPath(path string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	if len(path) >= len(home) && path[:len(home)] == home {
		return "~" + path[len(home):]
	}
	return path
}

// LoadConfig loads config.yml. The strict variant — used by `gro init`'s
// relocation gate and by tests. Returns ErrRelocationConflict (with a wrapped
// detail message) when both the old hand-rolled and new statedir-resolved
// dirs contain materially-different config.yml files; on conflict, the
// canonical new-dir config is still returned alongside the error so callers
// can choose to soft-degrade. Runtime call sites should use
// LoadConfigForRuntime instead — see relocate.go.
//
// If new/config.yml is absent but old-only is present (the MON-5371
// macOS/Windows pre-init steady state), the old file is transparently read.
// If neither YAML is present, a legacy config.json is read once at the new
// dir (post-init); if that is also absent, defaults are returned.
//
// Defaults are always applied to the returned *Config.
func LoadConfig() (*Config, error) {
	relErr := error(nil)
	reloc, derr := DetectConfigRelocation()
	if derr != nil && errors.Is(derr, ErrRelocationConflict) {
		// Both-present-divergent — still return the canonical new-dir cfg so
		// callers can soft-degrade via LoadConfigForRuntime.
		relErr = derr
	} else if derr != nil && !errors.Is(derr, ErrRelocationConflict) {
		return nil, derr
	}

	// Priority: new/config.yml → old/config.yml (only if new is absent) →
	// legacy config.json at the new dir. We attempt the new-dir read even
	// when relErr is set (a detect-time ErrRelocationConflict) so callers
	// soft-degrading via LoadConfigForRuntime actually get the user's new-
	// dir settings (non-default OAuthClientPath, recorded GrantedScopes,
	// etc.) — returning all-defaults instead would silently mask issues
	// like a re-auth requirement or break OAuth client resolution. On a
	// parse error while relErr is set we DON'T re-surface the bare parse
	// error: the wrapped conflict already names both paths and the cause,
	// and a hard-fail here would defeat the soft-degrade contract.
	cfg := &Config{}
	read := false
	if reloc.NewPath != "" {
		newYML := filepath.Join(reloc.NewPath, ConfigFileYAML)
		if data, err := os.ReadFile(newYML); err == nil { //nolint:gosec // path from validated dir
			if uerr := yaml.Unmarshal(data, cfg); uerr != nil {
				if relErr != nil {
					// Already returning a conflict; keep cfg empty for this side
					// rather than propagate a parse error LoadConfigForRuntime
					// can't soft-degrade.
					cfg = &Config{}
				} else {
					return nil, fmt.Errorf("parse config %s: %w", newYML, uerr)
				}
			} else {
				read = true
			}
		} else if !os.IsNotExist(err) {
			if relErr != nil {
				cfg = &Config{}
			} else {
				return nil, fmt.Errorf("read config %s: %w", newYML, err)
			}
		}
	}
	if !read && reloc.Kind == relocOldOnly && reloc.OldPath != "" {
		// Try old/config.yml first; fall back to old/config.json (a
		// pre-MON-5371 macOS/Windows user may be on either form).
		oldYML := filepath.Join(reloc.OldPath, ConfigFileYAML)
		if data, err := os.ReadFile(oldYML); err == nil { //nolint:gosec // path from hand-rolled legacy dir
			if uerr := yaml.Unmarshal(data, cfg); uerr != nil {
				return nil, fmt.Errorf("parse config %s: %w", oldYML, uerr)
			}
			read = true
		} else if !os.IsNotExist(err) {
			return nil, fmt.Errorf("read config %s: %w", oldYML, err)
		}
		if !read {
			oldJSON := filepath.Join(reloc.OldPath, ConfigFile)
			if data, err := os.ReadFile(oldJSON); err == nil { //nolint:gosec // path from hand-rolled legacy dir
				if jerr := json.Unmarshal(data, cfg); jerr != nil {
					return nil, fmt.Errorf("parse legacy config %s: %w", oldJSON, jerr)
				}
				read = true
			} else if !os.IsNotExist(err) {
				return nil, fmt.Errorf("read config %s: %w", oldJSON, err)
			}
		}
	}
	if !read && relErr == nil {
		if jerr := loadLegacyJSON(cfg); jerr != nil {
			return nil, jerr
		}
		read = true // loadLegacyJSON either populated cfg or left it empty (fresh install)
	}

	// If a relocation conflict happened AND we could not actually read the
	// canonical config (e.g. malformed YAML in new, or malformed legacy
	// JSON), soft-degrade is unsafe — the runtime command would silently
	// fall back to default settings (e.g. swap credential_ref back to the
	// default) and mask a real problem. Return nil cfg so
	// LoadConfigForRuntime hard-fails instead of warning-and-defaulting.
	if !read && relErr != nil {
		return nil, relErr
	}

	if err := cfg.applyDefaults(); err != nil {
		return nil, err
	}
	return cfg, relErr
}

// loadLegacyJSON reads a pre-migration config.json if present (absent is not
// an error — that is the fresh-install steady state).
func loadLegacyJSON(cfg *Config) error {
	jsonPath, err := LegacyConfigJSONPath()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(jsonPath) //nolint:gosec // path from config dir
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read legacy config %s: %w", jsonPath, err)
	}
	if err := json.Unmarshal(data, cfg); err != nil {
		return fmt.Errorf("parse legacy config %s: %w", jsonPath, err)
	}
	return nil
}

// legacyOwner is the profile the legacy top-level oauth_client_path and
// granted_scopes belong to: the one the retired credential_ref named when
// they were written, or `default` when it named none (the only profile a
// config from before profiles could have meant). Used for that one-time
// attribution only; it selects nothing.
//
// The owner is resolved through the credential segment, so a profile renamed
// away from `default` (credential_profile: default) still owns that state and
// no second profile is ever created on that segment.
func (c *Config) legacyOwner() (string, error) {
	ref := c.LegacyCredentialRef
	if ref == "" {
		ref = serviceName() + "/" + legacyDefaultProfile
	}
	return c.profileKeyForRef(ref)
}

// legacyDefaultProfile is the profile a pre-profile config's top-level
// OAuth state belonged to. It is a migration constant, never a default
// selection: commands still require --profile.
const legacyDefaultProfile = "default"

func (c *Config) applyDefaults() error {
	// Validate and normalize profile-owned state first. A malformed profile key
	// must fail closed instead of silently becoming another account's state.
	for profile, state := range c.Profiles {
		if _, err := credstore.FormatRef(serviceName(), profile); err != nil {
			return fmt.Errorf("invalid profile %q in config: %w", profile, err)
		}
		state.OAuthClientPath = ExpandPath(state.OAuthClientPath)
		state.GrantedScopes = append([]string(nil), state.GrantedScopes...)
		c.Profiles[profile] = state
	}

	// Legacy top-level client/scopes are attached only to the profile they
	// were written for. A new profile never inherits them. Divergent mixed
	// state fails loudly so a save cannot silently discard user-authored
	// values.
	active, err := c.legacyOwner()
	if err != nil {
		return err
	}
	legacy := ProfileConfig{
		OAuthClientPath: ExpandPath(c.OAuthClientPath),
		GrantedScopes:   append([]string(nil), c.GrantedScopes...),
	}
	if legacy.OAuthClientPath != "" || c.GrantedScopes != nil {
		state, ok := c.Profiles[active]
		if ok {
			if legacy.OAuthClientPath != "" && state.OAuthClientPath != "" &&
				!oauthClientPathEquivalent(legacy.OAuthClientPath, state.OAuthClientPath) {
				return fmt.Errorf("profile %q has divergent legacy and profile OAuth client paths", active)
			}
			if c.GrantedScopes != nil && state.GrantedScopes != nil &&
				!scopesEqual(legacy.GrantedScopes, state.GrantedScopes) {
				return fmt.Errorf("profile %q has divergent legacy and profile granted scopes", active)
			}
			if state.OAuthClientPath == "" {
				state.OAuthClientPath = legacy.OAuthClientPath
			}
			if state.GrantedScopes == nil && c.GrantedScopes != nil {
				state.GrantedScopes = append([]string(nil), c.GrantedScopes...)
			}
			c.Profiles[active] = state
		} else {
			if c.Profiles == nil {
				c.Profiles = make(map[string]ProfileConfig)
			}
			c.Profiles[active] = legacy
		}
	}
	// The attribution is one-shot: once the legacy state lives under its
	// profile, the in-memory top-level fields are cleared, so a later save
	// (after a rename or remove) can never attribute them again and resurrect
	// a profile on a segment another profile holds.
	c.OAuthClientPath = ""
	c.GrantedScopes = nil
	c.LegacyCredentialRef = ""
	return nil
}

func oauthClientPathEquivalent(a, b string) bool {
	return ExpandPath(a) == ExpandPath(b)
}

func scopesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[string]int, len(a))
	for _, s := range a {
		seen[s]++
	}
	for _, s := range b {
		seen[s]--
	}
	for _, n := range seen {
		if n != 0 {
			return false
		}
	}
	return true
}

// SaveConfig writes config.yml at 0600 under a 0700 directory using an atomic
// temp-file-in-same-dir → chmod 0600 → rename (§3 standard). The unique temp
// name from os.CreateTemp means a same-process concurrent save and a
// crash-leftover from a prior run can never collide; a hard-crash orphan tmp
// is harmless (never read as config). OAuthClientPath is persisted expanded +
// absolute so os.ReadFile never sees a literal ~.
func SaveConfig(cfg *Config) error {
	dir, err := GetConfigDir()
	if err != nil {
		return err
	}
	// Serialize a copy: persisting an expanded path must not mutate the
	// caller's *Config (a caller inspecting OAuthClientPath after SaveConfig
	// would otherwise observe an unexpectedly rewritten value).
	out := *cfg
	out.Profiles = cloneProfiles(cfg.Profiles)
	for profile := range out.Profiles {
		if _, perr := credstore.FormatRef(serviceName(), profile); perr != nil {
			return fmt.Errorf("invalid profile %q in config: %w", profile, perr)
		}
	}
	if profile, perr := out.legacyOwner(); perr == nil {
		legacy := ProfileConfig{
			OAuthClientPath: ExpandPath(out.OAuthClientPath),
			GrantedScopes:   append([]string(nil), out.GrantedScopes...),
		}
		if legacy.OAuthClientPath != "" || out.GrantedScopes != nil {
			state, ok := out.Profiles[profile]
			if !ok {
				if out.Profiles == nil {
					out.Profiles = make(map[string]ProfileConfig)
				}
				out.Profiles[profile] = legacy
			} else {
				if legacy.OAuthClientPath != "" && state.OAuthClientPath != "" &&
					!oauthClientPathEquivalent(legacy.OAuthClientPath, state.OAuthClientPath) {
					return fmt.Errorf("profile %q has divergent legacy and profile OAuth client paths", profile)
				}
				if out.GrantedScopes != nil && state.GrantedScopes != nil &&
					!scopesEqual(out.GrantedScopes, state.GrantedScopes) {
					return fmt.Errorf("profile %q has divergent legacy and profile granted scopes", profile)
				}
				if state.OAuthClientPath == "" {
					state.OAuthClientPath = legacy.OAuthClientPath
				}
				if state.GrantedScopes == nil && out.GrantedScopes != nil {
					state.GrantedScopes = append([]string(nil), out.GrantedScopes...)
				}
				out.Profiles[profile] = state
			}
		}
	}
	// Legacy fields are load-time compatibility only. Persist canonical
	// profile-owned state so the next save cannot reintroduce a global fallback.
	out.OAuthClientPath = ""
	out.GrantedScopes = nil
	// The retired credential_ref selects nothing; drop it on save.
	out.LegacyCredentialRef = ""
	data, err := yaml.Marshal(&out)
	if err != nil {
		return err
	}

	final := filepath.Join(dir, ConfigFileYAML)
	tmp, err := os.CreateTemp(dir, "config-*.yml.tmp")
	if err != nil {
		return fmt.Errorf("creating temp config file: %w", err)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("writing temp config file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("closing temp config file: %w", err)
	}
	if err := os.Chmod(tmpPath, TokenPerm); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("setting config file mode: %w", err)
	}
	if err := os.Rename(tmpPath, final); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("finalizing config file: %w", err)
	}
	return nil
}

func cloneProfiles(in map[string]ProfileConfig) map[string]ProfileConfig {
	if in == nil {
		return nil
	}
	out := make(map[string]ProfileConfig, len(in))
	for profile, state := range in {
		state.OAuthClientPath = ExpandPath(state.OAuthClientPath)
		state.GrantedScopes = append([]string(nil), state.GrantedScopes...)
		out[profile] = state
	}
	return out
}
