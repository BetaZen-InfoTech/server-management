//go:build !linux

package services

import "os"

// lockLoopbackFile is the file lock between the panel and the bzpanel command.
// Both only run on Linux; elsewhere (development machines, tests) there is
// nothing to lock.
func lockLoopbackFile(string) (unlock func(), ok bool) { return func() {}, true }

// openNoFollow opens a file for reading. The no-link, no-blocking flags only
// exist (and only matter) on the Linux server.
func openNoFollow(path string) (*os.File, error) { return os.Open(path) }
