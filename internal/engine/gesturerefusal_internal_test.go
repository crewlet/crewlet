package engine

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// A RETENTION GESTURE'S REFUSAL IS TOLD, AND A FAULT UNDER IT IS NOT. Every
// refusal a reanchor, a retirement or a node gate makes is a
// [statelog.Told] the routes answer, keeping the error for their log, in words
// that carry neither the package that wrote them nor the broker's own text.
// Mutation: return any of these as a plain `engine: ...` error and its case
// fails.
func TestAGestureRefusalIsToldWithoutWhatItStandsOn(t *testing.T) {
	t.Parallel()
	clean := func(t *testing.T, err error, says string) {
		t.Helper()
		said, told := statelog.Tell(err)
		if !told {
			t.Fatalf("%v tells its operator nothing", err)
		}
		if !strings.Contains(said, says) {
			t.Errorf("it tells %q, want it to say %q", said, says)
		}
		for _, leak := range []string{"engine:", "statelog:", "nats:", "—"} {
			if strings.Contains(said, leak) {
				t.Errorf("it tells %q, carrying %q", said, leak)
			}
		}
	}

	// A STREAM NO NODE KEEPS A LOG ON is one that somebody mistyped, told as
	// that and with the logs there are. Mutation: name none, and this fails.
	t.Run("a stream this node does not keep", func(t *testing.T) {
		err := error(&UnknownStreamError{Stream: "CREWLET_NOPE_LOG", Streams: registeredStreams()})
		if !errors.Is(err, ErrUnknownStream) {
			t.Fatalf("an unknown stream answered %v, want ErrUnknownStream", err)
		}
		clean(t, err, `"CREWLET_NOPE_LOG" isn't a log this node keeps. Use `+words.Or(registeredStreams()))
	})
	t.Run("a gesture in a mode that appends nothing", func(t *testing.T) {
		err := NotPublishing("an eviction", statelog.ModeMaintenance)
		if !errors.Is(err, ErrNotPublishing) {
			t.Fatalf("%v is not ErrNotPublishing", err)
		}
		clean(t, err, "normal mode")
	})
	t.Run("a gate on a node id nothing runs under", func(t *testing.T) {
		err := GateRequest{Node: "node*", OpID: statelog.NewOpID(time.Now(), "evict"),
			By: iam.Principal{Login: "ops-3"}}.valid()
		if !errors.Is(err, ErrInvalidGate) {
			t.Fatalf("%v is not ErrInvalidGate", err)
		}
		clean(t, err, `"node*" isn't a node id`)
	})
	t.Run("an eviction nobody could judge", func(t *testing.T) {
		clean(t, &GateUnjudged{Node: "node-4", Err: errors.New("nats: timeout")},
			"node-4 still runs or comes back")
	})
	t.Run("a readmission nobody could judge", func(t *testing.T) {
		clean(t, &ReadmissionUnjudged{Node: "node-4", Log: "tracker",
			Err: errors.New("nats: timeout")}, "on tracker")
	})
	// A LOG THE FLEET RE-ANCHORED PAST THIS NODE is a condition another node
	// clears, told as one with the remedy that works (ask a node that has
	// caught up), never a bare 500 fault.
	t.Run("a readmission on a log this node is behind on", func(t *testing.T) {
		err := &ReadmissionUnjudged{Node: "node-4", Log: "tracker", Behind: true,
			Err: &statelog.ReanchorNotApplied{Node: "node-4", Domain: "tracker",
				Reported: 3, Runs: 2}}
		clean(t, err, "re-anchored that log, this node hasn't applied it yet and the log doesn't show it")
		if remedy := err.Remedy(); !strings.Contains(remedy.Detail, "ask a node that has applied it") {
			t.Errorf("the remedy %q doesn't send the operator to another node", remedy.Detail)
		}
	})
}
