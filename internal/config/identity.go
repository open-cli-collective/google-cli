package config

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/open-cli-collective/cli-common/credstore"
	"github.com/open-cli-collective/cli-common/statedir"
	"gopkg.in/yaml.v3"
)

// Identity carries the per-CLI values that were previously compile-time
// constants in google-readonly (DirName) plus the OAuth
// scope set and user-facing product name. It is the single seam that lets the
// internal infrastructure back multiple Google CLIs (e.g. gro, grw): each CLI process
// registers its identity exactly once at startup — from main, before any other
// config/keychain/auth call — so the application resolves the correct config/cache
// dir, keyring service, env-var prefixes, requested scopes, and message wording
// for that CLI.
//
// DirName drives everything downstream: the native per-OS config dir and cache
// dir (via cli-common/statedir), the keyring service segment, and the derived
// env-var prefixes (<SERVICE>_KEYRING_BACKEND, <SERVICE>_KEYRING_PASSPHRASE,
// the retired <SERVICE>_CREDENTIAL_REF). There is no default credential ref:
// every command that touches an account names its profile with --profile.
type Identity struct {
	// DirName is the config/cache dir name, keyring service segment, and
	// env-var prefix source (e.g. "google-readonly").
	DirName string
	// ProductName is the user-facing command/product name spliced into
	// messages (e.g. "gro" -> "run 'gro init'").
	ProductName string
	// Scopes is the OAuth scope set requested at init and validated for drift.
	Scopes []string
	// ScopeDescriptions maps scope URLs to human-friendly descriptions used by
	// the init wizard and the scope-drift re-auth prompt.
	ScopeDescriptions map[string]string
	// SiblingDirNames lists the DirNames of sibling CLIs whose OAuth client
	// JSON (deployment material, not a secret) this CLI may reuse during init,
	// so a user who has already set up a sibling need not paste it again. E.g.
	// grw lists "google-readonly" so `grw init` can adopt gro's OAuth client.
	SiblingDirNames []string
}

// DirName is the config/cache directory name and keyring service segment for
// the registered CLI. Populated by Register; empty until then.
var DirName string

var (
	productName       string
	scopes            []string
	scopeDescriptions map[string]string
	siblingDirNames   []string
)

// Register stores the process-wide CLI identity. Call it exactly once from
// main, before any other config/keychain/auth call. It panics if DirName is
// empty or not a valid keyring service name, because every downstream path
// (keyring service, config dir, env-var names) derives from it and a silent
// empty value would resolve to the wrong — possibly shared — location.
func Register(id Identity) {
	if id.DirName == "" {
		panic("config.Register: DirName is required")
	}
	if _, err := credstore.FormatRef(id.DirName, "p"); err != nil {
		panic("config.Register: DirName is not a keyring service name: " + err.Error())
	}
	DirName = id.DirName
	productName = id.ProductName
	scopes = append([]string(nil), id.Scopes...)
	scopeDescriptions = id.ScopeDescriptions
	siblingDirNames = append([]string(nil), id.SiblingDirNames...)
}

// ServiceName is the registered CLI's keyring service segment (its DirName,
// e.g. "google-readonly"). A profile's credential ref is
// <ServiceName>/<credential segment>.
func ServiceName() string { return DirName }

// SiblingOAuthClientPathForProfile finds an OAuth client JSON (deployment
// material, not a secret) explicitly owned by the profile of the same name in
// a sibling CLI, so init can reuse it instead of asking for a second paste.
// Legacy top-level client state is eligible only when it belonged to that
// profile; another sibling profile is never a fallback. An empty profile
// finds nothing.
func SiblingOAuthClientPathForProfile(profile string) (path, siblingDirName string, ok bool) {
	if profile == "" {
		return "", "", false
	}
	for _, name := range siblingDirNames {
		dir, err := (statedir.Scope{Name: name}).ConfigDir()
		if err != nil {
			continue
		}
		if p, found := siblingProfileClient(dir, profile); found {
			return p, name, true
		}
	}
	return "", "", false
}

