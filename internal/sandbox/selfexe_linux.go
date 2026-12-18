package sandbox

// selfExe is this very binary, whatever its path holds now: an upgrade that
// replaced the file under a running engine starts no other version's
// supervisor, and one that removed it still starts this one.
func selfExe() string { return "/proc/self/exe" }
