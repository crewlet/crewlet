package procgroup

// Under is every living process that descends from root, root itself left
// out: its children, theirs, and every orphan of those the kernel gave back to
// root because it is a child subreaper. A process that left root's group or
// session is still listed; an orphan that went to init is not. Nothing is under
// a root that has ended: its pid may be a stranger's by the listing.
func Under(root Running) ([]Running, error) { return procfs.under(root) }

// WithEnv is every living process of this user that was started with entry, a
// whole NAME=value, in its environment, and everything that descends from one.
//
// THE ENVIRONMENT IT WAS STARTED WITH, as its memory holds it: a process that
// cleared it for its children, or wrote over its own, is not found by it, save
// a shell importing it. An entry whose value is empty or holds '=' is refused
// ([ErrAmbiguousEntry]), as no reading tells it from two variables.
func WithEnv(entry string) ([]Running, error) { return procfs.withEnv(entry) }
