package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// A wake handed to a running run: somebody's message about the work its job is
// doing, filed by the engine alone ([PendingStore.FileWake]) as an item of that
// job ([RunNote.Wake]) and read between the job's steps as a note is. Every
// reader sorts on [RunNote.For] before it opens a seal, so none takes a wake
// for a person's note. See the package doc, "A wake joins a running run".

// WakeItem is the wakes a wake item hands its job ([RunNote.Wake]), oldest
// first: every wake filed while the item waited served to nobody
// ([PendingStore.FileWake]), so several between two steps reach the run as one
// item. Each is sealed by the engine; the item holds in the clear only what the
// store files by.
//
// A SECTION WITH AN EXTRA OF ITS OWN (wirekeys.go), as a late call is.
type WakeItem struct {
	Wakes []SealedWake `json:"wakes"`

	// Meet says the item holds meets' messages alone, which have room of their own
	// on the record ([MaxMeetWakes]). IN THE CLEAR, for the store to count by.
	Meet bool `json:"meet,omitempty"`

	// Extra is every key of the section this build does not know: see
	// [RunSteer.Extra].
	Extra map[string]json.RawMessage `json:"-"`
}

// SealedWake is one wake of an item ([WakeItem.Wakes]).
//
// A SECTION WITH AN EXTRA OF ITS OWN (wirekeys.go), as the item is.
type SealedWake struct {
	// ID is the wake's identity as its filer named it, so a retry of one wake
	// is one wake: in the clear, because the store dedupes on it, and at most
	// [MaxWakeIDBytes] of the id charset ([validWakeID]).
	ID string `json:"id"`

	// Sealed is the wake, sealed by the engine under the fleet keyring in a
	// domain of its own and bound to the turn, the job and ID: who wrote it,
	// where, whether it owes an answer, its words and its deliveries'
	// completion-ledger keys. SIGNED, NOT ENCRYPTED, as a note is
	// ([RunNote.Sealed]), so no store writer can say a wake is anybody's.
	Sealed []byte `json:"sealed"`

	// Units is how long the wake is as the run's model is shown it, in UTF-16
	// units, by its filer's measure: what an item is held to
	// ([MaxWakeItemUnits]), so a wake is never on an item that could not show it.
	Units int `json:"units"`

	// At is when the store filed it, on the clock of the node that did.
	At time.Time `json:"at"`

	// HandedBack is the run's job handing the wake back to its writer, to run
	// as a turn of its own ([PendingStore.HandBackWakes]); nil for one it kept.
	// IN THE CLEAR: no seal says who reads it, and a writer of the store who
	// set it could only make its delivery run once more.
	HandedBack *WakeHandBack `json:"handed_back,omitempty"`

	// Answered says the turn delivered the answer the wake owes, written with
	// the turn's end ([EndFacts.Answered]). In the clear, as the end beside it
	// is, which says the same of all of them at once.
	Answered bool `json:"answered,omitempty"`

	// Extra is every key of the section this build does not know: see
	// [RunSteer.Extra].
	Extra map[string]json.RawMessage `json:"-"`
}

// WakeHandBack is a wake's job handing it back ([SealedWake.HandedBack]): the
// job that did, and when, on the clock of the node whose write recorded it.
type WakeHandBack struct {
	At     time.Time `json:"at"`
	Launch string    `json:"launch"`
}

// withAnsweredWakes is notes with the wakes ids names marked answered, none of the
// row's own arrays written.
func withAnsweredWakes(notes []RunNote, ids []string) []RunNote {
	if len(ids) == 0 {
		return notes
	}
	out := slices.Clone(notes)
	for i, n := range out {
		if n.Wake == nil {
			continue
		}
		section := *n.Wake
		section.Wakes = slices.Clone(section.Wakes)
		for w := range section.Wakes {
			section.Wakes[w].Answered = section.Wakes[w].Answered || slices.Contains(ids, section.Wakes[w].ID)
		}
		out[i].Wake = &section
	}
	return out
}

// IsWake reports whether n is a wake item ([RunNote.Wake]).
func (n RunNote) IsWake() bool { return n.Wake != nil }

// MaxServes is how often hooks may serve n to one job ([RunNote.Serves]): a
// wake item once ([MaxWakeServes]), a note or a late call's item
// [MaxNoteServes] times.
func (n RunNote) MaxServes() int {
	if n.IsWake() {
		return MaxWakeServes
	}
	return MaxNoteServes
}

