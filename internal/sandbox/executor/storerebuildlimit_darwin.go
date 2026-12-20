package executor

// holdData holds a store's rebuild to no data limit: macOS holds no process
// to one, so the rebuild there is held by its file size, its CPU time and the
// life the engine gives it alone. A box's schema could take the engine's
// memory meanwhile, a risk taken so a macOS engine keeps its sessions' stores.
func holdData(uint64) error { return nil }

// holdStack leaves the stack limit as it is: its size matters to the data a
// rebuild holds, and macOS holds it to no data limit ([holdData]).
func holdStack() error { return nil }
