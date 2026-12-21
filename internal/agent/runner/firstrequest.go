package runner

import (
	"context"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/ledger"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/tools"
)

// WHETHER A CONTINUED SESSION REACHES ITS RUN'S FIRST REQUEST WHOLE. A relaunch
// tells it what it lacks and counts the rest as held, which can be gone: its
// harness may compact it before that request, and a session its job restarted
// after its brief holds only what the restart left. WHERE A HARNESS COMPACTS IS
// ITS OWN, and only the box the launch gets can say it (internal/sandbox's
// BoxPoint), so a relaunch hands the launch a telling for either
// ([keptTellings], [inPlaceTellings]), and the launch says which it handed. Each
// path's telling and its guard read ONE VALUE ([sessionHolds]): one that may
// lack what it is counted as holding is told as cut off, its guard arming no
// skill a summary may hold only in words. A thread that ever restarted holds the
// closed rounds only in a summary no listed call's value compares with
// ([sessionHolds.closedSummarized], [Runner.otherCalls]).

// firstRequest is what a relaunch knows of whether the session a path continues
// still holds, at its run's first request, what its telling counts as held.
type firstRequest struct {
	// traits is what the relaunch reads of the harness that wrote the session,
	// the only one that continues it ([SessionBasis.Traits]).
	traits sandbox.SessionTraits
	// count is what the session's harness counts it at, nil where nothing
	// counted it, and anchor what it rests on (sandbox.SessionCapture.CountAnchor).
	count  *sandbox.ResumedCount
	anchor string
}

// firstRequestOf is what basis's traits, count and anchor say of a session
// harness wrote.
func firstRequestOf(basis SessionBasis, harness string, count *sandbox.ResumedCount, anchor string) firstRequest {
	return firstRequest{traits: basis.Traits[harness], count: count, anchor: anchor}
}

// judged reports whether a box can judge f: its count has a bound
// (sandbox.ResumedCount.Bound), so the launch is handed both tellings and hands
// the held one only where its box's point proves the session whole
// (sandbox.BoxPoint.SendsWhole). Without one no point can, and it is handed the
// summarized telling alone.
func (f firstRequest) judged() bool {
	_, bounded := f.count.Bound()
	return bounded
}

// sessionHolds is what a path's tellings may count the continued session as
// holding at its run's first request: decided once per path, after its tellings
// and lead exist, and read by every telling of the path and by its guard.
type sessionHolds struct {
	// cutOff says the record holds the session may lack its job's brief: a
	// capture its harness was cut off in ([SessionBasis.MayLackBrief]), or a
	// box's copy whose job's harness is not known to have ended its own run
	// ([Runner.copyMayLackBrief]).
	cutOff bool
	// restartedInJob says the job's main thread restarted after its brief, or
	// that cannot be read (sandbox.RestartedSince): a resume hands the model
	// nothing before the restart but what it left, so the session may lack the
	// brief and the calls before it.
	restartedInJob bool
	// compacts says its harness may compact it before its first request: the
	// value of the summarized telling, whether the launch picked it
	// ([SessionDecision.Summarized]) or was handed it alone
	// ([firstRequest.judged]).
	compacts bool
	// restarted says the thread restarted before its job or in it, or that
	// cannot be read ([restartedAnywhere]): what it holds from before its
	// newest restart is that restart's summary, or nothing. It decides only how
	// the closed rounds are told ([sessionHolds.closedSummarized]), never the
	// round's calls: an earlier job's restart in this round was followed by a
	// telling of the round from its start, and one in a closed round precedes
	// every call of this one.
	restarted bool
}

// lacksBrief reports whether the session may lack its job's brief: the
// record's word, or a restart in the job.
func (h sessionHolds) lacksBrief() bool { return h.cutOff || h.restartedInJob }

// lacks reports whether the path is told as a cut-off one: every call of its
// round its point does not hold, every note the turn has read, and the leads its
// brief told.
func (h sessionHolds) lacks() bool { return h.lacksBrief() || h.compacts }

