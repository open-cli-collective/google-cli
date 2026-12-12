package keychain

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/open-cli-collective/cli-common/credstore"
	"golang.org/x/oauth2/google"

	"github.com/open-cli-collective/google-cli/internal/config"
	"github.com/open-cli-collective/google-cli/internal/migrationsink"
)

// One-time legacy migration (§1.8 / §2.3). Two independent artifacts:
//
//  1. The per-user OAuth token (an access secret): historically in the macOS
//     login Keychain (`security`, service google-readonly / account
//     oauth_token), the Linux Secret Service (`secret-tool`, same coords), or
//     a plaintext token.json fallback. Migrated into the credstore bundle key
//     oauth_token, originals then removed. Conflicts (legacy vs legacy, or
//     legacy vs an existing keyring value) fail loudly per §1.8 — detected
//     before any write/delete; nothing is touched on conflict; no value is
//     ever printed.
//
//  2. The OAuth client JSON (deployment material, §1.2 — NOT a secret):
//     legacy credentials.json relocated to oauth_client_path. Lossless and
//     idempotent; no conflict-fail-loud secret machinery.

// legacyKeychainService() is the historical service name (also the secret-tool
// "service" attribute) — the registered CLI's DirName. The account/key was
// already "oauth_token", so unlike slck there is no field rename. It is a
// function, not a const, because DirName is populated by config.Register at
// startup rather than at compile time.
func legacyKeychainService() string { return config.DirName }

// candidate is one discovered legacy token value.
type candidate struct {
	location string       // non-secret descriptor (never the value)
	value    string       // the serialized oauth2.Token JSON
	deleter  func() error // removes this specific legacy original
}

// migrateLegacyOverwrite runs the one-time migration. overwrite (the §1.8
// `--overwrite` path) forces a legacy value over an existing keyring entry;
// it cannot resolve a legacy-vs-legacy disagreement — the user must pick.
func migrateLegacyOverwrite(s *Store, cfg *config.Config, overwrite bool) error {
	// Deployment material first (independent of the secret; never blocks the
	// token path and never fails loud for a non-secret).
	clientPathBefore := cfg.OAuthClientPathForRef(s.ref)
	removeLegacyClient, err := migrateOAuthClientJSONDeferred(cfg, s.ref)
	if err != nil {
		return err
	}
	clientPathChanged := clientPathBefore != cfg.OAuthClientPathForRef(s.ref)
	// The migration's only config change is this client association. Every
	// save below reloads config.yml under the write lock and re-applies just
	// that change, so a `profiles add|rename` committed by a parallel
	// invocation while the migration ran is never overwritten by cfg, the
	// snapshot loaded before it.
	apply := migratedClientChange(s.ref, "")
	if clientPathChanged {
		apply = migratedClientChange(s.ref, cfg.OAuthClientPathForRef(s.ref))
	}

	// Promote a legacy config.json to config.yml so §2.3's "read transparently
	// once" actually holds even when there is no legacy token to migrate.
	promotedConfig, err := promoteLegacyConfigJSON(apply)
	if err != nil {
		return err
	}

	cands := discover()
	if len(cands) == 0 {
		// migrateOAuthClientJSON can have associated a moved legacy client with
		// the selected profile even when there is no legacy token. Persist that
		// association, unless promotion already saved the same canonical config.
		if clientPathChanged && !promotedConfig {
			if err := config.UpdateConfig(apply); err != nil {
				return fmt.Errorf("migration succeeded but writing config.yml failed: %w", err)
			}
		}
		if removeLegacyClient != nil {
			if err := removeLegacyClient(); err != nil {
				return err
			}
		}
		return nil // nothing legacy on disk/keychain — the steady state
	}

	plan, err := planMigration(s.service, s.profile, s.ref, cands,
		func() (string, bool) { return currentValue(s) }, overwrite)
	if err != nil {
		return err
	}

	if plan.write != "" {
		var opts []credstore.SetOpt
		if overwrite {
			opts = append(opts, credstore.WithOverwrite())
		}
		if _, err := s.cs.SetBundle(s.profile, map[string]string{KeyOAuthToken: plan.write}, opts...); err != nil {
			return fmt.Errorf("migrate to keyring %s: %w", s.ref, err)
		}
	}

	// Surface the §1.8 signal only for a key actually moved this run. Record
	// the machine-readable block; output.JSON splices it for JSON commands,
	// and root.runRoot flushes the human stderr line otherwise.
	if plan.signal {
		human := fmt.Sprintf("%s: migrated %s into keyring %s (from %s; legacy original removed)",
			config.ProductName(), plan.change.Field, s.ref, plan.change.From)
		migrationsink.Record(credstore.NewMigrationBlock(plan.change), human)
	}

	for _, del := range plan.cleanups {
		if err := del(); err != nil {
			return fmt.Errorf("migration wrote the keyring but could not remove a legacy original (%s): %w", s.ref, err)
		}
	}
	if err := config.UpdateConfig(apply); err != nil {
		return fmt.Errorf("migration succeeded but writing config.yml failed: %w", err)
	}
	if removeLegacyClient != nil {
		if err := removeLegacyClient(); err != nil {
			return err
		}
	}
	return nil
}

