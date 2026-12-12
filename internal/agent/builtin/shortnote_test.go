package builtin_test

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/learning"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// A SHORT NOTE THE TOOL WRITES IS KEPT, ON THE DECIDER'S BAND. The diary refuses
// a short note with no deadline, so the tool gives it one from the band the
// persist decider uses (learning.CoerceTTLDays): the default with no ttl_days,
// clamped above the cap, the default for zero or less. A long note carries none,
// and a kind the tool does not name, or ttl_days on a note not short (the old
// guides' call), is refused, never kept as the other kind. Against the real
// diary, whose refusal a fake would not make.
//
// Mutation: drop the deadline, and every short case is refused and goes red;
// read an unknown kind as long, or ignore ttl_days on a long note, and its
// case does.
func TestAShortNoteTheToolWritesIsKeptWithADeadlineInTheBand(t *testing.T) {
	t.Parallel()
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "n.db"), store.Options{})
	t.Cleanup(func() { _ = db.Close() })
	diary := learning.NewDiary(db)
	tool := registered(t, builtin.Deps{Diary: diary}, builtin.ReflectAndPersistTool)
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
		kept, err := diary.Recent(t.Context(), agentID.String(), time.Now().UTC(), 100)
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
		case c.want == 0 && !found.TTLUntil.IsZero():
			t.Errorf("%s: a long note carries the deadline %v", c.name, found.TTLUntil)
		case c.want != 0 && !found.TTLUntil.Equal(found.CreatedAt.Add(c.want)):
			t.Errorf("%s: deadline %v for a note kept at %v, want %v after it",
				c.name, found.TTLUntil, found.CreatedAt, c.want)
		}
	}
}
