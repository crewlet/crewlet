package jsprovision

import (
	"testing"

	"github.com/nats-io/nats-server/v2/server"
)

// A stream lowered for a refill still promises the count it goes back to, and a
// mark that makes no sense promises nothing the count doesn't.
func TestALoweredStreamPromisesTheCountItGoesBackTo(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		replicas int
		mark     string
		want     int
	}{
		"no mark":           {2, "", 2},
		"lowered":           {2, "3", 3},
		"raised meanwhile":  {5, "3", 5},
		"as many as can be": {2, "5", 5},
		"no number":         {2, "x", 2},
		"none":              {0, "0", 0},
		"below nothing":     {-3, "-1", -3},
		"one too many":      {2, "6", 2},
		"beyond any count":  {2, "4294967299", 2},
	} {
		if got := Copies(c.replicas, map[string]string{"crewlet.created_at": "x", RefillCopies: c.mark}); got != c.want {
			t.Errorf("%s: %d copies, want %d", name, got, c.want)
		}
	}
	if mostCopies != server.StreamMaxReplicas {
		t.Errorf("a stream has %d copies at most here, and %d in the server", mostCopies, server.StreamMaxReplicas)
	}
	if got := Copies(3, nil); got != 3 {
		t.Errorf("no metadata: %d copies, want 3", got)
	}
}

// A STREAM SURELY HAS WHAT ITS MARK SAYS while more copies are being made, and never more than it promises: one that is
// asked for fewer meanwhile has no more than that, and one lowered for a refill keeps its own count.
//
// Mutations: go by the count alone; by the mark alone; believe a mark that no stream could have.
func TestCopiesBeingMadeAreNotCounted(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		replicas       int
		whole, back    string
		sure, promised int
	}{
		"nothing being made":           {3, "", "", 3, 3},
		"two being made":               {3, "1", "", 1, 3},
		"two more beside three":        {5, "3", "", 3, 5},
		"fewer asked for meanwhile":    {1, "3", "", 1, 1},
		"lowered while two are made":   {2, "1", "3", 1, 3},
		"lowered, and nothing is made": {2, "", "3", 3, 3},
		"no number":                    {3, "x", "", 3, 3},
		"none":                         {3, "0", "", 3, 3},
		"beyond any count":             {3, "4294967297", "", 3, 3},
	} {
		marks := map[string]string{"crewlet.created_at": "x", WholeCopies: c.whole, RefillCopies: c.back}
		if got := Whole(c.replicas, marks); got != c.sure {
			t.Errorf("%s: it surely has %d copies, want %d", name, got, c.sure)
		}
		if got := Copies(c.replicas, marks); got != c.promised {
			t.Errorf("%s: it promises %d copies, want %d", name, got, c.promised)
		}
	}
	if got := Whole(3, nil); got != 3 {
		t.Errorf("no metadata: it surely has %d copies, want 3", got)
	}
}
