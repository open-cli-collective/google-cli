package grw

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/open-cli-collective/google-cli/internal/config"
	"github.com/open-cli-collective/google-cli/internal/keychain"
	"github.com/open-cli-collective/google-cli/internal/profiletest"
)

func resetProfileTestState(t *testing.T) {
	t.Helper()
	config.Register(Identity())
	keychain.ClearSelection()
	keychain.SetBackendFlagOverride("", false)
	t.Cleanup(func() {
		keychain.ClearSelection()
		keychain.SetBackendFlagOverride("", false)
		rootCmd.SetArgs(nil)
	})
}

// TestRequiredProfile runs the required-profile contract against grw's real
// command tree, under grw's own keyring service. `grw --profile <name>
// --no-color mail label …` is how other tools call grw.
func TestRequiredProfile(t *testing.T) {
	resetProfileTestState(t)
	profiletest.Run(t, rootCmd, "grw", "google-readwrite", "label")
}

func TestNoRefFlagOnRealCommandTree(t *testing.T) {
	resetProfileTestState(t)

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
	resetProfileTestState(t)
	rootCmd.SetArgs([]string{"set-credential", "--ref", "google-readwrite/work"})
	if err := rootCmd.Execute(); err == nil || !strings.Contains(err.Error(), "unknown flag") {
		t.Fatalf("set-credential must reject removed --ref, got %v", err)
	}
}