// WakeEnd is what became of wake item n as its record knows it: delivered,
// where a step read it; unconfirmed, where it was served to its job's harness
// and no read of the job's session showed it taken, a serve its session may
// hold ([HookServed.MayHold]); unread, where nothing served it. "" for a note
// or a late call's item.
func (n RunNote) WakeEnd() types.JoinOutcome {
	switch {
	case !n.IsWake():
		return ""
	case n.Read != nil && !n.Read.Unanswered:
		return types.JoinDelivered
	case n.Served != "" || slices.ContainsFunc(n.Serves, HookServed.MayHold):
		return types.JoinUnconfirmed
	}
	return types.JoinUnread
}

// wakeItemID is the id of the wake item first filed for job with the wake
// first: one per job and first wake, never a person's request id (a UUID).
func wakeItemID(job, first string) string { return "wake:" + job + ":" + first }

// validWakeID reports whether id is a wake's id a filing may name: 1 to
// [MaxWakeIDBytes] bytes of the id charset, so it is written as itself and the
// row's worst case holds it (TestTheWholeRowFitsItsBudget).
func validWakeID(id string) bool {
	return id != "" && len(id) <= MaxWakeIDBytes && !strings.ContainsFunc(id, executorkeep.OutsideIDCharset)
}

// WakeFiling is one wake to file for a run's job ([PendingStore.FileWake]).
type WakeFiling struct {
	// Launch is the job the wake is sealed for, which the record must name.
	Launch string

	// Wake is the wake as the engine sealed it; the store stamps its At.
	Wake SealedWake

	// Meet is how filing the wake moves the run's [PendingRun.Meets], in the
	// same write; zero for none.
	Meet MeetMove

	// Room is what of the record's room the wake may fill, by whose it is.
	Room WakeRoom

	// Emails is what the wake brings of the agent's emails, which the run holds from
	// the same write on ([PendingRun.Emails]).
	Emails executorkeep.EmailHeld
}

// WakeRoom is what of a run's room for wakes one may fill ([WakeFiling.Room]).
type WakeRoom string

const (
	// RoomShared is what everybody shares, a wake that names no room's.
	RoomShared WakeRoom = ""
	// RoomKept is the run's requester's and the seat's leads': the shared room, and
	// what is kept from everybody else ([KeptJobWakes]).
	RoomKept WakeRoom = "kept"
	// RoomMeet is a meet's message's: room apart, which no other wake fills
	// ([MaxMeetWakes], [MaxMeetWakeBytes]).
	RoomMeet WakeRoom = "meet"
)

// Valid reports whether r is a room this build names.
func (r WakeRoom) Valid() bool { return r == RoomShared || r == RoomMeet || r == RoomKept }

// limits is how many wake items a job and a turn may hold, among those r is
// counted with ([WakeItem.Meet]), for a wake of r to open one or join the newest.
func (r WakeRoom) limits() (job, turn int) {
	switch r {
	case RoomMeet:
		return MaxMeetWakes, MaxMeetWakes
	case RoomKept:
		return MaxJobWakes, MaxTurnWakes
	}
	return MaxJobWakes - KeptJobWakes, MaxTurnWakes - KeptTurnWakes
}

// MeetMove is the change a meet's message makes to the meets a run is in as
// it is filed there: the run joins meet ID with it (a run on the meet's work,
// which a message to its seat brings in), or leaves it (the meet's closing
// word, so nothing waits on a closed meet's id until the run ends). In the
// wake's own write, so a run never holds a meet's message without being in
// the meet, nor stays in a meet whose close it holds.
type MeetMove struct {
	ID          uuid.UUID
	Join, Leave bool
}

// apply makes m on run: false where the run is in as many meets as it may
// ([ErrRunMeetsFull]).
func (m MeetMove) apply(run *PendingRun) bool {
	switch {
	case m.Join:
		_, err := run.JoinMeet(m.ID)
		return err == nil
	case m.Leave:
		run.LeaveMeet(m.ID)
	}
	return true
}

// ErrWakeClosed is a wake a run's record takes no more of for the job it names:
// the record is gone, its ending is decided, or it names another job or a
// status whose harness takes no notes ([PendingRun.TakesItems]). The wake is left to a
// turn of its own.
var ErrWakeClosed = errors.New("sandbox: the run takes no wake for that job now")

