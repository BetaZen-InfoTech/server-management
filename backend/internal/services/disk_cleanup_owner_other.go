//go:build !unix

package services

import "io/fs"

// Off Unix (dev builds / tests on Windows) there is no uid to inspect; the
// production target is linux, where disk_cleanup_owner_unix.go applies. These
// stand-ins let the scan logic be exercised on a dev machine: every directory
// looks like an ordinary tenant's, and every log dir like a system one.
func ownerIDs(fs.FileInfo) (uid, gid uint32, ok bool) { return 1000, 1000, true }

func systemOwned(fs.FileInfo) bool { return true }
