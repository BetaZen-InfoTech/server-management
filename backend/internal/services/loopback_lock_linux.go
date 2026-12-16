//go:build linux

package services

import (
	"os"
	"syscall"
)

// lockLoopbackFile takes an exclusive lock on path without waiting. The panel
// and the bzpanel command are two processes that both rewrite /etc/hosts; the
// lock keeps them from doing it at the same time. Where the lock file cannot
// be opened at all, the caller goes on without it.
func lockLoopbackFile(path string) (unlock func(), ok bool) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return func() {}, true
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, false
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, true
}

// openNoFollow opens a file for reading without following a link in the last
// path element and without blocking on a FIFO.
func openNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}