// ErrWakesSpent is a wake for a job or a turn holding every wake item its writer
// may fill ([MaxJobWakes], [MaxTurnWakes], less what is kept from it, or a meet's
// [MaxMeetWakes] and [MaxMeetWakeBytes], [WakeFiling.Room]), that it cannot join.
// The wake is left to a turn of its own, or a meet's message told to its writer as
// not delivered.
var ErrWakesSpent = errors.New("sandbox: the run holds every wake item it may")

// ErrWakeTooLarge is a wake sealed past [MaxWakeItemBytes], or longer as it is
// shown than [MaxWakeItemUnits], refused before anything is written.
var ErrWakeTooLarge = errors.New("sandbox: a wake is past what one wake item holds")

// FileWake files a wake for a run's job. See the contract on [PendingStore].
//
// ONE LIVE WRITE, pinned to the job and [PendingRun.TakesItems]: the wake joins the
// job's newest wake item of its kind ([WakeItem.Meet]) while that waits served to
// nobody ([joinable]), else it opens one, within the room of its writer
// ([WakeFiling.Room]). NO FENCE, as a note's filing takes none
// ([CoordStore.FileNote]).
func (s *CoordStore) FileWake(ctx context.Context, turnID string, filing WakeFiling) (RunNote, error) {
	wake := filing.Wake
	switch {
	case filing.Launch == "" || !validWakeID(wake.ID) || len(wake.Sealed) == 0 || wake.Units <= 0 ||
		!filing.Room.Valid():
		return RunNote{}, fmt.Errorf("sandbox: a wake for run %s names its job, its seal, how long it is as shown, "+
			"the room it may fill, and an id of 1 to %d bytes of the id charset", turnID, MaxWakeIDBytes)
	case len(wake.Sealed) > MaxWakeItemBytes:
		return RunNote{}, fmt.Errorf("sandbox: wake %s for run %s is sealed in %d bytes, past the %d a wake item "+
			"holds: %w", wake.ID, turnID, len(wake.Sealed), MaxWakeItemBytes, ErrWakeTooLarge)
	case wake.Units > MaxWakeItemUnits:
		return RunNote{}, fmt.Errorf("sandbox: wake %s for run %s is shown in %d UTF-16 units, past the %d one answer "+
			"shows: %w", wake.ID, turnID, wake.Units, MaxWakeItemUnits, ErrWakeTooLarge)
	case (filing.Meet.Join || filing.Meet.Leave) && (filing.Meet.ID == uuid.Nil || filing.Meet.Join == filing.Meet.Leave):
		return RunNote{}, fmt.Errorf("sandbox: wake %s for run %s moves the run into or out of one named meet, "+
			"not both", wake.ID, turnID)
	}
	wake.At = s.clock()
	meets := filing.Room == RoomMeet
	var (
		item                RunNote
		closed, spent, full bool
	)
	_, won, found, err := s.writeFound(ctx, turnID, true, Fence{}, func(run *PendingRun) bool {
		item, closed, spent, full = RunNote{}, false, false, false
		if run.LaunchID != filing.Launch || !run.TakesItems() {
			closed = true
			return false
		}
		notes := slices.Clone(run.Steer.Notes)
		newest, job, turn, sealed := -1, 0, 0, len(wake.Sealed)
		for i, n := range notes {
			if !n.IsWake() {
				continue
			}
			if n.holdsWake(wake.ID) {
				item = n
				return false
			}
			if n.Wake.Meet != meets {
				continue
			}
			turn, sealed = turn+1, sealed+n.Wake.sealedBytes()
			if n.For == filing.Launch {
				newest, job = i, job+1
			}
		}
		if !filing.Meet.apply(run) {
			full = true
			return false
		}
		if meets && sealed > MaxMeetWakeBytes {
			spent = true
			return false
		}
		jobs, turns := filing.Room.limits()
		// NOR INTO A KEPT ITEM, which another's wakes would fill.
		if newest >= 0 && job <= jobs && turn <= turns && joinable(notes[newest], wake) {
			joined := notes[newest]
			section := *joined.Wake
			section.Wakes = append(slices.Clone(section.Wakes), wake)
			joined.Wake = &section
			notes[newest], item = joined, joined
			run.Steer.Notes, run.Emails = notes, run.Emails.With(filing.Emails)
			return true
		}
		if job >= jobs || turn >= turns {
			spent = true
			return false
		}
		run.Steer.Seq++
		item = RunNote{ID: wakeItemID(filing.Launch, wake.ID), Seq: run.Steer.Seq, At: wake.At, For: filing.Launch,
			Wake: &WakeItem{Wakes: []SealedWake{wake}, Meet: meets}}
		notes = append(notes, item)
		run.Steer.Notes, run.Emails = notes, run.Emails.With(filing.Emails)
		return true
	})
	switch {
	case errors.Is(err, ErrRunEnding):
		return RunNote{}, fmt.Errorf("sandbox: wake %s for run %s: %w", wake.ID, turnID, ErrWakeClosed)
	case err != nil:
		return RunNote{}, err
	case won:
		return item, nil
	case !found || closed:
		// NOTHING WAS DECIDED ON where the last attempt found no record,
		// whatever an earlier one decided before it lost.
		return RunNote{}, fmt.Errorf("sandbox: wake %s for run %s's job %s: %w", wake.ID, turnID,
			filing.Launch, ErrWakeClosed)
	case spent:
		return RunNote{}, fmt.Errorf("sandbox: wake %s for run %s's job %s: %w", wake.ID, turnID,
			filing.Launch, ErrWakesSpent)
	case full:
		return RunNote{}, fmt.Errorf("sandbox: wake %s would put run %s in meet %s: %w", wake.ID, turnID,
			filing.Meet.ID, ErrRunMeetsFull)
	}
	return item, nil
}

