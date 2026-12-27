//go:build !linux

package settingsfile

// mountedAlone reports whether something is mounted right at path: only Linux mounts a file.
func mountedAlone(string) bool { return false }
