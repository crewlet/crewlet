package executor

// addressSpaceLimit holds a store's rebuild to no address space on macOS,
// whose kernel enforces no address-space limit: there the child is held by
// its CPU time, its file size and its timeout alone.
func addressSpaceLimit(uint64) (uint64, bool, error) { return 0, false, nil }
