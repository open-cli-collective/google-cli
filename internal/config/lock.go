package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// Lock timings: how long a writer waits for another process's lock, how
// often it retries, and how old a lock file must be before it is treated as
// left behind by a crashed process.
var (
	lockWait  = 10 * time.Second
	lockRetry = 25 * time.Millisecond
	lockStale = 30 * time.Second
)

// lockFileName sits beside config.yml.
const lockFileName = ConfigFileYAML + ".lock"

// LockConfig takes the config.yml write lock: an exclusively created lock
// file in the config dir. Several invocations run side by side (one per
// --profile), so every load-modify-save of config.yml holds it, or the later
// save would overwrite the other's change with a stale snapshot. A lock file
// older than lockStale is a crashed writer's and is taken over. The returned
// func releases the lock.
func LockConfig() (func(), error) {
	dir, err := GetConfigDir()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, lockFileName)
	deadline := time.Now().Add(lockWait)
	for {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, TokenPerm) //nolint:gosec // path from the config dir
		if err == nil {
			_, _ = f.WriteString(strconv.Itoa(os.Getpid()) + "\n")
			_ = f.Close()
			return func() { _ = os.Remove(path) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("locking config: %w", err)
		}
		if info, serr := os.Stat(path); serr == nil && time.Since(info.ModTime()) > lockStale {
			_ = os.Remove(path)
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("config.yml is locked by another %s process; if none is running, remove %s",
				ProductName(), ShortenPath(path))
		}
		time.Sleep(lockRetry)
	}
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