// holdsWake reports whether n is a wake item holding the wake named id.
func (n RunNote) holdsWake(id string) bool {
	return n.IsWake() && slices.ContainsFunc(n.Wake.Wakes, func(w SealedWake) bool { return w.ID == id })
}

// HoldsWake reports whether r's record holds the wake named id, in any item and
// whatever the run's status: filed for it, read or not, or handed back by it.
func (r PendingRun) HoldsWake(id string) bool {
	return slices.ContainsFunc(r.Steer.Notes, func(n RunNote) bool { return n.holdsWake(id) })
}

// KeepsWake reports whether r's record holds the wake named id and r did not hand
// it back ([SealedWake.HandedBack]).
func (r PendingRun) KeepsWake(id string) bool {
	return slices.ContainsFunc(r.Steer.Notes, func(n RunNote) bool {
		return n.IsWake() && slices.ContainsFunc(n.Wake.Wakes, func(w SealedWake) bool {
			return w.ID == id && w.HandedBack == nil
		})
	})
}

// keptWakes is the deliveries of the wakes r's record holds and r did not hand back
// ([PendingRun.KeepsWake]): a wake is named by its delivery's event.
func (r PendingRun) keptWakes() []uuid.UUID {
	var out []uuid.UUID
	for _, n := range r.Steer.Notes {
		if !n.IsWake() {
			continue
		}
		for _, w := range n.Wake.Wakes {
			if id, err := uuid.Parse(w.ID); err == nil && w.HandedBack == nil {
				out = append(out, id)
			}
		}
	}
	return out
}

// ReadWake reports whether a step of r, in whichever of its jobs, read the wake named
// id and r did not hand it back: r answers it, or its ending gives it back.
func (r PendingRun) ReadWake(id string) bool {
	return slices.ContainsFunc(r.Steer.Notes, func(n RunNote) bool {
		return n.WakeEnd() == types.JoinDelivered && slices.ContainsFunc(n.Wake.Wakes, func(w SealedWake) bool {
			return w.ID == id && w.HandedBack == nil
		})
	})
}

// joinable reports whether wake may join item, its job's newest wake item: one
// waiting that nothing served, no hook and no poll, with room under
// [MaxItemWakes], [MaxWakeItemBytes] and [MaxWakeItemUnits]: A READ CLAIMS EVERY
// WAKE OF ITS ITEM, so each must be shown with the rest. A wake joining an item once served
// would reach no harness: a hook serves an item once, and a poll's harness has
// admitted it as it was.
func joinable(item RunNote, wake SealedWake) bool {
	if !item.Waiting() || item.Served != "" || len(item.Serves) > 0 || len(item.Wake.Wakes) >= MaxItemWakes {
		return false
	}
	units := wake.Units
	for _, w := range item.Wake.Wakes {
		units += wakeSeparatorUnits + w.Units
	}
	return len(wake.Sealed)+item.Wake.sealedBytes() <= MaxWakeItemBytes && units <= MaxWakeItemUnits
}

