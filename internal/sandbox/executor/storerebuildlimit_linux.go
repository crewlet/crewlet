package executor

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"
)

// addressSpaceLimit is the most address space a store's rebuild may hold:
// past bytes more than it holds once its driver is loaded,
// read off /proc/self/status. Past, never absolute: a race-built binary has
// reserved terabytes of shadow before it runs a line.
func addressSpaceLimit(past uint64) (uint64, bool, error) {
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0, false, fmt.Errorf("reading the rebuild's address space: %w", err)
	}
	for line := range bytes.Lines(status) {
		rest, ok := bytes.CutPrefix(line, []byte("VmSize:"))
		if !ok {
			continue
		}
		fields := bytes.Fields(rest)
		if len(fields) != 2 || string(fields[1]) != "kB" {
			return 0, false, fmt.Errorf("reading the rebuild's address space off %q", bytes.TrimSpace(line))
		}
		kib, err := strconv.ParseUint(string(fields[0]), 10, 64)
		if err != nil {
			return 0, false, fmt.Errorf("reading the rebuild's address space: %w", err)
		}
		return kib<<10 + past, true, nil
	}
	return 0, false, errors.New("reading the rebuild's address space: /proc/self/status holds no VmSize")
}
