package artifactupload

import (
	"errors"
	"testing"

	"github.com/crewlet/crewlet/internal/artifactsdomain"
)

// A BUSY LEASE IS ANSWERED BY WHAT THE RECORD SAYS OF ITS HOLDER: a run of
// this very operation, or a publish about to claim the open upload, is still
// running, so the request is sent again unchanged; another request under the
// key used it, so a new key is needed; any other publish used it. A retry is
// never told its key is reused for its own operation, which sends its caller
// to upload and publish a second time.
//
// Mutation: ask the key before the operation, or answer an open upload's
// busy lease as used, and a row answers another remedy.
func TestABusyLeaseIsAnsweredByWhatTheRecordSaysOfItsHolder(t *testing.T) {
	t.Parallel()
	op := operationOf(artifactsdomain.Call{OpKey: "a-key"}, "asked")
	sameKey := operationOf(artifactsdomain.Call{OpKey: "a-key"}, "asked otherwise")
	otherKey := operationOf(artifactsdomain.Call{OpKey: "another-key"}, "asked")
	for _, c := range []struct {
		name    string
		rec     record
		running bool
		reused  bool
	}{
		{"this operation, finalizing", record{State: stateFinalizing, FinalizeKey: op}, true, false},
		{"this operation, closed without its outcome read", record{State: stateClosed, FinalizeKey: op}, true, false},
		{"an open upload", record{State: stateOpen}, true, false},
		{"another request under the key", record{State: stateFinalizing, FinalizeKey: sameKey}, false, true},
		{"another request under the key, closed", record{State: stateClosed, FinalizeKey: sameKey}, false, true},
		{"another publish", record{State: stateFinalizing, FinalizeKey: otherKey}, false, false},
	} {
		err := busyOn(&c.rec, op)
		if errors.Is(err, ErrStillRunning) != c.running || errors.Is(err, ErrKeyReused) != c.reused ||
			!errors.Is(err, ErrUploadConsumed) {
			t.Errorf("%s: answered %v, want still running %t, key reused %t", c.name, err, c.running, c.reused)
		}
	}
}