// sealedBytes is what the item's seals take together, raw.
func (w *WakeItem) sealedBytes() int {
	size := 0
	for _, s := range w.Wakes {
		size += len(s.Sealed)
	}
	return size
}

// handsWhole reports whether a serve handing over wakes, how many of each wake
// item by id, hands over every wake n holds: a note or a late call's item it
// always does. A wake that joined the item after its server read it would
// otherwise be served and claimed unseen, so the item waits for a serve that
// read it whole ([NoteServe.Wakes], [HookServe.Wakes]).
func handsWhole(n RunNote, wakes map[string]int) bool {
	return !n.IsWake() || wakes[n.ID] == len(n.Wake.Wakes)
}

// briefWake is the telling of wake item held by the brief of the job r opens
// ([PendingRun.BriefWakes]), nil where it tells it not. A MEET'S ITEM ALONE, and one
// no step read: any other's delivery still runs as a turn of its own.
func (r PendingRun) briefWake(held RunNote) *RunNote {
	if !held.IsWake() || !held.Wake.Meet || held.Read != nil {
		return nil
	}
	if i := slices.IndexFunc(r.BriefWakes, func(told RunNote) bool { return told.ID == held.ID }); i >= 0 {
		return &r.BriefWakes[i]
	}
	return nil
}

// briefTells reports whether the brief of the job r opens tells held
// ([PendingRun.briefWake]).
func (r PendingRun) briefTells(held RunNote) bool { return r.briefWake(held) != nil }

// unreadWakes is every wake item of notes that no step read and the brief of the
// job opening tells not: what the write that opens it removes ([openNotes]), whose
// ending reports them ([PriorBox.Wakes]).
func unreadWakes(notes []RunNote, opening PendingRun) []RunNote {
	var out []RunNote
	for _, n := range notes {
		if n.IsWake() && n.Read == nil && !opening.briefTells(n) {
			out = append(out, n)
		}
	}
	return out
}

// HandBackWhy is why a hand-back refuses a wake ([WakeRefused]).
type HandBackWhy string

const (
	// HandBackNotHanded is a wake not filed for the job running now, THE RULE:
	// none of the record's, one filed for another job (a job before a park or
	// relaunch among them, whose delivery that let go of), or one nothing
	// served it.
	HandBackNotHanded HandBackWhy = "not_handed"

	// HandBackInAMeet is a meet's message ([WakeItem.Meet]), which its meet
	// settled as the run took it, so no turn of its own would ever run it: it is
	// answered in the meet, or the run leaves the meet.
	HandBackInAMeet HandBackWhy = "in_a_meet"

	// HandBackDeliveryGone is a message whose delivery has left the seat's
	// inbox: dropped as joined while the run worked, or run as a turn of its
	// own already. A hand-back would start no turn for it, so this run answers
	// it. The engine's to tell, from the completion ledger, before either write.
	HandBackDeliveryGone HandBackWhy = "delivery_gone"
)

// HandBackWhys is every reason a hand-back refuses a wake for.
var HandBackWhys = []HandBackWhy{HandBackNotHanded, HandBackInAMeet, HandBackDeliveryGone}

// Valid reports whether w is one this build names.
func (w HandBackWhy) Valid() bool { return slices.Contains(HandBackWhys, w) }

// WakeRefused is the wakes a hand-back refused, by id, and why: the record marks
// none of the call's handed back ([PendingStore.HandBackWakes]).
type WakeRefused struct {
	Wakes map[string]HandBackWhy
}

func (e *WakeRefused) Error() string {
	ids := slices.Sorted(maps.Keys(e.Wakes))
	said := make([]string, 0, len(ids))
	for _, id := range ids {
		said = append(said, fmt.Sprintf("%s (%s)", id, e.Wakes[id]))
	}
	return "sandbox: the hand-back refuses " + strings.Join(said, ", ")
}

