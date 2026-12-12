// Package filelock is an exclusive advisory lock on a file across
// processes: flock(LOCK_EX) on Unix, LockFileEx(LOCKFILE_EXCLUSIVE_LOCK) on
// Windows. The kernel releases it when the holder's descriptor closes or
// the holder exits, so a lock is never stale: a crashed process never
// leaves the file locked and nothing ever takes a lock over. The approach is
// slack-chat-api's internal/filelock; both are to move into cli-common.
package filelock

import (
	"errors"
	"time"
)

// ErrBusy is TryLock's and LockWithin's answer when another holder has the
// lock.
var ErrBusy = errors.New("held by another process")

// LockWithin takes the lock, trying again every pollEvery and giving up
// with ErrBusy once wait has passed with another holder still on it.
func LockWithin(path string, wait, pollEvery time.Duration) (unlock func(), err error) {
	deadline := time.Now().Add(wait)
	for {
		unlock, err := TryLock(path)
		if !errors.Is(err, ErrBusy) || !time.Now().Before(deadline) {
			return unlock, err
		}
		time.Sleep(min(pollEvery, time.Until(deadline)))
	}
}