// migratedClientChange returns the migration's config change, applied to a
// config freshly loaded under the write lock (config.UpdateConfig): record
// clientPath as ref's OAuth client unless that profile has one by now. An
// empty clientPath changes nothing; the save still writes config.yml in
// canonical form. No caller holds the config lock while the migration runs
// (`init` runs EnsureMigrated before it takes the lock, and the lock is not
// reentrant), so the migration takes it itself.
func migratedClientChange(ref, clientPath string) func(*config.Config) error {
	return func(c *config.Config) error {
		if clientPath == "" {
			return nil
		}
		state, _, err := c.ProfileOAuthForRef(ref)
		if err != nil {
			return err
		}
		if state.OAuthClientPath != "" {
			return nil
		}
		state.OAuthClientPath = clientPath
		return c.SetProfileOAuth(ref, state)
	}
}

// migrationPlan is the pure result of resolving discovered candidates.
type migrationPlan struct {
	write    string                    // value to SetBundle under oauth_token ("" = none)
	signal   bool                      // emit the §1.8 signal this run
	change   credstore.MigrationChange // _migration entry / stderr field
	cleanups []func() error            // legacy deleters (post-write)
}

// planMigration is the pure §1.8 resolver: every conflict is detected before
// any mutation is proposed. It performs no I/O — `current` injects the
// existing keyring value lookup — so all branches (legacy-vs-legacy
// disagreement, legacy-vs-target, idempotent equal, overwrite) are
// unit-testable with synthetic candidates.
func planMigration(service, profile, ref string, cands []candidate,
	current func() (string, bool), overwrite bool) (migrationPlan, error) {

	if len(cands) == 0 {
		return migrationPlan{}, nil // nothing legacy — pure no-op
	}

	distinct := map[string]bool{}
	for _, c := range cands {
		distinct[c.value] = true
	}
	target, hasTarget := current()

	switch {
	case len(distinct) > 1:
		// Legacy sources disagree among themselves: --overwrite cannot pick a
		// winner here either (§1.8 — the user must). Always a conflict.
		return migrationPlan{}, conflictErr(service, profile, ref, cands, hasTarget)
	case hasTarget && !overwrite && disagrees(distinct, target):
		return migrationPlan{}, conflictErr(service, profile, ref, cands, hasTarget)
	case hasTarget && !disagrees(distinct, target):
		// Already migrated (values match): no write, just clean up leftover
		// originals from an interrupted prior run. No signal.
		p := migrationPlan{}
		for _, c := range cands {
			p.cleanups = append(p.cleanups, c.deleter)
		}
		return p, nil
	default:
		// Resolvable: one distinct value (or overwrite forcing one).
		p := migrationPlan{
			write:  cands[0].value,
			signal: true,
			change: credstore.MigrationJSONEntry("oauth_token", cands[0].location,
				fmt.Sprintf("keyring:%s/%s/%s", service, profile, KeyOAuthToken)),
		}
		for _, c := range cands {
			p.cleanups = append(p.cleanups, c.deleter)
		}
		return p, nil
	}
}