// summarized reports whether what the session holds of its work may be a
// summary, or nothing, from some point after its round's start: its harness may
// compact it before its first request, or its job restarted it. It is then told
// every call of the round from its start, every lead its record keeps, and its
// guard arms nothing.
func (h sessionHolds) summarized() bool { return h.restartedInJob || h.compacts }

// closedSummarized reports whether the session may hold the turn's closed
// rounds only in a summary's words: it may be a summary now, or its thread
// restarted, after which the telling repeated only that job's round
// ([sessionHolds.keptCalls]). A restart in an earlier turn's session counts
// too: an over-telling, the safe side.
func (h sessionHolds) closedSummarized() bool { return h.summarized() || h.restarted }

// restartedAnywhere reports whether count finds the session's thread restarted
// at some point, or cannot read whether it did (sandbox.ResumedCount.Restarted).
func restartedAnywhere(count *sandbox.ResumedCount) bool {
	newest, read := count.Restarted()
	return !read || newest != ""
}

// keptCalls is how a kept session of basis is told its round's calls, as h
// decides, in ONE EXPRESSION: where the told calls start, the reads its job's
// brief counted without listing (told first), and whether they are told as
// calls it may already show. Normally the calls after its save point, as calls
// it lacks, or may already show where [sessionHolds.lacks]; where it may be a
// summary ([sessionHolds.summarized]), every call from the round's start,
// owing none. A reading of a cut-off session is asked of these calls
// ([Runner.heldReading], [Runner.calledAfter]).
func (h sessionHolds) keptCalls(basis SessionBasis) (from *int, owed []int, mayShow bool) {
	if h.summarized() {
		return new(0), nil, true
	}
	return &basis.Through, basis.Owed, h.lacks()
}

// keptCount is the count a kept path's verdict is asked of: the capture's own
// where its harness was cut off, since the archive is then always restored over
// the box's copy; else the worse of the capture's and the box copy's (resume's),
// since a box that took the capture whole resumes its own unscrubbed copy,
// which a redaction may have made longer than the archive.
func keptCount(basis SessionBasis, resume *Resume) *sandbox.ResumedCount {
	if basis.Interrupted || resume == nil {
		return basis.Count
	}
	return basis.Count.Worse(resume.Count)
}

// keptCountAnchor is keptCount's anchor: the capture's where its count is the
// one taken, else the capture's where the copy's own record names the same, and
// "" where the two differ, which bounds nothing where a point is anchored
// (sandbox.BoxPoint.SendsWhole).
func keptCountAnchor(basis SessionBasis, resume *Resume) string {
	if basis.Interrupted || resume == nil || basis.CountAnchor == resume.CountAnchor {
		return basis.CountAnchor
	}
	return ""
}

// keptRestarted reports whether the job that made basis's capture restarted its
// session after its brief, as the capture's own count finds it against the
// restart that job's launch handed it ([Resume.BasisRestart]); true where
// either cannot be read.
func keptRestarted(basis SessionBasis, resume *Resume) bool {
	if resume == nil {
		return true
	}
	return sandbox.RestartedSince(resume.BasisRestart, basis.Count)
}

// inPlaceRestarted reports whether the job resume collected restarted the copy
// its box holds after its brief, as its collection's count finds it; true where
// either cannot be read.
func inPlaceRestarted(resume *Resume) bool {
	if resume == nil {
		return true
	}
	return sandbox.RestartedSince(resume.BasisRestart, resume.Count)
}

// unbounded logs, as executor_session_may_compact, that path's session is told
// as one that may be a summary because its count has no bound
// ([firstRequest.judged]): no box is read, and brief is the telling handed.
func (r *Runner) unbounded(ctx context.Context, f firstRequest, path, brief string) {
	var mark sandbox.CountMark
	if f.count != nil {
		mark = f.count.Mark
	}
	log.InfoContext(ctx, "executor_session_may_compact", "agent_id", r.cfg.Turn.AgentID,
		"turn_id", r.cfg.Turn.RunID, "path", path, "mark", string(mark), "anchor", f.anchor,
		"brief_tokens", f.traits.Charge.Tokens(int64(len(brief))),
		"outcome", "the count has no bound, so no box's point can prove the session whole: the "+
			"continuation is told as a cut-off one, and its guard arms no skill")
}

