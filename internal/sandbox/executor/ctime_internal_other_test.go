//go:build !linux && !darwin

package executor

import (
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// fileCtime is the second the file at p last changed status, by the box's
// own `stat` where the system's status record has no field Go names alike.
func fileCtime(t *testing.T, p string) int64 {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "stat", "-c", "%Z", "--", p).Output()
	if err != nil {
		t.Fatalf("stat %s: %v", p, err)
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return n
}