// currentValue reports the existing credstore value for oauth_token.
func currentValue(s *Store) (string, bool) {
	v, err := s.cs.Get(s.profile, KeyOAuthToken)
	if err != nil || v == "" {
		return "", false
	}
	return v, true
}

func disagrees(distinct map[string]bool, target string) bool {
	for v := range distinct {
		if v != target {
			return true
		}
	}
	return false
}

// conflictErr builds the §1.8 error: names every legacy source and the
// keyring target, never a value (masked or not). Pure — no *Store.
func conflictErr(service, profile, ref string, cands []candidate, hasTarget bool) error {
	locs := make([]string, 0, len(cands)+1)
	for _, c := range cands {
		locs = append(locs, c.location)
	}
	if hasTarget {
		locs = append(locs, fmt.Sprintf("keyring:%s/%s/%s", service, profile, KeyOAuthToken))
	}
	return credstore.MigrationConflictError(config.ProductName(), "oauth_token", strings.Join(locs, ", "), ref)
}

// Test-only seams: when set, discover() skips the corresponding shell-out so
// the suite is hermetic and never touches the real login Keychain / Secret
// Service. Production never sets them — legacy discovery must run regardless
// of the destination backend (§2.3: a user who opts into keyring.backend:file
// must still have an old `security`/`secret-tool` item migrated).
const (
	legacyKeychainScanDisabledEnv   = "GRO_TEST_DISABLE_LEGACY_KEYCHAIN_SCAN"
	legacySecretToolScanDisabledEnv = "GRO_TEST_DISABLE_LEGACY_SECRETTOOL_SCAN" //nolint:gosec // G101: an env var name, not a credential
)

// discover enumerates every legacy token source that currently exists,
// independent of the destination backend (§2.3). Keychain/secret-tool reads
// are migration-only. The token.json path is the released fallback layout —
// $XDG_CONFIG_HOME/google-readonly/token.json else ~/.config/... — on every
// OS (the legacy code has no %APPDATA% branch).
func discover() []candidate {
	var out []candidate

	if runtime.GOOS == "darwin" && os.Getenv(legacyKeychainScanDisabledEnv) == "" {
		if v, ok := keychainRead(legacyKeychainService(), KeyOAuthToken); ok {
			out = append(out, candidate{
				location: fmt.Sprintf("keychain:%s/%s", legacyKeychainService(), KeyOAuthToken),
				value:    v,
				deleter:  func() error { return keychainDelete(legacyKeychainService(), KeyOAuthToken) },
			})
		}
	}
	if runtime.GOOS == "linux" && os.Getenv(legacySecretToolScanDisabledEnv) == "" {
		if v, ok := secretToolRead(legacyKeychainService(), KeyOAuthToken); ok {
			out = append(out, candidate{
				location: fmt.Sprintf("secret-tool:%s/%s", legacyKeychainService(), KeyOAuthToken),
				value:    v,
				deleter:  func() error { return secretToolDelete(legacyKeychainService(), KeyOAuthToken) },
			})
		}
	}

	// New (statedir-resolved) token.json. This is the post-MON-5371 location.
	if path, err := config.GetTokenPath(); err == nil {
		if v, ok := readLegacyTokenFile(path); ok {
			out = append(out, candidate{
				location: fmt.Sprintf("file:%s", path),
				value:    v,
				deleter:  func() error { return secureDelete(path) },
			})
		}
	}
	// Old hand-rolled token.json (pre-MON-5371): $XDG_CONFIG_HOME else
	// ~/.config/google-readonly/token.json on every OS. On Linux this is the
	// same path as the new resolver, so we dedupe to avoid emitting two
	// candidates with identical bytes (which planMigration would correctly
	// treat as equal/non-conflicting, but enumerating twice is just noise).
	if oldPath, err := config.OldHandRolledTokenPath(); err == nil {
		if newPath, nerr := config.GetTokenPath(); nerr != nil || newPath != oldPath {
			if v, ok := readLegacyTokenFile(oldPath); ok {
				out = append(out, candidate{
					location: fmt.Sprintf("file:%s", oldPath),
					value:    v,
					deleter:  func() error { return secureDelete(oldPath) },
				})
			}
		}
	}
	return out
}