// keptTellings is the kept path's tellings its launch is handed
// ([firstRequest.judged]), built before the relaunch's last ask of the seat's
// budget, as every brief is: the held one ([sessionHolds]) and the one told as a
// session that may be a summary. The lead comes once the call a person approved
// is made ([keptTellings.led]).
//
// exact is told by a reading of what a cut-off session holds, where its box
// judges it ([Runner.heldReading]): as the held telling, as calls it may
// already show, minus the calls the reading finds held, with an unreported
// subagent's calls under its name. Nil where none was asked or the reading reads
// or moves no call.
type keptTellings struct {
	f            firstRequest
	holds        sessionHolds
	held, summed *keptBrief
	exact        *keptBrief
}

// keptTellings builds the kept path's tellings of basis ([Runner.keptSession]);
// nothing where basis names no kept session.
//
// THE READING IS ASKED HERE, ONCE PER PATH, never per telling, and only of a
// cut-off capture ([SessionBasis.MayLackBrief], the only kind a reading reads)
// whose box judges it ([firstRequest.judged]): a reading may be used only where
// the first request is judged to hand the model the history it read (ADR-0073).
// A restart in the capture's job is no bar: the reading counts a call only past
// the main thread's last restart, and the telling it thins keeps every word a
// session that may be a summary is told.
func (r *Runner) keptTellings(ctx context.Context, basis SessionBasis, round roundCalls, current int,
	leadHeld []toldHeld, history []ledger.Iteration, surface *tools.Surface, fresh []steer.Note,
	branch string) keptTellings {

	t := keptTellings{f: firstRequestOf(basis, basis.Harness, keptCount(basis, r.cfg.Resume),
		keptCountAnchor(basis, r.cfg.Resume)), holds: sessionHolds{cutOff: basis.MayLackBrief()}}
	t.holds.restartedInJob = keptRestarted(basis, r.cfg.Resume)
	t.holds.restarted = restartedAnywhere(basis.Count)
	if !basis.Continues() {
		return t
	}
	summarized := t.holds
	summarized.compacts = true
	t.summed = r.keptSession(basis, round, current, leadHeld, history, surface, fresh, branch, summarized, nil)
	if !t.f.judged() {
		return t
	}
	t.held = r.keptSession(basis, round, current, leadHeld, history, surface, fresh, branch, t.holds, nil)
	if basis.MayLackBrief() {
		if read := r.heldReading(ctx, basis, round, t.holds); read != nil {
			t.exact = r.keptSession(basis, round, current, leadHeld, history, surface, fresh, branch, t.holds,
				read)
		}
	}
	return t
}

// led is the kept continuation its launch is handed, led by lead and own (the
// leads its launch keeps), and the value it was decided by, which
// [Runner.sessionDecided] reads for the telling the launch says it handed: the
// held telling, WITH THE SUMMARIZED ONE BESIDE IT and the count it is judged by,
// and the exact one where a reading told it ([SessionContinuation.Exact],
// resumed by [SessionBasis.Release]), each judged by the launch on its own
// brief; or the summarized one alone. Nil where the path continues nothing.
func (t keptTellings) led(ctx context.Context, r *Runner, lead string,
	own []sandbox.Lead) (*SessionContinuation, sessionHolds, exactHolds) {

	picked, holds := t.held.led(lead, own), t.holds
	switch {
	case t.summed == nil:
		return picked, holds, exactHolds{}
	case t.held == nil:
		picked, holds.compacts = t.summed.led(lead, own), true
		r.unbounded(ctx, t.f, "kept", picked.Replaced)
		return picked, holds, exactHolds{}
	}
	summed := t.summed.led(lead, own)
	picked.Summarized = &SummarizedTelling{Brief: summed.Brief, Replaced: summed.Replaced, Told: summed.Told}
	picked.Count, picked.CountAnchor = t.f.count, t.f.anchor
	if t.exact == nil {
		return picked, holds, exactHolds{}
	}
	told := t.exact.led(lead, own)
	picked.Exact = &ExactTelling{Resumer: t.exact.basis.Release, Brief: told.Brief, Replaced: told.Replaced,
		Told: told.Told}
	return picked, holds, exactHolds{holds: holds, held: t.exact.readHeld}
}

