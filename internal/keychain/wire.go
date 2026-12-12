package keychain

import (
	"fmt"
	"sync"

	"github.com/open-cli-collective/cli-common/credstore"

	"github.com/open-cli-collective/google-cli/internal/config"
)

var (
	backendMu         sync.RWMutex
	backendFlagValue  string
	backendFlagWasSet bool
)

// SetBackendFlagOverride records the user-supplied --backend flag for
// the next openWith call. Called by root.WireBackendSelection at
// PersistentPreRunE time. flagSet matches cobra's pflag.Flag.Changed —
// true when the user passed --backend on the command line, regardless
// of whether the value is empty.
func SetBackendFlagOverride(value string, flagSet bool) {
	backendMu.Lock()
	defer backendMu.Unlock()
	backendFlagValue = value
	backendFlagWasSet = flagSet
}

// GetBackendFlagOverride returns the current override. Two return
// values preserve the flag-set vs unset distinction
// credstore.BindBackendFlag depends on.
func GetBackendFlagOverride() (value string, flagSet bool) {
	backendMu.RLock()
	defer backendMu.RUnlock()
	return backendFlagValue, backendFlagWasSet
}

var (
	selectionMu sync.RWMutex
	selection   Selection
	selected    bool
)

// Selection is the profile a command acts on, as the --profile guard
// resolved it: the configured name and the credential ref its token lives
// under (<service>/<credential segment>; the segment differs from the name
// after a rename).
type Selection struct {
	Name string
	Ref  string
}

// Select records the profile the running command acts on, for every later
// keychain.Open* call. Called by the root's PersistentPreRunE once
// profilecmd.Check has accepted --profile. A persistent flag can't be
// threaded through the parameterless keychain.Open() the commands call, so it
// is recorded here and read back at the single resolution site (open).
func Select(name, segment string) error {
	ref, err := credstore.FormatRef(config.ServiceName(), segment)
	if err != nil {
		return fmt.Errorf("profile %q: %w", name, err)
	}
	selectionMu.Lock()
	defer selectionMu.Unlock()
	selection = Selection{Name: name, Ref: ref}
	selected = true
	return nil
}

// ClearSelection forgets the selected profile (an exempt command, or a test
// resetting state).
func ClearSelection() {
	selectionMu.Lock()
	defer selectionMu.Unlock()
	selection = Selection{}
	selected = false
}

// Selected returns the selected profile, and false when none was selected.
func Selected() (Selection, bool) {
	selectionMu.RLock()
	defer selectionMu.RUnlock()
	return selection, selected
}
