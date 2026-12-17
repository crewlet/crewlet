package engine

import (
	"context"
	"fmt"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/workkey"
)

// ANOTHER WRITER'S REQUEST JOINS BY THE APPS ITS WRITER HOLDS (ADR-0109's
// amendment): a busy seat's wake from somebody its running turn does not work
// for joins that turn only where they hold every app the turn holds
// ([Engine.askerCovers]), as a steer note under their own name
// ([Engine.fileRequest]); one holding fewer waits for a turn of its own,
// worked with its own apps, decided before any model weighs it
// (waketriage.go). No person is asked, and nothing a model wrote takes part.

// requestNoteNamespace derives the steer note a joining request is filed as
// from its turn and wake, so a filing made again is the same note.
var requestNoteNamespace = uuid.MustParse("d573c002-a20f-466b-84a5-6e2592b2e3c4")

// stayNarrower is why a request stays, as seat_wake_left_queued says: its
// writer holds fewer apps than the turn it relates to.
const stayNarrower = "asker_narrower"

// askerCovers reports whether whom ev's own turn would work for holds every app
// run's turn holds (authz.Covers), both composed by the gate's composer
// (builtin.CeilingOfTurn): the asker as the turn ev would start, a carrier
// included ([Engine.whoAskedOf]), the turn off run's record, where one naming
// nobody holds every app. An error is UNKNOWN: the wake waits undecided.
func (e *Engine) askerCovers(ctx context.Context, handle string, run sandbox.PendingRun, ev *events.Event) (bool,
	error) {

	company := e.Company()
	if company == nil || company.Org == nil {
		return false, errNoOrg
	}
	seat := company.Org.AgentSeatByHandle(handle)
	if seat == nil {
		return false, fmt.Errorf("%w %q", errNoSuchSeat, handle)
	}
	who := e.whoAskedOf(company, handle, []*events.Event{ev}, []*events.Event{ev})
	r := turnRequesters{engine: e}
	asker, err := builtin.CeilingOfTurn(ctx, &turnctx.Turn{Seat: seat, Org: company.Org, Requester: who.requester,
		RequesterLogin: who.login, RequesterApps: who.apps, WorkingFor: who.workingFor, Senders: who.senders}, r)
	if err != nil {
		return false, fmt.Errorf("engine: compose whom %s's wake asks for: %w", handle, err)
	}
	working, err := builtin.CeilingOfTurn(ctx, &turnctx.Turn{Seat: seat, Org: company.Org,
		Requester: run.Requester, RequesterLogin: run.RequesterLogin, RequesterApps: run.RequesterApps,
		WorkingFor: run.WorkingFor}, r)
	if err != nil {
		return false, fmt.Errorf("engine: compose whom run %s works for: %w", run.TurnID, err)
	}
	return authz.Covers(asker, working), nil
}

// fileRequest files w, the request of a writer holding every app run's turn
// holds, as ONE steer note under their name (ADR-0067's seal and bounds,
// [prompts.RequestNote]), their words in their fence, read from the delivery
// on the inbox. An accepted note claims the wake there ([runSteers.took],
// [joinedRequestKey]) and binds the turn to the answer it was owed; one the
// turn holds no room for waits for the next read; past the turn's note cap it
// stays for a turn of its own.
func (e *Engine) fileRequest(ctx context.Context, handle string, run sandbox.PendingRun, w steer.Wake,
	rule routeRule, ev *events.Event, memo *routeMemo) {

	if e.runSteers.completions == nil {
		// NO NOTE IT COULD NOT CLAIM: its message would run again after it.
		memo.mark(run.LaunchID, w.ID)
		e.noteRouted(ctx, handle, run, w.ID, routeLeftQueued, rule, stayNoLedger, nil)
		return
	}
	note := steer.Note{ID: uuid.NewSHA1(requestNoteNamespace, []byte(run.TurnID+"/"+w.ID)).String(),
		Text: requestText(w), By: w.By, ByKind: w.ByKind, At: w.At}
	if owed := turn.ParseReply(w.Owes); w.Owes != "" && owed.Valid() && owed.Awaited() {
		note.Owes = owed.String()
	}
	filed, err := e.runSteers.File(ctx, run.TurnID, note)
	if err != nil {
		log.WarnContext(ctx, "seat_wake_not_filed", "seat", handle, "turn_id", run.TurnID, "note_id", note.ID,
			"error", err.Error(), "detail", "the run's record could not be reached; the next read files the "+
				"request again")
		return
	}
	switch filed.Status {
	case steer.StatusAccepted:
		if err := e.runSteers.took(ctx, handle, run.TurnID, joinedRequestKey, w); err != nil {
			log.WarnContext(ctx, "steer_wake_unclaimed", "turn_id", run.TurnID, "wake_id", w.ID,
				"error", err.Error(), "detail", "the request was filed, and the completion ledger did not "+
					"record its message worked: that message also runs as a turn of its own")
		}
		e.runSteers.seeThrough(ctx, handle, w)
		e.runSteers.handOver(ctx, handle, run.TurnID, chatlet.TakenJoined, w)
		memo.mark(run.LaunchID, w.ID)
		e.noteRouted(ctx, handle, run, w.ID, routeJoined, rule, "", nil)
		log.InfoContext(ctx, "seat_wake_request_joined", "seat", handle, "turn_id", run.TurnID,
			"job", run.LaunchID, "wake_id", w.ID, "asker", w.By, "note_id", note.ID)
	case steer.StatusFull:
		log.DebugContext(ctx, "seat_wake_request_held", "seat", handle, "turn_id", run.TurnID, "wake_id", w.ID,
			"detail", "the turn holds as many unread notes as it takes; the request waits for the next read")
	default:
		why := stayNotesSpent
		if filed.Status == steer.StatusClosed {
			why = stayRefused
		}
		memo.mark(run.LaunchID, w.ID)
		e.noteRouted(ctx, handle, run, w.ID, routeRefused, rule, why,
			fmt.Errorf("the run's record answered %s", filed.Status))
		e.tellWaiting(ctx, handle, ev, w.ID, w.ByKind == iam.ActorHuman)
	}
}

// requestText is w's note ([prompts.RequestNote]) under a fence token minted
// for it, its words cut until the note is one a note may be
// ([steer.MaxNoteRunes]), every character cut said.
func requestText(w steer.Wake) string {
	b := provenance.NewBoundary()
	for {
		text := prompts.RequestNote(w, b)
		over := utf8.RuneCountInString(text) - steer.MaxNoteRunes
		runes := []rune(w.Text)
		if over <= 0 || len(runes) == 0 {
			return text
		}
		keep := max(len(runes)-over, 0)
		w.Text, w.Cut = string(runes[:keep]), w.Cut+len(runes)-keep
	}
}

// joinedRequestKey is the completion-ledger mark of a delivery filed as its
// writer's steer note on a running turn ([skipJoinedRequest]).
func joinedRequestKey(trigger string) string {
	return workkey.Derive([]string{"wake-joined-request", trigger})
}

// joinedRequestReason is a joined request's skip reason, naming the turn.
func joinedRequestReason(turnID string) string {
	return "its writer holds every app " + runningTurn(turnID) + " works with, so it joined that turn as their " +
		"steer note: the turn's agent_turn_steered record says what became of it"
}
