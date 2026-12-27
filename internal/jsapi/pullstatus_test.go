package jsapi_test

import (
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/jsapi"
)

// A PULL THAT RAN OUT IS NO PROOF THAT NOTHING WAITED, so it is told from the broker's
// "none", and both from the refusal that shares the first one's code.
//
// Mutation: take any 408 for one that ran out, and the refusal is one.
func TestAPullThatRanOutIsToldFromOneThatFoundNothing(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		code, description     string
		ranOut, nothing, none bool
	}{
		{"408", "Request Timeout", true, true, false},
		{"404", "No Messages", false, true, true},
		{"408", "Requests Pending", false, false, false},
		{"409", "Leadership Change", false, false, false},
	} {
		msg := &nats.Msg{Header: nats.Header{"Status": {c.code}, "Description": {c.description}}}
		if got := jsapi.RanOut(msg); got != c.ranOut {
			t.Errorf("%s %s: ran out %v, want %v", c.code, c.description, got, c.ranOut)
		}
		if got := jsapi.HeldNothing(msg); got != c.nothing {
			t.Errorf("%s %s: held nothing %v, want %v", c.code, c.description, got, c.nothing)
		}
		if got := jsapi.NoneWaited(msg); got != c.none {
			t.Errorf("%s %s: none waited %v, want %v", c.code, c.description, got, c.none)
		}
	}
}
