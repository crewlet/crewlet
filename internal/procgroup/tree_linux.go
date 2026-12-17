package procgroup

// Under is every living process that descends from pid, pid itself left out:
// its children, theirs, and every orphan of those the kernel gave back to pid
// because it is a child subreaper. A process that left pid's group or session
// is still listed; an orphan that went to init is not.
func Under(pid int) ([]Running, error) { return procfs.under(pid) }

// WithEnv is every living process of this user that was started with entry, a
// whole NAME=value, in its environment, and everything that descends from one.
//
// THE ENVIRONMENT IT WAS STARTED WITH, as the kernel keeps it: a process that
// cleared it for its children, or wrote over its own, is not found by it.
func WithEnv(entry string) ([]Running, error) { return procfs.withEnv(entry) }