// handBackPlace is where wake id sits on notes, its item and its place there,
// and why a hand-back by job launch refuses it, "" for none: THE RULE both
// [PendingStore.HandBackWakes] and [PendingRun.HandBackRefused] hold it to.
func handBackPlace(notes []RunNote, launch, id string) (item, wake int, why HandBackWhy) {
	item = slices.IndexFunc(notes, func(n RunNote) bool { return n.holdsWake(id) })
	switch {
	case item < 0 || notes[item].For != launch || notes[item].WakeEnd() == types.JoinUnread:
		return item, -1, HandBackNotHanded
	case notes[item].Wake.Meet:
		return item, -1, HandBackInAMeet
	}
	wake = slices.IndexFunc(notes[item].Wake.Wakes, func(w SealedWake) bool { return w.ID == id })
	return item, wake, ""
}

// HandBackRefused is what a hand-back of ids by job launch meets on the run as
// r holds it, nil where it would be taken: [ErrWakeClosed] for a job the run no
// longer runs or an ending decided, [*WakeRefused] naming each wake refused.
// Read ahead of [PendingStore.HandBackWakes] by a caller that records the
// hand-back elsewhere FIRST, whose write then holds the same rule live.
func (r PendingRun) HandBackRefused(launch string, ids []string) error {
	if launch == "" || len(ids) == 0 {
		return fmt.Errorf("sandbox: a hand-back on run %s names its job and a wake", r.TurnID)
	}
	if r.LaunchID != launch || !r.TakesItems() || r.Ending != nil {
		return fmt.Errorf("sandbox: a hand-back on run %s's job %s: %w", r.TurnID, launch, ErrWakeClosed)
	}
	var refused map[string]HandBackWhy
	for _, id := range ids {
		if _, _, why := handBackPlace(r.Steer.Notes, launch, id); why != "" {
			refused = withRefusal(refused, id, why)
		}
	}
	if refused != nil {
		return &WakeRefused{Wakes: refused}
	}
	return nil
}

// HandBackWakes marks every wake of ids handed back by the run's job launch.
// See the contract on [PendingStore].
//
// ONE LIVE WRITE, all or nothing, pinned to the job and [PendingRun.TakesItems]: each id
// names a wake of an item filed for that job and served to it, else nothing is
// written and [*WakeRefused] names each. A wake already handed back is left as
// it is. The answer is every item holding one of ids, as the record now holds
// it.
func (s *CoordStore) HandBackWakes(ctx context.Context, turnID, launch string, ids []string) ([]RunNote, error) {
	if launch == "" || len(ids) == 0 {
		return nil, fmt.Errorf("sandbox: a hand-back on run %s names its job and a wake", turnID)
	}
	at := s.clock()
	var (
		items   []RunNote
		refused map[string]HandBackWhy
		closed  bool
	)
	_, _, err := s.mutateLive(ctx, turnID, func(run *PendingRun) bool {
		items, refused, closed = nil, nil, false
		if run.LaunchID != launch || !run.TakesItems() {
			closed = true
			return false
		}
		notes := slices.Clone(run.Steer.Notes)
		changed := false
		for _, id := range ids {
			i, w, why := handBackPlace(notes, launch, id)
			if why != "" {
				refused = withRefusal(refused, id, why)
				continue
			}
			item := notes[i]
			section := *item.Wake
			section.Wakes = slices.Clone(section.Wakes)
			if section.Wakes[w].HandedBack == nil {
				section.Wakes[w].HandedBack = &WakeHandBack{At: at, Launch: launch}
				item.Wake = &section
				notes[i], changed = item, true
			}
		}
		if refused != nil {
			return false
		}
		for _, n := range notes {
			if slices.ContainsFunc(ids, n.holdsWake) {
				items = append(items, n)
			}
		}
		run.Steer.Notes = notes
		return changed
	})
	switch {
	case errors.Is(err, ErrRunEnding):
		return nil, fmt.Errorf("sandbox: a hand-back on run %s: %w", turnID, ErrWakeClosed)
	case err != nil:
		return nil, err
	case refused != nil:
		return nil, &WakeRefused{Wakes: refused}
	case closed || items == nil:
		return nil, fmt.Errorf("sandbox: a hand-back on run %s's job %s: %w", turnID, launch, ErrWakeClosed)
	}
	return items, nil
}

// withRefusal is refused with id refused for why.
func withRefusal(refused map[string]HandBackWhy, id string, why HandBackWhy) map[string]HandBackWhy {
	if refused == nil {
		refused = map[string]HandBackWhy{}
	}
	refused[id] = why
	return refused
}
