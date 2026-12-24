package runner

import (
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// Refused is a run whose job's CONTINUED session was refused before the model
// wrote a word ([Resume.Refused]): its provider refused the request the session
// makes (sandbox.Result.RequestRefused), its harness refused to resume it
// (sandbox.Result.ResumeRefused), two runs in a row could not start in it
// (sandbox.RunEnding.Unstarted), or it no longer fits its model's context
// (sandbox.Result.ContextExhausted).
//
// None says anything of the round's work, and a later launch of that session
// meets it again. So no launch of the turn continues it (internal/sandbox's
// passedOver) and the round is relaunched in a fresh session, ONCE whatever the
// cause: a follow-up refused again is collected (a provider's refusal ending
// the turn with its message, [Resume.RequestRefused]).
type Refused struct {
	// Cause is how the session was refused: [executorkeep.LossRequestRefused],
	// [executorkeep.LossResumeRefused], [executorkeep.LossResumeUnstarted] or
	// [executorkeep.LossContextExhausted].
	Cause executorkeep.Loss

	// Said is the provider's message, redacted; empty for any other cause.
	Said string

	// BoxKept is whether the refused job's box is still there.
	BoxKept bool
}

// Reseed is what the fresh run carrying the round on is told beside its brief.
func (r Refused) Reseed() string {
	why := "the model's provider refused every request that session made"
	switch r.Cause {
	case executorkeep.LossResumeRefused:
		why = "its harness could not resume that session"
	case executorkeep.LossResumeUnstarted:
		why = "that session could not be opened, twice in a row"
	case executorkeep.LossContextExhausted:
		why = "that session no longer fits its model's context"
	}
	return unstarted("It continued an earlier session of this conversation, and "+why+", so it did nothing. You "+
		"are in a new session", r.BoxKept)
}

// unstarted is what a fresh run is told of the one before it, which did no
// work: why, and that what earlier turns did is in its brief; and to look at
// the working tree first where that run's box was kept.
func unstarted(why string, boxKept bool) string {
	out := "## A run before you on this task could not start its work\n\n" + why +
		": what earlier turns did reaches you through this brief."
	if boxKept {
		out += " If a working tree is in front of you, read `git status`, `git diff` and `git log` first."
	}
	return out
}

// A refused round continues no session: the session is what was refused. Its
// words are the engine's own, so no fence token touches them, and no later
// brief retells them ([carried.lead]): the refused run did no work to lack.
func (r *Refused) session() string                         { return "" }
func (r *Refused) boxKept() bool                           { return r.BoxKept }
func (r *Refused) continuation(provenance.Boundary) string { return r.Reseed() }
func (r *Refused) reseed(provenance.Boundary) string       { return r.Reseed() }
func (r *Refused) tellsHeld() (id, tool string)            { return "", "" }
func (r *Refused) tellsCalled() []types.CallReturned       { return nil }
func (r *Refused) lead() *sandbox.Lead                     { return nil }
func (r *Refused) keeps() bool                             { return false }
func (r *Refused) branch() string                          { return "" }
func (r *Refused) refusal() error                          { return nil }
func (r *Refused) what() string {
	return "carrying on the round whose continued session was refused"
}

// isRefused reports whether a carried round is one a refused session cut off.
func isRefused(c carried) bool {
	_, refused := c.(*Refused)
	return refused
}
