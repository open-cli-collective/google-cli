package config

import (
	"os"
	"testing"
)

// TestMain registers the canonical test identity before any test runs, so
// DirName and the scope set resolve the way the ported
// google-readonly tests expect. Production CLIs call Register from main; the
// library itself has no built-in identity.
func TestMain(m *testing.M) {
	RegisterForTest()
	if os.Getenv("GRO_TEST_LOCK_HOLDER") == "1" {
		holdLockAndHang()
	}
	os.Exit(m.Run())
}