// exactHolds is the value the exact telling was decided by ([keptTellings.led]):
// the held telling's (holds) and the calls its reading finds held (held), which
// the guard counts beside its save point's ([Runner.sessionDecided]). Zero where
// no exact telling rides beside the default.
type exactHolds struct {
	holds sessionHolds
	held  []BridgedCall
}

// inPlaceTelling is one telling of the copy a job's box holds, but for its lead
// ([Runner.inPlaceAfter], [Runner.inPlaceNotes]): what follows the lead, the
// reads of the round it counts without listing them, the leads it tells again,
// and the notes.
type inPlaceTelling struct {
	after   []string
	omitted omittedReads
	told    toldAgain
	notes   []string
}

// led is the telling's brief, led by lead.
func (t inPlaceTelling) led(lead string) string {
	brief := lead
	for _, part := range t.after {
		brief += "\n\n" + part
	}
	if len(t.notes) > 0 {
		brief += "\n\n" + strings.Join(t.notes, "\n\n")
	}
	return brief
}

// inPlaceTellings is the in-place path's tellings its launch is handed, as
// [keptTellings] is the kept path's.
type inPlaceTellings struct {
	f            firstRequest
	holds        sessionHolds
	held, summed *inPlaceTelling
}

// inPlaceTellings builds the in-place path's tellings of the copy carry
// continues in its job's box.
func (r *Runner) inPlaceTellings(carry carried, basis SessionBasis, round roundCalls,
	current int, history []ledger.Iteration, surface *tools.Surface, fresh []steer.Note) inPlaceTellings {

	t := inPlaceTellings{holds: sessionHolds{cutOff: r.copyMayLackBrief()}}
	if r.cfg.Resume != nil {
		t.f = firstRequestOf(basis, r.cfg.Resume.Run.Harness, r.cfg.Resume.Count, r.cfg.Resume.CountAnchor)
		t.holds.restartedInJob = inPlaceRestarted(r.cfg.Resume)
		t.holds.restarted = restartedAnywhere(r.cfg.Resume.Count)
	}
	build := func(holds sessionHolds) *inPlaceTelling {
		after, omitted, told := r.inPlaceAfter(carry, round, current, history, surface, holds)
		return &inPlaceTelling{after: after, omitted: omitted, told: told,
			notes: r.inPlaceNotes(carry, fresh, holds)}
	}
	if carry.session() == "" || !carry.boxKept() || !carry.keeps() {
		// NO COPY CONTINUED IN THAT BOX: one telling, of the notes alone, and
		// nothing to judge.
		t.held = build(t.holds)
		return t
	}
	summarized := t.holds
	summarized.compacts = true
	t.summed = build(summarized)
	if t.f.judged() {
		t.held = build(t.holds)
	}
	return t
}

// led is the in-place telling its launch is handed, led by lead, with the value
// its telling and guard were decided by; and the summarized one the launch hands
// in its place where its box's point does not prove it whole, nil where it is
// handed one alone ([keptTellings.led]).
func (t inPlaceTellings) led(ctx context.Context, r *Runner, lead string) (inPlaceTelling, sessionHolds,
	*inPlaceTelling) {

	if t.held != nil {
		return *t.held, t.holds, t.summed
	}
	r.unbounded(ctx, t.f, "in_place", t.summed.led(lead))
	holds := t.holds
	holds.compacts = true
	return *t.summed, holds, nil
}
