//go:build unix

package services

import (
	"io/fs"
	"syscall"
)

// ownerIDs returns the uid/gid that own a file or directory.
func ownerIDs(info fs.FileInfo) (uid, gid uint32, ok bool) {
	st, isStat := info.Sys().(*syscall.Stat_t)
	if !isStat {
		return 0, 0, false
	}
	return st.Uid, st.Gid, true
}

// systemOwned reports whether a file/dir belongs to a system account
// (uid < 1000). Tenant accounts are created with uid >= 1000.
func systemOwned(info fs.FileInfo) bool {
	uid, _, ok := ownerIDs(info)
	return ok && uid < 1000
}
