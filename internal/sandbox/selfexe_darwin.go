package sandbox

import "os"

// SelfExe is this binary by the path it was started from, which is all macOS
// has: an upgrade that replaced the file starts that version's supervisor or
// store rebuild. Its argument 0 where even that is not known, so the start's
// failure names it.
func SelfExe() string {
	if exe, err := os.Executable(); err == nil {
		return exe
	}
	return os.Args[0]
}
