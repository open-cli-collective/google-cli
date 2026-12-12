package config

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// Lock timings: how long a writer waits for another process's lock, how
// often it retries, and how old a lock file must be before it is treated as
// left behind by a crashed process. A live holder refreshes its lock's
// modification time every lockStale/3, so only a crashed (or stopped)
// holder's lock ever ages past lockStale.
var (
	lockWait  = 10 * time.Second
	lockRetry = 25 * time.Millisecond
	lockStale = 30 * time.Second
)

// lockFileName sits beside config.yml.
const lockFileName = ConfigFileYAML + ".lock"

// LockConfig takes the config.yml write lock: an exclusively created lock
// file in the config dir holding this holder's unique token (PID plus 16
// random bytes). Several invocations run side by side (one per --profile),
// so every load-modify-save of config.yml holds it, or the later save would
// overwrite the other's change with a stale snapshot.
//
// While held, the lock file's modification time is refreshed every
// lockStale/3. A lock file older than lockStale therefore belongs to a
// crashed writer; it is taken over one waiter at a time (see takeOverStale)
// before retrying the exclusive create. The returned
// func stops the refresh and removes the lock file only if it still holds
// this holder's token. The lock is not reentrant: never call it while
// holding it.
func LockConfig() (func(), error) {
	dir, err := GetConfigDir()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, lockFileName)
	token, err := lockToken()
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(lockWait)
	for {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, TokenPerm) //nolint:gosec // path from the config dir
		if err == nil {
			_, werr := f.Write(token)
			cerr := f.Close()
			if werr != nil || cerr != nil {
				_ = os.Remove(path)
				return nil, fmt.Errorf("locking config: %w", errors.Join(werr, cerr))
			}
			return holdLock(path, token), nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("locking config: %w", err)
		}
		if takeOverStale(path, token) {
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("config.yml is locked by another %s process; if none is running, remove %s",
				ProductName(), ShortenPath(path))
		}
		time.Sleep(lockRetry)
	}
}

func lockToken() ([]byte, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return nil, fmt.Errorf("locking config: %w", err)
	}
	return []byte(strconv.Itoa(os.Getpid()) + " " + hex.EncodeToString(b) + "\n"), nil
}

// holdLock starts the refresh of a lock this holder created and returns its
// release.
func holdLock(path string, token []byte) func() {
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(lockStale / 3)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				if ownsLock(path, token) {
					now := time.Now()
					_ = os.Chtimes(path, now, now)
				}
			}
		}
	}()
	return func() {
		close(stop)
		<-done
		if ownsLock(path, token) {
			_ = os.Remove(path)
		}
	}
}

func ownsLock(path string, token []byte) bool {
	data, err := os.ReadFile(path) //nolint:gosec // path from the config dir
	return err == nil && bytes.Equal(data, token)
}

// takeOverStale removes a lock file older than lockStale and reports whether
// the caller should retry at once. Waiters take over one at a time: each
// first creates a takeover guard file exclusively (config.yml.lock.takeover,
// held for microseconds) and re-checks the lock under it, so two waiters
// that both saw the same stale lock cannot both remove it, or remove the
// fresh lock the first one then created. Under the guard the stale file is
// never removed by path: it is renamed to a name unique to this waiter and
// removed only if what was moved is the stale content seen; anything else
// (its stalled holder released it and another writer locked meanwhile) is
// put back. A guard older than lockStale was left by a waiter that crashed
// mid-takeover and is removed.
func takeOverStale(path string, token []byte) bool {
	if stale, gone := lockStaleNow(path); gone || !stale {
		return gone
	}
	guard := path + ".takeover"
	g, err := os.OpenFile(guard, os.O_WRONLY|os.O_CREATE|os.O_EXCL, TokenPerm) //nolint:gosec // path from the config dir
	if err != nil {
		if info, serr := os.Stat(guard); serr == nil && time.Since(info.ModTime()) > lockStale {
			_ = os.Remove(guard)
		}
		return false
	}
	_ = g.Close()
	defer func() { _ = os.Remove(guard) }()

	if stale, gone := lockStaleNow(path); gone || !stale {
		return gone
	}
	seen, err := os.ReadFile(path) //nolint:gosec // path from the config dir
	if err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	moved := path + ".stale." + hex.EncodeToString(token[len(token)-9:len(token)-1])
	if err := os.Rename(path, moved); err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	got, err := os.ReadFile(moved) //nolint:gosec // path from the config dir
	if err == nil && bytes.Equal(got, seen) {
		_ = os.Remove(moved)
		return true
	}
	// os.Link creates exclusively: it restores the lock unless yet another
	// writer has locked by now.
	_ = os.Link(moved, path)
	_ = os.Remove(moved)
	return false
}

// lockStaleNow reports whether the lock file is older than lockStale, and
// whether it is gone.
func lockStaleNow(path string) (stale, gone bool) {
	info, err := os.Stat(path)
	if err != nil {
		return false, errors.Is(err, os.ErrNotExist)
	}
	return time.Since(info.ModTime()) > lockStale, false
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
