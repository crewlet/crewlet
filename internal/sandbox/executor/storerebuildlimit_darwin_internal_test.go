//go:build darwin

package executor

// rebuildHoldsData: macOS holds no process to a data limit ([holdData]).
const rebuildHoldsData = false
