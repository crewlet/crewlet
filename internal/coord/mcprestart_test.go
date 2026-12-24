package coord_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
)

// A REQUEST'S NAME READS BACK AS WHAT IT WAS FILED FOR: its server, its seat
// and its mode. A name this build did not write is no request, a mode a newer
// build names included, which this one could only carry out as something else.
//
// Mutation: read a retry's name as a restart, or take any mode, and this is
// red.
func TestAnMCPRequestsNameReadsBackAsWhatItWasFiledFor(t *testing.T) {
	t.Parallel()
	seat := uuid.MustParse("00000000-0000-7000-8000-00000000000a")
	for _, tc := range []struct {
		entry string
		seat  uuid.UUID
		mode  coord.MCPRestartMode
	}{
		{"tracker", uuid.Nil, coord.MCPRestartAll},
		{"tracker+down", uuid.Nil, coord.MCPRestartDown},
		{"tracker@" + seat.String(), seat, coord.MCPRestartAll},
		{"tracker@" + seat.String() + "+down", seat, coord.MCPRestartDown},
	} {
		if got := coord.MCPRestartEntry("tracker", tc.seat, tc.mode); got != tc.entry {
			t.Errorf("a request of %s for seat %s is filed as %q, want %q", tc.mode, tc.seat, got, tc.entry)
		}
		server, of, mode, ok := coord.MCPRestartTarget(tc.entry)
		if !ok || server != "tracker" || of != tc.seat || mode != tc.mode {
			t.Errorf("%q reads back as (%q, %s, %q, %v), want tracker's %s for seat %s", tc.entry, server, of,
				mode, ok, tc.mode, tc.seat)
		}
		if entry, ok := coord.MCPRestartEntryOf(coord.MCPRestartKey(tc.entry)); !ok || entry != tc.entry {
			t.Errorf("the key of %q names %q (%v)", tc.entry, entry, ok)
		}
	}
	for _, entry := range []string{"", "+down", "tracker+", "tracker+all", "tracker+gently", "tracker@",
		"tracker@nobody", "tracker@" + uuid.Nil.String(), "@" + seat.String(), "tracker+down@" + seat.String()} {
		if server, of, mode, ok := coord.MCPRestartTarget(entry); ok {
			t.Errorf("%q reads as (%q, %s, %q), want no request at all", entry, server, of, mode)
		}
	}
	if entry, ok := coord.MCPRestartEntryOf(coord.MCPRestartKey("tracker+gently")); ok {
		t.Errorf("the key of a mode this build does not know names %q", entry)
	}
}
