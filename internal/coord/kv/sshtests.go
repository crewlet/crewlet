package kv

import (
	"context"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- SSH tests ----------------------------------------------------------- //

// One record per server and authority, its latest Test connection, filed in
// the positions register under a class of its own: see internal/coord's
// sshtest.go. The MCP checks' verbs (mcpchecks.go), over the entry.

var sshTestClass = entryClass[coord.SSHTest]{
	name:   "the SSH tests",
	filter: coord.DocumentFilter(coord.SSHTestClass),
	key:    coord.SSHTestKey,
	entry:  coord.SSHTestEntryOf,
	stored: func(s coord.SSHTest, entry string, version uint64) coord.SSHTest {
		// A RECORD DESCRIBES THE SERVER AND AUTHORITY IT IS FILED UNDER,
		// whatever its body says.
		s.Host, s.Authority, _ = coord.SSHTestOf(entry)
		s.At, s.Version = s.At.UTC(), version
		return s
	},
}

// SSHTest reads one server's latest test with one authority.
func (f *FleetStore) SSHTest(ctx context.Context, host, authority string) (coord.SSHTest, bool, error) {
	return sshTestClass.read(ctx, f, coord.SSHTestEntry(host, authority))
}

// ListSSHTests returns every latest test, ordered by host, then authority.
func (f *FleetStore) ListSSHTests(ctx context.Context) ([]coord.SSHTest, error) {
	return sshTestClass.list(ctx, f)
}

// PutSSHTest records a test over whatever the entry holds: the last test
// written stands, in the register's order (internal/coord's sshtest.go).
func (f *FleetStore) PutSSHTest(ctx context.Context, s coord.SSHTest) (coord.SSHTest, error) {
	if err := s.Validate(); err != nil {
		return coord.SSHTest{}, err
	}
	return sshTestClass.put(ctx, f, coord.SSHTestEntry(s.Host, s.Authority), s)
}

// DeleteSSHTest removes a test at a version.
func (f *FleetStore) DeleteSSHTest(ctx context.Context, host, authority string, version uint64) (bool, error) {
	return sshTestClass.remove(ctx, f, coord.SSHTestEntry(host, authority), version)
}