// readLegacyTokenFile returns the raw token.json contents (a serialized
// oauth2.Token) if the file exists and is non-empty. Missing/empty → no
// candidate (the steady state).
func readLegacyTokenFile(path string) (string, bool) {
	data, err := os.ReadFile(path) //nolint:gosec // path from config dir
	if err != nil {
		return "", false
	}
	v := strings.TrimSpace(string(data))
	if v == "" {
		return "", false
	}
	return v, true
}

// The four legacy-keyring helpers below shell out to `security` /
// `secret-tool`. gosec G204 flags "subprocess launched with a variable"
// because `service`/`account` are parameters — but every caller passes the
// package consts `legacyKeychainService()` (config.DirName) and KeyOAuthToken.
// They are compile-time constants passed as exec argv (no shell), so there is
// no command-injection surface; gosec just can't prove constness through the
// call graph.

func keychainRead(service, account string) (string, bool) {
	out, err := exec.Command("security", "find-generic-password", //nolint:gosec // G204: args are package consts passed as argv, no shell
		"-s", service, "-a", account, "-w").Output()
	if err != nil {
		return "", false
	}
	v := strings.TrimRight(string(out), "\r\n")
	if v == "" {
		return "", false
	}
	return v, true
}

// securityErrItemNotFound is `security`'s exit status when the item is absent
// (errSecItemNotFound). Only this is treated as idempotent success — a
// denial/locked/other failure must surface so we don't silently leave a
// legacy secret behind after "migration".
const securityErrItemNotFound = 44

