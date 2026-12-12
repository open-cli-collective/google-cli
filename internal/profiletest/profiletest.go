// Package profiletest is the required-profile contract both binaries are
// tested against through their real command trees: every command that
// touches an account needs --profile (exit 2 otherwise, listing the
// configured names), the retired <SERVICE>_CREDENTIAL_REF is refused by name,
// profile-free commands run without one, and `profiles add|list|rename|remove`
// keep each profile's credential segment its own. It runs hermetically
// (credtest: temp state dirs, the encrypted-file keyring backend), never
// against the real keychain.
package profiletest

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/oauth2"

	"github.com/open-cli-collective/cli-common/profile"

	"github.com/open-cli-collective/google-cli/internal/config"
	"github.com/open-cli-collective/google-cli/internal/credtest"
	"github.com/open-cli-collective/google-cli/internal/keychain"
	"github.com/open-cli-collective/google-cli/internal/rootutil"
)

// Run exercises root (a binary's real root command) as bin, whose keyring
// service is service. mailLeaf is a mail command other tools call as
// `<bin> --profile <name> --no-color mail <leaf> …` (e.g. "search").
func Run(t *testing.T, root *cobra.Command, bin, service, mailLeaf string) {
	t.Helper()
	envVar := strings.ToUpper(strings.ReplaceAll(service, "-", "_")) + "_CREDENTIAL_REF"

	// A probe that records the profile selected for it, as a real account
	// command would see it.
	var probed *keychain.Selection
	probe := &cobra.Command{
		Use: "probe-required-profile",
		RunE: func(*cobra.Command, []string) error {
			sel, ok := keychain.Selected()
			if !ok {
				return errors.New("probe ran with no profile selected")
			}
			probed = &sel
			return nil
		},
	}
	root.AddCommand(probe)
	t.Cleanup(func() { root.RemoveCommand(probe) })

	setup := func(t *testing.T) {
		t.Helper()
		credtest.Setup(t)
		t.Setenv(envVar, "")
		probed = nil
		keychain.ClearSelection()
		t.Cleanup(keychain.ClearSelection)
		// `default` is an ordinary profile: it must be named like any other.
		cfg := &config.Config{Profiles: map[string]config.ProfileConfig{
			"default": {}, "home": {}, "work": {},
		}}
		if err := config.SaveConfig(cfg); err != nil {
			t.Fatal(err)
		}
	}
	exec := func(t *testing.T, args ...string) (string, error) {
		t.Helper()
		resetFlags(root)
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetIn(strings.NewReader(""))
		root.SetArgs(args)
		t.Cleanup(func() {
			root.SetArgs(nil)
			root.SetOut(nil)
			root.SetErr(nil)
			root.SetIn(nil)
		})
		err := root.Execute()
		return out.String(), err
	}
	wantUsage := func(t *testing.T, err error, contains ...string) {
		t.Helper()
		if err == nil {
			t.Fatal("want a usage error (exit 2), got success")
		}
		if code := rootutil.ExitCode(err); code != 2 {
			t.Errorf("exit code = %d, want 2 (err: %v)", code, err)
		}
		if !errors.Is(err, profile.ErrProfile) {
			t.Errorf("err = %v, want a profile usage error", err)
		}
		for _, c := range contains {
			if !strings.Contains(err.Error(), c) {
				t.Errorf("error %q does not contain %q", err, c)
			}
		}
	}

	t.Run("account commands without --profile exit 2 listing names", func(t *testing.T) {
		for _, args := range [][]string{
			{"probe-required-profile"},
			{"me"},
			{"mail", mailLeaf, "x"},
			{"--no-color", "mail", mailLeaf, "x"},
			{"config", "show"},
			{"config", "test"},
			{"init", "--no-browser"},
			{"set-credential", "--key", "oauth_token", "--stdin"},
			{"refresh", "--status"},
		} {
			setup(t)
			_, err := exec(t, args...)
			wantUsage(t, err, "needs --profile", "there is no default profile",
				"profiles: default, home, work", bin+" --profile default")
			if probed != nil {
				t.Errorf("%v: the command ran", args)
			}
			if _, ok := keychain.Selected(); ok {
				t.Errorf("%v: a profile was selected", args)
			}
		}
	})

	t.Run("no profiles configured names the add command", func(t *testing.T) {
		setup(t)
		if err := config.SaveConfig(&config.Config{}); err != nil {
			t.Fatal(err)
		}
		_, err := exec(t, "probe-required-profile")
		wantUsage(t, err, "no profile is configured", bin+" profiles add")
	})

	t.Run("an unknown profile exits 2 listing names", func(t *testing.T) {
		setup(t)
		_, err := exec(t, "--profile", "nope", "probe-required-profile")
		wantUsage(t, err, `no profile "nope"`, "default, home, work")
		_, err = exec(t, "--profile", "bad.name", "probe-required-profile")
		wantUsage(t, err, "not a profile name")
	})

	t.Run("--profile selects <service>/<segment>", func(t *testing.T) {
		setup(t)
		if _, err := exec(t, "--profile", "home", "probe-required-profile"); err != nil {
			t.Fatal(err)
		}
		if probed == nil || probed.Name != "home" || probed.Ref != service+"/home" {
			t.Fatalf("selection = %+v, want home -> %s/home", probed, service)
		}
		// The profile literally named `default` is ordinary and works when named.
		if _, err := exec(t, "--profile", "default", "probe-required-profile"); err != nil {
			t.Fatal(err)
		}
		if probed.Ref != service+"/default" {
			t.Fatalf("selection = %+v, want %s/default", probed, service)
		}
	})

	t.Run("callers' mail form reaches the named profile", func(t *testing.T) {
		setup(t)
		// No OAuth client is configured for the profile, so the command stops
		// at the auth layer, before any network call, naming the ref it
		// resolved: proof the flags parse and the selection reached it.
		_, err := exec(t, "--profile", "work", "--no-color", "mail", mailLeaf, "x")
		if err == nil || !strings.Contains(err.Error(), "credential "+service+"/work") {
			t.Fatalf("err = %v, want it to name credential %s/work", err, service)
		}
		if rootutil.ExitCode(err) != 1 {
			t.Errorf("exit = %d, want 1 (past the guard)", rootutil.ExitCode(err))
		}
	})

	t.Run("the retired env var is refused by name, its value unread", func(t *testing.T) {
		setup(t)
		t.Setenv(envVar, service+"/home")
		_, err := exec(t, "probe-required-profile")
		wantUsage(t, err, envVar+" is no longer read", "--profile")
		if strings.Contains(err.Error(), service+"/home") {
			t.Errorf("error %q echoes the variable's value", err)
		}
		if probed != nil {
			t.Error("the command ran")
		}
		// With --profile the variable is ignored, not obeyed.
		if _, err := exec(t, "--profile", "work", "probe-required-profile"); err != nil {
			t.Fatal(err)
		}
		if probed == nil || probed.Ref != service+"/work" {
			t.Fatalf("selection = %+v, want %s/work", probed, service)
		}
	})

	t.Run("profile-free commands run without --profile", func(t *testing.T) {
		setup(t)
		t.Setenv(envVar, service+"/home") // not consulted by exempt commands
		for _, args := range [][]string{
			{},
			{"--help"},
			{"--version"},
			{"help"},
			{"help", "mail"},
			{"mail", "--help"},
			{"completion", "bash"},
			{"profiles"},
			{"profiles", "list"},
			{"profiles", "list", "--json"},
		} {
			if _, err := exec(t, args...); err != nil {
				t.Errorf("%v: %v", args, err)
			}
		}
	})

	t.Run("profiles add, list, rename, remove", func(t *testing.T) {
		setup(t)
		// home has a token under its own segment.
		seedToken(t, service+"/home")

		if _, err := exec(t, "profiles", "add", "spare"); err != nil {
			t.Fatal(err)
		}
		out, err := exec(t, "profiles", "list", "--json")
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Schema   string `json:"schema"`
			Profiles []struct {
				Name string `json:"name"`
			} `json:"profiles"`
		}
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("profiles list --json: %v\n%s", err, out)
		}
		var names []string
		for _, p := range doc.Profiles {
			names = append(names, p.Name)
		}
		if doc.Schema != "profile-list/v1" || strings.Join(names, ",") != "default,home,spare,work" {
			t.Fatalf("list = %s %v", doc.Schema, names)
		}
		_, err = exec(t, "profiles", "add", "home")
		wantUsage(t, err, "exists already")

		// A rename keeps the credential segment: the token is reached under
		// its old keyring name, so no new grant is asked.
		if _, err := exec(t, "profiles", "rename", "home", "personal"); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.LoadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if got := cfg.Profiles["personal"].CredentialProfile; got != "home" {
			t.Fatalf("personal.credential_profile = %q, want home", got)
		}
		if _, err := exec(t, "--profile", "personal", "probe-required-profile"); err != nil {
			t.Fatal(err)
		}
		if probed == nil || probed.Name != "personal" || probed.Ref != service+"/home" {
			t.Fatalf("selection = %+v, want personal -> %s/home", probed, service)
		}
		if !hasToken(t, service+"/home") {
			t.Fatal("the renamed profile's token is gone")
		}
		// No new profile may take the segment the renamed one still uses.
		_, err = exec(t, "profiles", "add", "home")
		wantUsage(t, err, "keeps its credentials under")
		_, err = exec(t, "--profile", "home", "probe-required-profile")
		wantUsage(t, err, `no profile "home"`)

		// remove asks first; without a terminal it refuses (exit 2).
		_, err = exec(t, "profiles", "remove", "personal")
		if err == nil {
			t.Fatal("remove without --force or a confirmation succeeded")
		}
		// --force deletes the token under the credential segment, then the
		// entry.
		if _, err := exec(t, "profiles", "remove", "personal", "--force"); err != nil {
			t.Fatal(err)
		}
		if hasToken(t, service+"/home") {
			t.Fatal("remove left the token under the credential segment")
		}
		// A profile with no stored token removes cleanly (absent = deleted).
		if _, err := exec(t, "profiles", "remove", "spare", "--force"); err != nil {
			t.Fatal(err)
		}
		_, err = exec(t, "profiles", "remove", "spare", "--force")
		wantUsage(t, err, `no profile "spare"`)
		cfg, err = config.LoadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(cfg.ProfileNames(), ","); got != "default,work" {
			t.Fatalf("profiles after removes = %s, want default,work", got)
		}
	})

	t.Run("profiles use is gone", func(t *testing.T) {
		setup(t)
		_, err := exec(t, "profiles", "use", "work")
		if err == nil {
			t.Fatal("`profiles use` still runs; nothing is current any more")
		}
		if code := rootutil.ExitCode(err); code != 2 {
			t.Errorf("profiles use: exit %d, want 2 (err: %v)", code, err)
		}
		if _, ok := keychain.Selected(); ok {
			t.Error("profiles use selected a profile")
		}
	})
}

func seedToken(t *testing.T, ref string) {
	t.Helper()
	st, err := keychain.OpenRef(ref)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.SetToken(&oauth2.Token{AccessToken: "test-access", RefreshToken: "test-refresh"}); err != nil {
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

// resetFlags returns every flag in the tree to its default, since the root
// command is package-level and keeps parsed values between Execute calls.
func resetFlags(cmd *cobra.Command) {
	reset := func(f *pflag.Flag) {
		if sv, ok := f.Value.(pflag.SliceValue); ok {
			_ = sv.Replace(nil)
		} else {
			_ = f.Value.Set(f.DefValue)
		}
		f.Changed = false
	}
	cmd.Flags().VisitAll(reset)
	cmd.PersistentFlags().VisitAll(reset)
	for _, c := range cmd.Commands() {
		resetFlags(c)
	}
}
