package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
)

// WHAT KEEPS A LOG FROM SAYING WHO IS EVICTED IS SAID ONCE, however often and by however many it is asked: as it is found, as other
// records keep it, and as it is over. A look that the log doesn't answer says nothing of the records, so they aren't said again after it.
//
// Mutations, each red: say it at every look; compare how many there are; forget them over a look that failed.
func TestUnreadEvictionsAreSaidOnce(t *testing.T) {
	t.Parallel()
	gates := func(at ...uint64) (out statelog.UnreadGates) {
		for _, seq := range at {
			out = append(out, statelog.UnreadGate{At: statelog.Position{Stream: "CREWLET_CHAT_LOG", Seq: seq}, Node: "node-w",
				Err: errors.New("not signed by this fleet")})
		}
		return out
	}
	var mu sync.Mutex
	var logs bytes.Buffer
	said := evictionsSaid{logger: slog.New(slog.NewJSONHandler(&lockedWriter{mu: &mu, w: &logs}, nil))}
	const found, over = "retention_evictions_unreadable", "retention_evictions_read_again"
	for _, look := range []struct {
		name   string
		hidden statelog.UnreadGates
		err    error
		want   string
	}{
		{"nothing is wrong", nil, nil, ""},
		{"one can't be read", gates(3), nil, found + " [3]"},
		{"the log answers nothing", nil, context.DeadlineExceeded, found},
		{"nor again, for another reason", nil, errors.New("no leader"), ""},
		{"it answers, with the same one", gates(3), nil, over},
		{"another in its place", gates(5), nil, found + " [5]"},
		{"and one that hides every node", nil, fmt.Errorf("read the gates: %w", gates(5, 8)), found + " [5 8]"},
		{"all are read", nil, nil, over + " [5 8]"},
	} {
		var asks sync.WaitGroup
		for range 4 { // as the alarms, the trim, the status and a removal do
			asks.Go(func() {
				said.says(t.Context(), "chat", map[string]statelog.Hides{"node-w": {By: look.hidden}}, look.err)
			})
		}
		asks.Wait()
		var got []string
		for line := range strings.Lines(logs.String()) {
			var is struct {
				Msg     string
				Records []uint64
			}
			if err := json.Unmarshal([]byte(line), &is); err != nil {
				t.Fatal(err)
			}
			if is.Records != nil {
				is.Msg += fmt.Sprintf(" %v", is.Records)
			}
			got = append(got, is.Msg)
		}
		logs.Reset()
		if want := slices.DeleteFunc([]string{look.want}, func(line string) bool { return line == "" }); !slices.Equal(got, want) {
			t.Errorf("%s: four looks say %q, want %q", look.name, got, want)
		}
	}
}