func siblingProfileClient(dir, profile string) (string, bool) {
	path := filepath.Join(dir, ConfigFileYAML)
	data, err := os.ReadFile(path) //nolint:gosec // sibling config path is resolved from registered identity
	if err != nil {
		if !os.IsNotExist(err) {
			return "", false
		}
		// A sibling with no config.yml predates profiles: its one account is
		// the legacy `default` profile, at the historical shared client path.
		if profile != legacyDefaultProfile {
			return "", false
		}
		p := filepath.Join(dir, OAuthClientFile)
		info, serr := os.Stat(p)
		return p, serr == nil && !info.IsDir()
	}

	var raw struct {
		CredentialRef   string                   `yaml:"credential_ref" json:"credential_ref"`
		OAuthClientPath string                   `yaml:"oauth_client_path" json:"oauth_client_path"`
		Profiles        map[string]ProfileConfig `yaml:"profiles" json:"profiles"`
	}
	if err := yaml.Unmarshal(data, &raw); err != nil {
		if err := json.Unmarshal(data, &raw); err != nil {
			return "", false
		}
	}
	if state, ok := raw.Profiles[profile]; ok && state.OAuthClientPath != "" {
		p := ExpandPath(state.OAuthClientPath)
		if info, serr := os.Stat(p); serr == nil && !info.IsDir() {
			return p, true
		}
	}
	// Legacy top-level client state belongs to the profile the sibling's
	// retired credential_ref named when it was written (migration only).
	active := legacyDefaultProfile
	if raw.CredentialRef != "" {
		if _, p, perr := credstore.ParseRef(raw.CredentialRef); perr == nil {
			active = p
		}
	}
	if active != profile || raw.OAuthClientPath == "" {
		return "", false
	}
	p := ExpandPath(raw.OAuthClientPath)
	info, serr := os.Stat(p)
	return p, serr == nil && !info.IsDir()
}

// RegisterForTest registers a canonical identity for internal package tests
// (and for any test helper that needs a valid identity without
// caring about the specific CLI). It mirrors the historical google-readonly
// values so identity-specific assertions ported from that CLI keep passing. It
// is exported (not a _test.go helper) so sibling test packages such as
// credtest can call it without an import cycle; production CLIs never call it —
// they call Register with their own Identity from main.
func RegisterForTest() {
	Register(Identity{
		DirName:     "google-readonly",
		ProductName: "gro",
		Scopes: []string{
			"https://www.googleapis.com/auth/gmail.modify",
			"https://www.googleapis.com/auth/calendar.readonly",
			"https://www.googleapis.com/auth/calendar.events",
			"https://www.googleapis.com/auth/contacts",
			"https://www.googleapis.com/auth/userinfo.profile",
			"https://www.googleapis.com/auth/drive.readonly",
			"https://www.googleapis.com/auth/drive.metadata",
		},
		ScopeDescriptions: map[string]string{
			"https://www.googleapis.com/auth/gmail.modify":      "Gmail Modify — read messages, plus label, archive, star, and mark read/unread.",
			"https://www.googleapis.com/auth/calendar.readonly": "Calendar Read-Only — read calendars and events.",
			"https://www.googleapis.com/auth/calendar.events":   "Calendar Events — read and update events (RSVP, color).",
			"https://www.googleapis.com/auth/contacts":          "Contacts — read contacts and groups, plus manage group membership and starring.",
			"https://www.googleapis.com/auth/userinfo.profile":  "Profile — read the authenticated user's name and email address.",
			"https://www.googleapis.com/auth/drive.readonly":    "Drive Read-Only — read files and metadata.",
			"https://www.googleapis.com/auth/drive.metadata":    "Drive Metadata — read and update file metadata (star/unstar).",
		},
	})
}

// ProductName returns the registered user-facing product/command name.
func ProductName() string { return productName }

// Scopes returns a copy of the registered OAuth scope set.
func Scopes() []string { return append([]string(nil), scopes...) }

// ScopeDescriptions returns the registered scope-description map (may be nil).
func ScopeDescriptions() map[string]string { return scopeDescriptions }
