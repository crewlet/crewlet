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
