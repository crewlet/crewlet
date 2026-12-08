package control

import (
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
)

// Phase is how a person's control of a seat's browser stands as its view
// shows it (the package doc's "What a view shows").
type Phase string

// The phases of a person's control.
const (
	// PhaseFree is nobody holding the browser: no live tenure, or none the
	// store's word still covers.
	PhaseFree Phase = "free"
	// PhaseTaking is a live tenure the box has not said it holds, or whose
	// relay has gone unheard.
	PhaseTaking Phase = "taking"
	// PhaseHeld is a live tenure the box says it holds, its relay heard.
	PhaseHeld Phase = "held"
)

// Phases is every phase this build shows.
func Phases() []Phase { return []Phase{PhaseFree, PhaseTaking, PhaseHeld} }

// Valid reports whether p is a phase this build shows.
func (p Phase) Valid() bool { return slices.Contains(Phases(), p) }

// View is a person's control of a seat's browser as a hub's view carries it
// between nodes: the phase, and of a live tenure its epoch, its owner, the
// person, whom no client is told, the holder's seat handle and when they took
// it, the store's instant.
type View struct {
	Phase  Phase     `json:"phase"`
	Epoch  int64     `json:"epoch"`
	Owner  uuid.UUID `json:"owner,omitzero"`
	Holder string    `json:"holder" untrusted:"name"`
	Since  time.Time `json:"since,omitzero"`
}

// View is the job's control as its hub's view shows it, heard whether the
// hub heard its relay within its silence: nil where the box has named no hold
// among what it plays, so a take reads a box that cannot hold apart from one
// not yet heard by its check-in; free while the job has read no live tenure
// or the store's word on it is spent; held where the newest state says the
// box holds the live epoch and the relay is heard; taking otherwise.
func (j *Job) View(heard bool) *View {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !slices.Contains(j.plays, browser.PlayHold) {
		return nil
	}
	t := j.live
	if j.closed || !j.read || j.unread || t == nil {
		return &View{Phase: PhaseFree}
	}
	v := &View{Phase: PhaseTaking, Epoch: t.Epoch, Owner: t.Owner.Person, Holder: t.Holder.Seat,
		Since: t.TakenAt.UTC()}
	if heard && j.boxHeld == t.Epoch {
		v.Phase = PhaseHeld
	}
	return v
}
