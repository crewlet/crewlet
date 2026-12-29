package main

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"time"
)

// WHICH TURN STARTED A PIECE OF WORK, for the engine to tell what a choice was made for
// (internal/sandbox's HoldReport.TurnAges). A turn is from rest to rest. Inside the box it
// is the instant that turn opened ([heldWork.TurnOpened]), the same in every look; the age
// the engine takes is reckoned as each report is sent ([sentWork]).

// openedMS is when a turn opened, in the box's milliseconds since 1970, zero for one
// nothing says. ONE THAT CANNOT BE READ IS ONE NOTHING SAYS: a harness writes it, and
// the report it stands in is what the agent's question hangs on.
type openedMS int64

// UnmarshalJSON reads an opening, a fraction of a millisecond cut off.
func (o *openedMS) UnmarshalJSON(raw []byte) error { //nolint:unparam // json.Unmarshaler's signature
	var at float64
	if json.Unmarshal(raw, &at) != nil || at < 1 || at > 1<<53 {
		at = 0
	}
	*o = openedMS(at)
	return nil
}

// sentWork is work as the hold route takes it, each piece's turn by its age at now. An
// opening past now, the box's clock set back since, is one just opened.
func sentWork(work []heldWork, now time.Time) []postedWork {
	sent := make([]postedWork, len(work))
	for i, w := range work {
		sent[i] = postedWork{ID: w.ID, Kind: w.Kind, Name: w.Name, Wakes: w.Wakes}
		if w.TurnOpened != 0 {
			sent[i].TurnAge = new(max(now.UnixMilli()-int64(w.TurnOpened), 0))
		}
	}
	return sent
}

// postedWork is a piece of work in a report as it is posted.
type postedWork struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	TurnAge *int64 `json:"turn_age_ms,omitempty"`
	Wakes   bool   `json:"wakes,omitempty"`
}

// hookTurns is what a run's Stop hooks keep of its turns from one firing to the next,
// beside -say: when the turn now under way opened, as the last rest was left, and the
// turn of each piece of work that ran then. Zero is the run's first turn, before which
// nothing was chosen, or one nothing says the opening of: work of either goes undated.
type hookTurns struct {
	Opened int64            `json:"opened"`
	Work   map[string]int64 `json:"work,omitempty"`
}

// hookTurnsFile is the file beside say.
func hookTurnsFile(say string) string { return say + ".turns" }

// readHookTurns is what the last firing kept, and the run's first turn where none did.
func readHookTurns(say string) hookTurns {
	var t hookTurns
	raw, err := os.ReadFile(hookTurnsFile(say)) //nolint:gosec // the run's own record, in its work directory
	if err != nil || json.Unmarshal(raw, &t) != nil {
		return hookTurns{}
	}
	return t
}

// of is when the turn that started the work known by id opened: the turn that has just
// ended, for work no earlier rest saw.
func (t hookTurns) of(id string) int64 {
	if opened, seen := t.Work[id]; seen {
		return opened
	}
	return t.Opened
}

// dated is look with each piece's turn, in a list of its own: what a look answered is
// the look's.
func (t hookTurns) dated(look hookLook) hookLook {
	return func(ctx context.Context) ([]heldWork, error) {
		work, err := look(ctx)
		work = slices.Clone(work)
		for i := range work {
			work[i].TurnOpened = openedMS(t.of(work[i].ID))
		}
		return work, err
	}
}

// left is t once the rest is left with work still running, a turn opening at now. Where
// what runs could not be read, that turn goes undated: work of the one before it would
// be taken for its own.
func (t hookTurns) left(work []heldWork, read bool, now time.Time) hookTurns {
	if !read {
		return hookTurns{Work: t.Work}
	}
	next := hookTurns{Opened: now.UnixMilli(), Work: make(map[string]int64, len(work))}
	for _, w := range work {
		next.Work[w.ID] = t.of(w.ID)
	}
	return next
}

// hookLeaveBound bounds the look a hook has as it leaves its rest: every one reads the
// box's own files.
const hookLeaveBound = 2 * time.Second

// leaves keeps the run's turns as a Stop hook returns, whatever it came to: the harness
// may give its agent a further turn after any answer, a person's note handed over with
// nothing asked among them. look is a new one, since an ask's last may still be reading.
// A hook its run outlived keeps nothing, which the next job would read.
func (a stopAsk) leaves(ctx context.Context, f flags, look func() hookLook) {
	if !hookHoldWired(f) || f.say == "" {
		return
	}
	looked, cancel := context.WithTimeout(ctx, hookLeaveBound)
	defer cancel()
	work, err := look()(looked)
	if f.asking != "" && !holds(f.asking, procMark(os.Getpid(), f.askingNonce)) {
		return
	}
	if kept, bad := json.Marshal(readHookTurns(f.say).left(work, err == nil, time.Now())); bad == nil {
		_ = writeAtomic(hookTurnsFile(f.say), kept)
	}
}
