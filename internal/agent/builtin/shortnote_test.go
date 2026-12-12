package builtin_test

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/learning"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// A SHORT NOTE THE TOOL WRITES IS KEPT, ON THE DECIDER'S BAND
// (learning.CoerceTTLDays): the default with no ttl_days, clamped above the
// cap, the default for zero or less. A long note carries none; an unnamed kind,
// or ttl_days on a note not short, is refused. Against the real diary, whose
// refusal a fake would not make. Both stamps on the fleet's time: the start at
// its latest edge, the lapse at its earliest, so no node ages the note early or
// shows it late.
//
// Mutation: drop the deadline, and every short case goes red; read an unknown
// kind as long, or ignore ttl_days on a long note, and its case does; stamp
// either on the raw clock, and every case does.
func TestAShortNoteTheToolWritesIsKeptWithADeadlineInTheBand(t *testing.T) {
	t.Parallel()
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "n.db"), store.Options{})
	t.Cleanup(func() { _ = db.Close() })
	diary := learning.NewDiary(db)
	// MEASURED WITHIN A MINUTE, so the note's start (the latest edge) and its
	// lapse (the earliest) are told apart from the raw clock and each other.
	pinned := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	fleet := fleettime.New(func() time.Time { return pinned },
		func() (time.Duration, time.Duration, bool) { return 0, time.Minute, true })
	tool := registered(t, builtin.Deps{Fleet: fleet, Diary: diary}, builtin.ReflectAndPersistTool)
	turn := turnFor(t, "agent-ceo")
	agentID, _ := turn.Org.AgentIDFor(turn.Seat)
	day := 24 * time.Hour
	for _, c := range []struct {
		name    string
		args    map[string]any
		want    time.Duration // zero: no deadline
		refused bool
	}{
		{"no ttl_days", map[string]any{"kind": "short"}, learning.ShortTTLDefaultDays * day, false},
		{"a week", map[string]any{"kind": "short", "ttl_days": float64(7)}, 7 * day, false},
		{"as a string", map[string]any{"kind": "short", "ttl_days": "45"}, 45 * day, false},
		{"past the cap", map[string]any{"kind": "short", "ttl_days": float64(400)}, learning.ShortTTLMaxDays * day, false},
		{"zero", map[string]any{"kind": "short", "ttl_days": float64(0)}, learning.ShortTTLDefaultDays * day, false},
		{"negative", map[string]any{"kind": "short", "ttl_days": float64(-3)}, learning.ShortTTLDefaultDays * day, false},
		{"a long note", map[string]any{"kind": "long"}, 0, false},
		{"no kind, no ttl_days", map[string]any{}, 0, false},
		{"the diary's own name", map[string]any{"kind": "diary_short"}, 0, true},
		{"a long note given ttl_days", map[string]any{"kind": "long", "ttl_days": float64(7)}, 0, true},
		{"no kind, ttl_days 30", map[string]any{"ttl_days": float64(30)}, 0, true},
	} {
		c.args["content"] = "Fact kept for " + c.name + "."
		if c.refused {
			if res := callFor(t, tool, turn, c.args); !res.Failed || !strings.Contains(res.Output, `"short"`) {
				t.Errorf("%s: answered %+v, want a refusal naming the kinds", c.name, res)
			}
			continue
		}
		if res := callFor(t, tool, turn, c.args); res.Failed {
			t.Errorf("%s: the note was not kept: %s", c.name, res.Output)
			continue
		}
		kept, err := diary.Recent(t.Context(), agentID.String(), fleet, 100)
		if err != nil {
			t.Fatal(err)
		}
		var found *learning.DiaryEntry
		for i := range kept {
			if kept[i].Content == c.args["content"] {
				found = &kept[i]
			}
		}
		switch {
		case found == nil:
			t.Errorf("%s: the note is not in the diary", c.name)
		case !found.CreatedAt.Equal(fleet.Started()):
			t.Errorf("%s: kept at %v, want the fleet's latest edge %v", c.name, found.CreatedAt.Shown(),
				pinned.Add(time.Minute))
		case c.want == 0 && !found.TTLUntil.IsZero():
			t.Errorf("%s: a long note carries the deadline %v", c.name, found.TTLUntil.Shown())
		case c.want != 0 && !found.TTLUntil.Equal(fleet.LapseIn(c.want)):
			t.Errorf("%s: deadline %v, want %v after the fleet's earliest edge %v",
				c.name, found.TTLUntil.Shown(), c.want, pinned.Add(-time.Minute))
		}
	}
}
