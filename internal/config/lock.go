package config

import (
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/open-cli-collective/google-cli/internal/filelock"
)

// Lock timings: how long a writer waits for another process's lock, and
// how often it tries again.
var (
	lockWait  = 10 * time.Second
	lockRetry = 25 * time.Millisecond
)

// lockFileName sits beside config.yml.
const lockFileName = ConfigFileYAML + ".lock"

// LockConfig takes the config.yml write lock: an OS advisory lock
// (internal/filelock: flock on Unix, LockFileEx on Windows) on
// config.yml.lock in the config dir. Several invocations run side by side
// (one per --profile), so every load-modify-save of config.yml holds it, or
// the later save would overwrite the other's change with a stale snapshot.
//
// The kernel releases the lock when the holder's descriptor closes or the
// process dies, so a lock is never stale and nothing takes one over. The
// lock file itself stays in place. The lock is not reentrant: never call it
// while holding it. The returned func releases the lock.
func LockConfig() (func(), error) {
	dir, err := GetConfigDir()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, lockFileName)
	unlock, err := filelock.LockWithin(path, lockWait, lockRetry)
	switch {
	case errors.Is(err, filelock.ErrBusy):
		return nil, fmt.Errorf("config.yml is locked by another %s process",
			ProductName())
	case err != nil:
		return nil, fmt.Errorf("locking config: %w", err)
	}
	return unlock, nil
}

// UpdateConfig loads config.yml, applies fn and saves the result, holding
// the write lock throughout, so concurrent invocations never lose each
// other's changes. Nothing is saved when fn fails.
func UpdateConfig(fn func(*Config) error) error {
	unlock, err := LockConfig()
	if err != nil {
		return err
	}
	defer unlock()
	cfg, err := LoadConfigForRuntime()
	if err != nil {
		return err
	}
	if err := fn(cfg); err != nil {
		return err
	}
	return SaveConfig(cfg)
}
