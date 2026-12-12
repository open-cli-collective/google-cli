// Package rootutil holds the root-command scaffolding shared by every CLI built
// on this library: the standard global flags (--verbose, --no-color,
// --backend, --profile), the PersistentPreRunE wiring that guards --profile
// and records the backend/profile selection for the next keychain.Open call, and the
// migration-notice flush that must wrap execution. Each CLI's root package
// supplies its own Use/Short/Long and command set and calls these helpers, so
// the plumbing lives in exactly one place. --profile is required on every
// command that touches an account; there is no default profile.
package rootutil

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
	"github.com/spf13/cobra"

	cccredstore "github.com/open-cli-collective/cli-common/credstore"
	"github.com/open-cli-collective/cli-common/profile"
	"github.com/open-cli-collective/cli-common/profile/profilecmd"

	profilescmd "github.com/open-cli-collective/google-cli/internal/cmd/profiles"
	"github.com/open-cli-collective/google-cli/internal/config"
	"github.com/open-cli-collective/google-cli/internal/keychain"
	"github.com/open-cli-collective/google-cli/internal/log"
	"github.com/open-cli-collective/google-cli/internal/migrationsink"
)

// AddGlobalFlags registers the standard persistent flags on cmd, binding
// verbose and noColor to the given pointers. --profile is not among them:
// AttachProfiles registers it with the `profiles` command, after these.
func AddGlobalFlags(cmd *cobra.Command, verbose, noColor *bool) {
	cmd.PersistentFlags().BoolVarP(verbose, "verbose", "v", false, "Enable verbose output for debugging")
	cmd.PersistentFlags().BoolVar(noColor, "no-color", false, "Disable colored output")
	cmd.PersistentFlags().String(cccredstore.BackendFlagName, "", cccredstore.BackendFlagUsage())
}

// AttachProfiles registers the persistent --profile flag and the `profiles
// list|add|rename|remove` command (cli-common profilecmd) on root. Call it
// after AddGlobalFlags.
func AttachProfiles(root *cobra.Command, bin string) *cobra.Command {
	// Registered here first (Attach keeps an existing --profile) so the help
	// reads `--profile string`: pflag would take the backquoted command in
	// cli-common's usage text as the flag's value name.
	root.PersistentFlags().String(profile.FlagName, "",
		"Profile (one account) this command acts on. Required by every command that "+
			"touches an account or its credentials; there is no default. "+
			"'"+bin+" profiles list' names them.")
	return profilecmd.Attach(root, bin, profilescmd.Host{})
}

// ApplyGlobalFlags runs the shared PersistentPreRunE logic. First the
// --profile guard: a command that touches an account fails here (exit 2)
// without --profile, with an unknown profile, or with the retired
// <SERVICE>_CREDENTIAL_REF set, before any keyring or network work. Then
// verbosity, color and backend wiring, and the selected profile is recorded
// for every later keychain.Open. Each root calls it from its own
// PersistentPreRunE.
func ApplyGlobalFlags(cmd *cobra.Command, verbose, noColor bool) error {
	if err := SelectProfile(cmd); err != nil {
		return err
	}
	log.Verbose = verbose
	if noColor {
		lipgloss.DefaultRenderer().SetColorProfile(termenv.Ascii)
	}
	return WireBackendSelection(cmd)
}

// SelectProfile is the --profile guard (profilecmd.Check) plus recording the
// accepted profile, as <service>/<credential segment>, for the next
// keychain.Open* call. An exempt command (help, version, completion,
// profiles, or one marked profilecmd.NoProfile) selects nothing. Exported
// because cobra does NOT chain PersistentPreRunE, so a subcommand that
// defines its own must call it explicitly.
func SelectProfile(cmd *cobra.Command) error {
	keychain.ClearSelection()
	bin := config.ProductName()
	name, err := profilecmd.Check(cmd, profilecmd.Options{
		Bin:        bin,
		Configured: config.ConfiguredProfileNames,
		RetiredEnv: []string{keychain.CredentialRefEnvVar()},
	})
	if err != nil {
		// The error says what to pass; the command's usage dump would bury
		// it, and ExecuteContext prints the error once.
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
		return err
	}
	if name == "" {
		return nil
	}
	cfg, err := config.LoadConfigForRuntime()
	if err != nil {
		return err
	}
	segment, err := cfg.ProfileSet().Segment(name, bin)
	if err != nil {
		return err
	}
	return keychain.Select(name, segment)
}

// ExitCode maps an error from the command tree to the process exit status:
// the error's own ExitCode when it has one (2 for a missing, unknown or
// refused --profile), else 1.
func ExitCode(err error) int {
	var coded interface{ ExitCode() int }
	if errors.As(err, &coded) {
		return coded.ExitCode()
	}
	return 1
}

// WireBackendSelection validates the user-supplied --backend flag and records
// it for the next keychain.Open* call. Cobra-layer only — it does NOT load
// config; openWith binds the flag pair against cfg.Keyring.Backend at the
// single credstore.Open call site. Exported because cobra does NOT chain
// PersistentPreRunE, so a subcommand that defines its own must call it
// explicitly. Reads via cmd.Flag() so persistent-flag inheritance works from
// any subcommand path.
func WireBackendSelection(cmd *cobra.Command) error {
	var value string
	var changed bool
	if bf := cmd.Flag(cccredstore.BackendFlagName); bf != nil {
		value = bf.Value.String()
		changed = bf.Changed
	}
	if err := cccredstore.BindBackendFlag(&cccredstore.Options{}, value, changed, ""); err != nil {
		return fmt.Errorf("--%s: %w", cccredstore.BackendFlagName, err)
	}
	keychain.SetBackendFlagOverride(value, changed)
	return nil
}

// RunWithMigrationNotice executes rootCmd with the deferred §1.8
// migration-notice flush. The defer fires on success AND error, before any
// os.Exit, so a one-time migration signal is never lost. A --json command
// consumes the record via output.JSON, making this a no-op for it; everything
// else gets the human stderr line.
func RunWithMigrationNotice(ctx context.Context, rootCmd *cobra.Command) error {
	defer migrationsink.FlushMigrationNotice(os.Stderr)
	return rootCmd.ExecuteContext(ctx)
}
