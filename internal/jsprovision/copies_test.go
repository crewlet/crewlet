package jsprovision

import "testing"

// A stream lowered for a refill still promises the count it goes back to, and a
// mark that makes no sense promises nothing the count doesn't.
func TestALoweredStreamPromisesTheCountItGoesBackTo(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		replicas int
		mark     string
		want     int
	}{
		"no mark":          {2, "", 2},
		"lowered":          {2, "3", 3},
		"raised meanwhile": {5, "3", 5},
		"no number":        {2, "x", 2},
		"below nothing":    {2, "-1", 2},
	} {
		meta := map[string]string{"crewlet.created_at": "x"}
		if c.mark != "" {
			meta[RefillCopies] = c.mark
		}
		if got := Copies(c.replicas, meta); got != c.want {
			t.Errorf("%s: %d copies, want %d", name, got, c.want)
		}
	}
	if got := Copies(3, nil); got != 3 {
		t.Errorf("no metadata: %d copies, want 3", got)
	}
}
