package engine

import (
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// A NODE WHOSE DISK MAY FALL BEHIND WHAT ITS BROKER ACKNOWLEDGES STARTS ONLY WHERE THREE COPIES MAKE UP FOR IT, whatever its
// file says there are, and one that can't tell doesn't start either. A node that writes everything to its disk first
// needs nobody's copies, and isn't asked. What is to be done about it is said with how many copies it takes.
//
// Mutations: go by the file's stream.replicas; let one stream too few go; start where it can't be told; look on every node; leave
// out what to do, or the number.
func TestANodeWithASyncWindowStartsOnThreeCopies(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		sync string
		held map[string]int
		err  error
		want string
	}{
		"three of each":              {sync: "30s", held: map[string]int{"CREWLET_A": 3, "CREWLET_B": 5}},
		"one of them in two":         {sync: "30s", held: map[string]int{"CREWLET_A": 3, "CREWLET_B": 2}, want: "CREWLET_B is kept in 2: keep it in 3"},
		"it can't be told":           {sync: "30s", err: errors.New("no metadata yet"), want: "no metadata yet"},
		"everything on its disk":     {held: map[string]int{"CREWLET_A": 1}, err: errors.New("asked")},
		"and where the file says so": {sync: "always", held: map[string]int{"CREWLET_A": 1}, err: errors.New("asked")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := &config.Bootstrap{Stream: config.Stream{Replicas: 3, Sync: tc.sync}}
			err := windowStands(b, func() (map[string]int, error) { return tc.held, tc.err }, "keep it in %[1]d")
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("it is refused: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("the refusal is %v, want it to say %q", err, tc.want)
			}
		})
	}
}
