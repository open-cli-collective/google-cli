package gro

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/open-cli-collective/cli-common/profile"

	"github.com/open-cli-collective/google-cli/internal/profiletest"
)

// TestRequiredProfile runs the required-profile contract against gro's real
// command tree. `gro --profile <name> --no-color mail search|read|labels …`
// is how other tools call gro.
func TestRequiredProfile(t *testing.T) {
	resetState(t)
	profiletest.Run(t, rootCmd, "gro", "google-readonly", "search")
}

// TestSelectProfile_ShadowingSubcommand proves the exported SelectProfile
// lets a subcommand with its own PersistentPreRunE (cobra does not chain
// them) still enforce --profile.
func TestSelectProfile_ShadowingSubcommand(t *testing.T) {
	resetState(t)
	called := false
	shadow := &cobra.Command{
		Use: "shadow-profile",
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			return SelectProfile(cmd)
		},
	}
	leaf := &cobra.Command{Use: "leaf", RunE: func(*cobra.Command, []string) error { called = true; return nil }}
	shadow.AddCommand(leaf)
	rootCmd.AddCommand(shadow)
	defer removeChild(t, shadow)

	rootCmd.SetArgs([]string{"shadow-profile", "leaf"})
	err := rootCmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "--profile") {
		t.Fatalf("Execute through shadowing PreRunE = %v, want the --profile guard", err)
	}
	if called {
		t.Fatal("the leaf ran without --profile")
	}
}

func TestProfile_InheritsPersistentOnRealCommandTree(t *testing.T) {
	canonical := rootCmd.PersistentFlags().Lookup(profile.FlagName)
	if canonical == nil {
		t.Fatalf("root persistent flag --%s not registered", profile.FlagName)
	}

	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		children := cmd.Commands()
		if len(children) == 0 {
			if got := cmd.Flag(profile.FlagName); got != canonical {
				t.Errorf("%q: --%s = %p, want canonical %p", cmd.CommandPath(), profile.FlagName, got, canonical)
			}
			return
		}
		for _, child := range children {
			walk(child)
		}
	}
	walk(rootCmd)
}

func TestNoRefFlagOnRealCommandTree(t *testing.T) {
	resetState(t)

	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		if f := cmd.Flag("ref"); f != nil {
			t.Errorf("%q exposes removed --ref flag (%s)", cmd.CommandPath(), f.Usage)
		}
		for _, child := range cmd.Commands() {
			walk(child)
		}
	}
	walk(rootCmd)
}

func TestRefFlagIsRejectedBySetCredential(t *testing.T) {
	resetState(t)
	rootCmd.SetArgs([]string{"set-credential", "--ref", "google-readonly/work"})
	if err := rootCmd.Execute(); err == nil || !strings.Contains(err.Error(), "unknown flag") {
		t.Fatalf("set-credential must reject removed --ref, got %v", err)
	}
}
