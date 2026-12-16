package refresh

import (
	"os"
	"testing"

	"github.com/open-cli-collective/cli-common/statedirtest"

	"github.com/open-cli-collective/google-cli/internal/config"
	"github.com/open-cli-collective/google-cli/internal/keychain"
)

func TestMain(m *testing.M) {
	config.RegisterForTest()
	os.Exit(m.Run())
}

// hermeticProfile isolates the state dirs under a per-test temp root and
// names the profile `default`, as --profile default does: the cache is per
// profile and there is no default profile to fall back to.
func hermeticProfile(t *testing.T) {
	t.Helper()
	statedirtest.Hermetic(t)
	if err := keychain.Select("default", "default"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(keychain.ClearSelection)
}
