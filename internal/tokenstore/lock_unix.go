//go:build unix

package tokenstore

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
	"time"
)

const (
	initialLockWait = 5 * time.Millisecond
	maxLockWait     = 50 * time.Millisecond
)

// lockFile holds an exclusive inter-process flock on a regular 0600 file.
// Acquiring uses non-blocking flock with context-aware backoff so cancelling
// ctx never leaks a blocked goroutine or file descriptor. After acquiring the
// lock, it verifies path still refers to the same regular inode so concurrent
// unlinks or replacements cannot split the lock.
func acquireLock(ctx context.Context, path string) (func() error, error) {
	wait := initialLockWait
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, fileMode)
		if err != nil {
			if errors.Is(err, syscall.ELOOP) {
				return nil, fmt.Errorf("%w: lock file is a symlink", ErrUnsafeFile)
			}
			return nil, fmt.Errorf("tokenstore: open lock file: %w", err)
		}
		f := os.NewFile(uintptr(fd), path)

		info, err := f.Stat()
		if err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("tokenstore: stat lock file: %w", err)
		}
		if err := checkRegularFileMode(info, "lock file"); err != nil {
			_ = f.Close()
			return nil, err
		}
		if info.Mode().Perm() != fileMode {
			if err := f.Chmod(fileMode); err != nil {
				_ = f.Close()
				return nil, fmt.Errorf("tokenstore: set lock file permissions: %w", err)
			}
		}

		for {
			err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
			if err == nil {
				break
			}
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
				_ = f.Close()
				return nil, fmt.Errorf("tokenstore: acquire lock: %w", err)
			}

			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				_ = f.Close()
				return nil, ctx.Err()
			case <-timer.C:
			}
			if wait < maxLockWait {
				wait = min(wait*2, maxLockWait)
			}
		}

		curInfo, err := os.Lstat(path)
		if err != nil {
			_ = f.Close()
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("tokenstore: stat lock file: %w", err)
		}
		if err := checkRegularFileMode(curInfo, "lock file"); err != nil {
			_ = f.Close()
			return nil, err
		}
		if !os.SameFile(info, curInfo) {
			_ = f.Close()
			continue
		}

		return func() error {
			unlockErr := syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			closeErr := f.Close()
			return errors.Join(unlockErr, closeErr)
		}, nil
	}
}
