package execstate_test

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/execstate"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// A PARKED TURN'S CAP KEEPS ITS BYTES: written as the instant always was,
// omitted where the turn has none, and read back as the same instant, so a
// state an older build parked resumes on this one and the reverse.
//
// Mutation: drop omitzero from State.Deadline, or marshal it other than as
// its time, and a case is red.
func TestAParkedTurnsCapKeepsItsBytes(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 11, 9, 30, 15, 123456789, time.UTC)
	instant, err := json.Marshal(at)
	if err != nil {
		t.Fatal(err)
	}
	capped := parked()
	capped.Deadline = fleettime.StoredDeadline(at)
	blob, err := execstate.Encode(capped)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if !bytes.Contains(blob, append([]byte(`"deadline":`), instant...)) {
		t.Errorf("a parked turn's cap is written %s, want its instant %s", blob, instant)
	}
	back, ok, err := execstate.Decode(blob)
	if err != nil || !ok || !back.Deadline.Shown().Equal(at) {
		t.Errorf("a parked turn's cap reads back as %v (%v, %v), want %v", back.Deadline.Shown(), ok, err, at)
	}
	uncapped, err := execstate.Encode(parked())
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if bytes.Contains(uncapped, []byte(`"deadline"`)) {
		t.Errorf("a turn with no cap parks one: %s", uncapped)
	}
}