func keychainDelete(service, account string) error {
	err := exec.Command("security", "delete-generic-password", //nolint:gosec // G204: args are package consts passed as argv, no shell
		"-s", service, "-a", account).Run()
	if err == nil {
		return nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == securityErrItemNotFound {
		return nil // already absent — fine for idempotent cleanup
	}
	return fmt.Errorf("remove legacy keychain item %s/%s: %w", service, account, err)
}

func secretToolRead(service, account string) (string, bool) {
	out, err := exec.Command("secret-tool", "lookup", //nolint:gosec // G204: args are package consts passed as argv, no shell
		"service", service, "account", account).Output()
	if err != nil {
		return "", false
	}
	v := strings.TrimRight(string(out), "\r\n")
	if v == "" {
		return "", false
	}
	return v, true
}

func secretToolDelete(service, account string) error {
	err := exec.Command("secret-tool", "clear", //nolint:gosec // G204: args are package consts passed as argv, no shell
		"service", service, "account", account).Run()
	if err == nil {
		return nil
	}
	// secret-tool clear is a no-op (exit 0) when nothing matches; a non-zero
	// status is a real failure that must surface.
	return fmt.Errorf("remove legacy secret-tool item %s/%s: %w", service, account, err)
}

// secureDelete overwrites the legacy token file with zeros before removing
// it (defence against forensic recovery), idempotently: an already-gone file
// is success.
func secureDelete(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if f, oerr := os.OpenFile(path, os.O_WRONLY, 0); oerr == nil { //nolint:gosec // G304: path derived from the config dir, not user input
		zeros := make([]byte, info.Size())
		_, _ = f.Write(zeros)
		_ = f.Sync()
		_ = f.Close()
	}
	if rerr := os.Remove(path); rerr != nil && !os.IsNotExist(rerr) {
		return rerr
	}
	return nil
}

// migrateOAuthClientJSON relocates the legacy credentials.json (deployment
// material, §1.2) to cfg.OAuthClientPath. It retains the historical immediate
// cleanup behavior for direct callers; the Open migration path uses the
// deferred variant below so config persistence succeeds before the legacy
// source is removed.
func migrateOAuthClientJSON(cfg *config.Config, refs ...string) error {
	removeLegacy, err := migrateOAuthClientJSONDeferred(cfg, refs...)
	if err != nil {
		return err
	}
	if removeLegacy == nil {
		return nil
	}
	return removeLegacy()
}

// migrateOAuthClientJSONDeferred prepares the OAuth client migration and
// returns a cleanup that removes the legacy source. Deferring that cleanup is
// important: if the following canonical config save fails, retaining
// credentials.json lets the next process retry and re-associate the selected
// profile instead of leaving only an unreferenced client file behind.
func migrateOAuthClientJSONDeferred(cfg *config.Config, refs ...string) (func() error, error) {
	ref := ""
	if len(refs) > 0 {
		ref = refs[0]
	}
	if _, err := config.ProfileNameForRef(ref); err != nil {
		return nil, err
	}
	legacyPath, err := config.GetCredentialsPath()
	if err != nil {
		return nil, err
	}
	legacyData, lerr := os.ReadFile(legacyPath) //nolint:gosec // path from config dir
	if lerr != nil {
		return nil, nil // legacy absent → steady state
	}

	target := cfg.OAuthClientPathForRef(ref)
	if target == "" {
		// Direct unit callers may still construct a legacy Config by hand; keep
		// that seam working while loaded config always has legacy state attached
		// to the profile it belonged to by config.LoadConfig.
		target = config.ExpandPath(cfg.OAuthClientPath)
	}
	if target == "" {
		if target, err = config.DefaultOAuthClientPath(); err != nil {
			return nil, err
		}
	}
	state, _, err := cfg.ProfileOAuthForRef(ref)
	if err != nil {
		return nil, err
	}
	if state.OAuthClientPath == "" {
		state.OAuthClientPath = target
	}
	if err := cfg.SetProfileOAuth(ref, state); err != nil {
		return nil, err
	}

	legacyValid := validClientJSON(legacyData)
	targetData, terr := os.ReadFile(target) //nolint:gosec // path from config dir
	targetExists := terr == nil
	targetValid := targetExists && validClientJSON(targetData)
	var removeLegacy func() error

	switch {
	case filepath.Clean(target) == filepath.Clean(legacyPath):
		// The user explicitly pointed the legacy field at this existing file.
		// Schema migration keeps that deployment material in place.
		if !legacyValid {
			return nil, fmt.Errorf("OAuth client JSON at %s is invalid", config.ShortenPath(target))
		}
	case targetExists && targetValid:
		// A usable client JSON is already installed; the legacy copy is
		// redundant deployment material. Remove it after config persistence.
		removeLegacy = func() error {
			if rmErr := os.Remove(legacyPath); rmErr != nil && !os.IsNotExist(rmErr) {
				return fmt.Errorf("remove superseded legacy credentials.json: %w", rmErr)
			}
			fmt.Fprintf(os.Stderr, "Removed superseded legacy credentials.json (OAuth client JSON already present at %s).\n",
				config.ShortenPath(target))
			return nil
		}
	case !legacyValid && (!targetExists || !targetValid):
		// Both unusable: do not delete anything. Loud, lossless, recoverable.
		return nil, fmt.Errorf(
			"OAuth client JSON migration cannot proceed: legacy %s (sha256:%s) and target %s (%s) are both missing or invalid; install a valid OAuth client JSON at %s",
			config.ShortenPath(legacyPath), fingerprint(legacyData),
			config.ShortenPath(target), targetStateStr(targetExists, targetData),
			config.ShortenPath(target))
	default:
		// Legacy valid, target absent or invalid → install legacy → target.
		// G703: `target` is tainted by config (oauth_client_path) — but it is
		// the user's own config choosing where their own client JSON lands,
		// not attacker/network input. Same threat model as the G304 reads
		// above; the OAuth client JSON is deployment material (§1.2).
		if werr := os.WriteFile(target, legacyData, config.OutputFilePerm); werr != nil { //nolint:gosec // G703: config-derived path, user's own deployment material
			return nil, fmt.Errorf("write OAuth client JSON %s: %w", config.ShortenPath(target), werr)
		}
		removeLegacy = func() error {
			if rmErr := os.Remove(legacyPath); rmErr != nil && !os.IsNotExist(rmErr) {
				return fmt.Errorf("remove legacy credentials.json after copy: %w", rmErr)
			}
			fmt.Fprintf(os.Stderr, "Migrated OAuth client JSON: %s -> %s (deployment material, not a secret).\n",
				config.ShortenPath(legacyPath), config.ShortenPath(target))
			return nil
		}
	}

	// The path is recorded on the selected profile only (SetProfileOAuth
	// above). Setting the legacy top-level field too would let SaveConfig
	// attribute it to whichever profile the retired credential_ref named.
	cfg.OAuthClientPath = ""
	return removeLegacy, nil
}

// promoteLegacyConfigJSON rewrites a legacy config.json as config.yml and
// removes it (§2.3: "read transparently once"). Idempotent by construction:
// it acts only when config.yml is absent AND config.json is present, so once
// config.yml exists the loader never reads config.json again and a second run
// is a silent no-op. config.json is non-secret (refs/paths/ttl/scopes), so a
// plain os.Remove is sufficient. The write reloads under the config lock
// (the loader reads config.json while config.yml is absent) and applies
// only apply, the migration's own change.
func promoteLegacyConfigJSON(apply func(*config.Config) error) (bool, error) {
	ymlPath, err := config.GetConfigPath()
	if err != nil {
		return false, err
	}
	switch _, serr := os.Stat(ymlPath); {
	case serr == nil:
		return false, nil // config.yml already present — nothing to promote
	case !os.IsNotExist(serr):
		return false, serr
	}

	jsonPath, err := config.LegacyConfigJSONPath()
	if err != nil {
		return false, err
	}
	switch _, serr := os.Stat(jsonPath); {
	case os.IsNotExist(serr):
		return false, nil // no legacy config.json — fresh-install steady state
	case serr != nil:
		return false, serr
	}

	if err := config.UpdateConfig(apply); err != nil {
		return false, fmt.Errorf("promote legacy config.json to config.yml: %w", err)
	}
	if err := os.Remove(jsonPath); err != nil && !os.IsNotExist(err) {
		return false, fmt.Errorf("remove legacy config.json after promotion: %w", err)
	}
	fmt.Fprintf(os.Stderr, "Migrated %s -> %s (non-secret config).\n",
		config.ShortenPath(jsonPath), config.ShortenPath(ymlPath))
	return true, nil
}

// validClientJSON reports whether data parses as a Google OAuth client
// config. Scopes do not affect parse validity (they only populate
// Config.Scopes), so none are passed — this also keeps the migration free of
// an internal/auth import (which would create a keychain<->auth cycle).
func validClientJSON(data []byte) bool {
	_, err := google.ConfigFromJSON(data)
	return err == nil
}

func fingerprint(data []byte) string {
	if len(data) == 0 {
		return "absent"
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:12]
}

// targetStateStr renders the non-secret state of the target for the
// both-invalid error (presence + fingerprint, never contents).
func targetStateStr(exists bool, data []byte) string {
	if !exists {
		return "absent"
	}
	return "sha256:" + fingerprint(data)
}

// LegacyTokenHint explains a missing token on a profile other than
// `default` when a pre-credstore token (token.json, or the old login
// Keychain item) is still waiting to be migrated: that token only ever
// migrates into the `default` segment (see LegacySegment), so the person
// is told where it goes instead of seeing only "no token". It reads no
// secret: files are only stat-ed and the Keychain lookup reads attributes,
// never the password. "" when there is nothing to say.
func LegacyTokenHint(ref string) string {
	if legacyTarget(ref) || !legacyTokenPresent() {
		return ""
	}
	prod := config.ProductName()
	return fmt.Sprintf("a token from before profiles is still waiting to be migrated; it migrates only into the profile `default`: "+
		"run '%s profiles add default' (if needed) and '%s --profile default config test', then '%s profiles rename default <name>' to name it",
		prod, prod, prod)
}

// legacyTokenPresent reports whether a legacy token source exists, without
// reading its value.
func legacyTokenPresent() bool {
	paths := []func() (string, error){config.GetTokenPath, config.OldHandRolledTokenPath}
	for _, p := range paths {
		if path, err := p(); err == nil {
			if info, serr := os.Stat(path); serr == nil && info.Size() > 0 {
				return true
			}
		}
	}
	if runtime.GOOS == "darwin" && os.Getenv(legacyKeychainScanDisabledEnv) == "" {
		// No -w: prints the item's attributes, not its password.
		err := exec.Command("security", "find-generic-password", //nolint:gosec // G204: args are package consts passed as argv, no shell
			"-s", legacyKeychainService(), "-a", KeyOAuthToken).Run()
		return err == nil
	}
	return false
}
