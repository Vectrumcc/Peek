package syncer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// ErrLocked is returned when another sync holds the lock past the timeout.
var ErrLocked = errors.New("another sync is still running")

const lockPoll = 100 * time.Millisecond

// onLockBusy, if set (tests), is called once when a run starts waiting.
var onLockBusy func()

// lock takes an exclusive flock on <dataDir>/sync.lock, waiting up to
// timeout. flock is per open file, so it also serialises runs within one
// process (CLI command vs daemon).
func lock(ctx context.Context, dataDir string, timeout time.Duration) (unlock func(), err error) {
	unlock, _, err = acquire(ctx, dataDir, timeout)
	return unlock, err
}

// acquire is lock that also reports whether it had to wait for another run.
func acquire(ctx context.Context, dataDir string, timeout time.Duration) (unlock func(), waited bool, err error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, false, err
	}
	f, err := os.OpenFile(filepath.Join(dataDir, "sync.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	deadline := time.Now().Add(timeout)
	for ; ; waited = true {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				f.Close()
			}, waited, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			f.Close()
			return nil, false, err
		}
		if !waited && onLockBusy != nil {
			onLockBusy()
		}
		if !time.Now().Before(deadline) {
			f.Close()
			return nil, true, ErrLocked
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, true, ctx.Err()
		case <-time.After(lockPoll):
		}
	}
}
