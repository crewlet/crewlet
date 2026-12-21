package sandbox

// SelfExe is this very binary, whatever its path holds now: an upgrade that
// replaced the file under a running engine starts no other version's
// supervisor or store rebuild (internal/sandbox/executor), and one that
// removed it still starts this one.
func SelfExe() string { return "/proc/self/exe" }
