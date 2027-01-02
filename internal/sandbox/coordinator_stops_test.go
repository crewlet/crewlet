package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/provenance"
)

// THE ONE PROPERTY: a call that takes a run out of the set of things that will
// come back must tell the engine that the turn stopped.
//
// Hand-listing the safe paths was wrong each round, so the enumeration is
// derived. Every exported [Coordinator] entry point is driven once per status a
// run can hold, cleanly and then once per store call it makes with THAT CALL
// REFUSED: if the run would have come back before and not after, and the call
// did not hand the turn to the resumer, [CoordinatorOptions.Stopped] must have
// fired. Derived: the entry points ([coordinatorEntries]), the refusals
// (OBSERVED, not declared) and the starting status ([Active], every status a
// record can hold; [place] fails on one it does not know). No pair is skipped.

// entryDrive is one way of reaching a [Coordinator] entry point with a run in
// front of it.
//
// TWO HALVES, because only the second is the subject: arrange runs against the
// REAL store, so a drive can queue a result or a failure without the refusal
// under test hitting the arrangement instead of the act.
type entryDrive struct {
	name string

	// arrange is what this drive needs beyond the run itself — a finished
	// job to collect, a resumer that breaks. It runs on a run [place] has
	// already put into the status under test, before the refusing store is
	// installed and before the row is snapshotted. Nil where the drive
	// needs nothing of its own.
	arrange func(t *testing.T, rig *coordRig)

	// call is the entry point, reached with one store call refused.
	call func(t *testing.T, rig *coordRig)
}

// heldAsked has t1's job ask a person, as one held open does.
func heldAsked(t *testing.T, rig *coordRig) {
	run, _, _ := rig.pending.Get(t.Context(), "t1")
	if _, err := rig.pending.RecordAsk(t.Context(), "t1", run.LaunchID, whichBranch()); err != nil {
		t.Logf("RecordAsk: %v", err)
	}
}

// heldPut is [heldAsked] with the question put to its audience.
func heldPut(t *testing.T, rig *coordRig) {
	heldAsked(t, rig)
	run, _, _ := rig.pending.Get(t.Context(), "t1")
	if err := rig.coordinator.PutHeld(t.Context(), "t1", run.LaunchID); err != nil {
		t.Logf("PutHeld: %v", err)
	}
}

// answersHeld is a reply to t1 read off its seat's held inbox.
func answersHeld(t *testing.T, rig *coordRig) {
	if _, err := rig.coordinator.AnswerHeldReply(t.Context(), "swe",
		chatReply(answerOnTheDM, "the release branch", nil)); err != nil {
		t.Logf("AnswerHeldReply: %v", err)
	}
}

// putsHeld puts t1's question while it is held, and holds the put, landed or
// not, to its one invariant: never marked put without its announcement out, or
// the person is never asked.
func putsHeld(t *testing.T, rig *coordRig) {
	run, _, _ := rig.pending.Get(t.Context(), "t1")
	if err := rig.coordinator.PutHeld(t.Context(), "t1", run.LaunchID); err != nil {
		t.Logf("PutHeld: %v", err)
	}
	after, found, err := rig.pending.Get(t.Context(), "t1")
	if err == nil && found && after.JobHold().Put && len(rig.heldQuestions()) == 0 {
		t.Errorf("the question was marked put with nothing announced: %+v", after.JobHold())
	}
}

// coordinatorEntries is EVERY exported [Coordinator] method, with the drives
// that put a run in front of it.
//
// A ROSTER, held both ways by [TestEveryCoordinatorEntryPointIsDriven]: a new
// method fails until its drive is written, as does an entry naming a missing one.
// A DRIVE VARIES WHAT IS AROUND THE RUN, NEVER ITS STATUS ([place]'s dimension).
// A one-line drive for a method that cannot move a run proves the property
// trivially; an exemption list would be a second place to state the judgement,
// and a wrong exemption is invisible where a trivial drive is visible.
// Concurrency is not simulated: every failure is a store REFUSAL, never a second
// party on the row; the losing half of a race has its own case
// ([TestASettleSomebodyElseEndedReportsNoStop]).
var coordinatorEntries = map[string][]entryDrive{
	"OnEvent": {{
		name:    "a completion routed by type",
		arrange: jobFinished,
		call: func(t *testing.T, rig *coordRig) {
			payload, _ := rig.completion("t1")
			ev := events.New(payload, events.TraceContext{})
			if err := rig.coordinator.OnEvent(t.Context(), ev); err != nil {
				t.Logf("OnEvent: %v", err)
			}
		},
	}},
	"OnPassesOver": {{
		name:    "the end of a job's passes announced",
		arrange: jobFinished,
		call: func(t *testing.T, rig *coordRig) {
			run := rig.get("t1")
			if err := rig.coordinator.OnPassesOver(t.Context(), types.ExecutorPassesOver{
				Agent: run.AgentID, AgentHandle: run.AgentHandle, TurnID: "t1", LaunchID: run.LaunchID,
				Over: string(PassDone),
			}, nil); err != nil {
				t.Logf("OnPassesOver: %v", err)
			}
		},
	}},
	"OnStarted": {{
		name: "a start event, redelivered or not",
		call: func(t *testing.T, rig *coordRig) {
			if err := rig.coordinator.OnStarted(t.Context(), types.ExecutorLaunched{
				AgentHandle: "swe", TurnID: "t1",
			}); err != nil {
				t.Logf("OnStarted: %v", err)
			}
		},
	}},
	"OnCompleted": {
		{
			name:    "a job that finished",
			arrange: jobFinished,
			call:    completes,
		},
		{
			name:    "a job that asks a person a question",
			arrange: jobAsks,
			call:    completes,
		},
		{
			name:    "a job whose box cannot be read back",
			arrange: collectFails,
			call:    completes,
		},
		{
			name:    "a job whose resume fails",
			arrange: resumeFails,
			call:    completes,
		},
		{
			name:    "a job whose resume broke after writing outside the engine",
			arrange: resumeAbandoned,
			call:    completes,
		},
		{
			name:    "a row carrying no suspended conversation",
			arrange: noConversation,
			call:    completes,
		},
		{
			name:    "a settle whose record cannot be read back",
			arrange: jobFinished,
			call:    completesUnreadable,
		},
	},
	"TryResumeFromAnswer": {{
		name: "a person's reply on the run's own conversation",
		call: func(t *testing.T, rig *coordRig) {
			if _, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe",
				chatReply(answerOnTheDM, "the release branch", nil)); err != nil {
				t.Logf("TryResumeFromAnswer: %v", err)
			}
		},
	}},
	"AnswerHeldReply": {
		{
			// A HELD RUN'S PUT QUESTION alone takes it: any other run reads the
			// reply as no answer, and a refused write leaves it to the next read.
			name: "a reply on the run's own conversation, read off a busy seat's held inbox",
			call: answersHeld,
		},
		{
			// THE QUESTION PUT while the run is held, so the record is the held
			// answer's own: recorded on the running job, or left to the next read.
			name:    "a reply to a held run's put question",
			arrange: heldPut,
			call:    answersHeld,
		},
	},
	"PutHeld": {
		{
			// THE QUESTION A HELD RUN ASKED, put to its audience: the claim and
			// the mark are the run's only writes, and a refused one leaves the
			// question to put at the next report.
			name:    "a question asked while the run is held",
			arrange: heldAsked,
			call:    putsHeld,
		},
		{
			// CLAIMED BY AN ENGINE THAT STOPPED before its mark: finished here, or
			// left to put again.
			name: "a question whose put another engine claimed",
			arrange: func(t *testing.T, rig *coordRig) {
				heldAsked(t, rig)
				run, _, _ := rig.pending.Get(t.Context(), "t1")
				if _, err := rig.pending.ClaimPut(t.Context(), "t1", run.LaunchID); err != nil {
					t.Logf("ClaimPut: %v", err)
				}
			},
			call: putsHeld,
		},
	},
	"HeldAnswer": {{
		// A READ OF THE ROW IT IS HANDED, writing nothing: it cannot move a run.
		name: "the answer a held run was given, opened for its hold to say",
		call: func(t *testing.T, rig *coordRig) {
			run, _, _ := rig.pending.Get(t.Context(), "t1")
			if _, err := rig.coordinator.HeldAnswer(run); err != nil {
				t.Logf("HeldAnswer: %v", err)
			}
		},
	}},
	"HoldBox": {{
		// THIS NODE'S MEMORY OF WHO WRITES IN THE BOX, no store read or
		// written: it cannot move a run.
		name: "a poll holding the run's box for its refresh",
		call: func(t *testing.T, rig *coordRig) {
			run, _, _ := rig.pending.Get(t.Context(), "t1")
			release, ok := rig.coordinator.HoldBox(run.SandboxID)
			if !ok {
				t.Fatalf("the box %q is held though nothing writes in it", run.SandboxID)
			}
			release()
		},
	}},
	"AnswerByTurn": {
		{
			name: "a person's answer naming the run by its turn",
			call: answersByTurn,
		},
		{
			name:    "an answer by turn whose resume fails",
			arrange: func(_ *testing.T, rig *coordRig) { rig.resumer.failWith(errors.New("the node lost the seat")) },
			call:    answersByTurn,
		},
		{
			name: "an answer by turn whose resume broke after writing outside the engine",
			arrange: func(_ *testing.T, rig *coordRig) {
				rig.resumer.failWith(fmt.Errorf("%w: the reviewer's provider went away", ErrResumeAbandoned))
			},
			call: answersByTurn,
		},
	},
	"OnAnswerGiven": {
		{
			name: "a person's answer arriving on the seat's control topic",
			call: answersOnControl,
		},
		{
			name:    "an answer on the control topic whose resume fails",
			arrange: func(_ *testing.T, rig *coordRig) { rig.resumer.failWith(errors.New("the node lost the seat")) },
			call:    answersOnControl,
		},
	},
	"OnWaitOver": {
		{
			name:    "the engine's wake for a run parked on its own call",
			arrange: parkedOnItsOwnCall,
			call:    wakesOnControl,
		},
		{
			name: "a wake whose carrying on fails",
			arrange: func(t *testing.T, rig *coordRig) {
				parkedOnItsOwnCall(t, rig)
				rig.resumer.failWith(errors.New("the node lost the seat"))
			},
			call: wakesOnControl,
		},
	},
	"Launch": {{
		name: "a relaunch on the run's own turn",
		call: func(t *testing.T, rig *coordRig) {
			if _, err := rig.coordinator.Launch(t.Context(), rig.manager, launchReq("t1")); err != nil {
				t.Logf("Launch: %v", err)
			}
		},
	}},
	"ContinuedCapture": {{
		// IT ENDS NOTHING: it reads the run's record — waiting a moment for
		// the capture of the job a relaunch follows to be kept — and the
		// turn's row on the executor log, and answers which kept session the
		// relaunch continues, writing nothing. Asked with a restore to read,
		// so the drive reaches the run's record rather than answering that
		// this node continues nothing.
		name:    "a relaunch asking which kept session it continues",
		arrange: func(_ *testing.T, rig *coordRig) { rig.coordinator.restore = &keptRestore{} },
		call: func(t *testing.T, rig *coordRig) {
			if _, why := rig.coordinator.ContinuedCapture(t.Context(), "t1", fakeRestorer{}); why != "" {
				t.Logf("ContinuedCapture: %s", why)
			}
		},
	}},
	"HoldingsOf": {{
		// IT ENDS NOTHING: it reads the run's record and the turn's row on
		// the executor log, hands the runner it is given an opener of the
		// kept session's object, and answers what that session holds of the
		// round's calls, writing nothing. Asked with a restore to read, so
		// the drive reaches the run's record rather than answering that this
		// node continues nothing.
		name:    "a relaunch asking what the kept session it continues holds of its round's calls",
		arrange: func(_ *testing.T, rig *coordRig) { rig.coordinator.restore = &keptRestore{} },
		call: func(t *testing.T, rig *coordRig) {
			run, _, _ := rig.pending.Get(t.Context(), "t1")
			if _, err := rig.coordinator.HoldingsOf(t.Context(), "t1", run.LaunchSeq, 1,
				askingAbout("toolu_01a"), &holdingsSpy{}); err != nil {
				t.Logf("HoldingsOf: %v", err)
			}
		},
	}},
	"FailRun": {{
		name: "a suspension that never reached the row",
		call: func(t *testing.T, rig *coordRig) {
			if _, err := rig.coordinator.FailRun(t.Context(), "swe", "t1", rig.get("t1").LaunchID, Fence{}, time.Time{},
				types.ExecutorFailureSuspensionUnrecorded,
				"the suspended conversation could not be written"); err != nil {
				t.Logf("FailRun: %v", err)
			}
		},
	}},
	"RecoverSeat": {
		{
			name: "a seat claimed by a new owner",
			call: recovers,
		},
		{
			name:    "a seat claimed by a new owner whose parked run no build will resume",
			arrange: judgedUnresumable,
			call:    recovers,
		},
	},
	"SettleParked": {
		{
			name: "a pickup pass over the seat's parked runs",
			call: settlesParked,
		},
		{
			name:    "a pickup pass that ends a parked run no build will resume",
			arrange: judgedUnresumable,
			call:    settlesParked,
		},
	},
	"StopSeat": {
		{
			name: "a person's pause asking the seat's running work to stop",
			call: stopsTheSeat,
		},
		{
			name:    "a stop that finds the job's spend to read back",
			arrange: jobFinished,
			call:    stopsTheSeat,
		},
		{
			name:    "a stop whose box cannot be read back",
			arrange: collectFails,
			call:    stopsTheSeat,
		},
	},
	"EndHosted": {
		// IT ENDS THE JOB, NEVER THE RUN: the row says that its job, or its harness's passes, was
		// cut, and stays for whoever holds the seat to collect.
		{
			name: "the stop of the node the run's job works on",
			call: endsHosted(HostedJob{AtWork: true}),
		},
		{
			name: "the stop of a node whose job was to end anyway",
			call: endsHosted(HostedJob{AtWork: true, Ending: true}),
		},
	},
	"RetireSeat": {{
		name: "the runs of a seat that left the company",
		call: func(t *testing.T, rig *coordRig) {
			if _, err := rig.coordinator.RetireSeat(t.Context(), sweSeat(), "swe", "node-a:1", 3); err != nil {
				t.Logf("RetireSeat: %v", err)
			}
		},
	}},
	"ReadHostedBox": {{
		// IT ENDS NOTHING: it reads, for the node collecting the run, the
		// box this node hosts — and pauses it where a collection would —
		// so whatever becomes of the run is the asker's to say.
		name:    "a peer's collection of a box on this node's host",
		arrange: jobFinished,
		call: func(t *testing.T, rig *coordRig) {
			run, _, _ := rig.pending.Get(t.Context(), "t1")
			if _, _, err := rig.coordinator.ReadHostedBox(t.Context(), "t1", run.LaunchID,
				run.SandboxID, BoxReadCollect, false); err != nil {
				t.Logf("ReadHostedBox: %v", err)
			}
		},
	}},
	"KeepUnclaimed": {{
		// IT ENDS NOTHING: it keeps what the job came to beside the run's row and puts its box
		// to sleep, and leaves the run as running and unclaimed as it was, its completion's to claim.
		name: "a finished job nobody comes for, kept by the node its box is on",
		arrange: func(t *testing.T, rig *coordRig) {
			jobFinished(t, rig)
			// THE NODE THAT HOLDS THE SEAT, which alone may read a job whose record doesn't
			// say that its harness connected its bridge ([Coordinator.unclaimed]).
			rig.coordinator.node = nodeOf(rigLease.Owner)
		},
		call: func(t *testing.T, rig *coordRig) {
			run, _, _ := rig.pending.Get(t.Context(), "t1")
			rig.coordinator.KeepUnclaimed(run)
			rig.coordinator.inflight.Wait()
		},
	}},
	"RecordHanded": {{
		// IT ENDS NOTHING: it records a token the poll's refresh is about to
		// write into the run's box in the sealed set beside the job's row,
		// and writes nothing of the row itself — a job the row no longer
		// holds running is answered as one, its token written nowhere, and
		// whatever becomes of the run is the poll's to say as it always does.
		name: "a token the poll renews in the run's box, recorded before it is written",
		call: func(t *testing.T, rig *coordRig) {
			run, _, _ := rig.pending.Get(t.Context(), "t1")
			if err := rig.coordinator.RecordHanded(t.Context(), run, "a-token-the-poll-renewed",
				rig.now.Add(15*time.Minute)); err != nil {
				t.Logf("RecordHanded: %v", err)
			}
		},
	}},
	"OweEnd": {{
		// IT ENDS NOTHING: it writes onto the run's record the end its turn
		// owes the executor log, which the run's own ending records before
		// its delete — so whatever ends the run says so as it always does.
		name: "the end a turn's frame decided, owed on its run's record",
		call: func(t *testing.T, rig *coordRig) {
			if _, err := rig.coordinator.OweEnd(t.Context(), "t1",
				executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted}, EndFacts{}); err != nil {
				t.Logf("OweEnd: %v", err)
			}
		},
	}},
	"EndTurn": {{
		// IT ENDS NOTHING: it records a turn's end for a frame that found no
		// run's record to owe it on — on the executor log where the record
		// is gone, and owed on the record where it is there after all, for
		// the run's own ending to record — and deletes nothing.
		name: "the end of a turn whose frame found no run's record",
		call: func(t *testing.T, rig *coordRig) {
			if err := rig.coordinator.EndTurn(t.Context(), TurnEnd{Handle: "swe", TurnID: "t1",
				Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted}}); err != nil {
				t.Logf("EndTurn: %v", err)
			}
		},
	}},
	"Park": {{
		name: "a launched turn parking on its job",
		call: func(t *testing.T, rig *coordRig) {
			end, cause := rig.coordinator.Park(t.Context(), parkOf(t, rig, &[]parkedLate{}))
			t.Logf("Park: %s, %v", end, cause)
			rig.fireRetries()
		},
	}},
	"LastParks": {{
		name: "a seat let go with a park its store refused",
		call: func(t *testing.T, rig *coordRig) {
			park := parkOf(t, rig, &[]parkedLate{})
			store := rig.coordinator.pending
			rig.coordinator.pending = &parkAnswers{PendingStore: store, silent: true}
			rig.coordinator.Park(t.Context(), park)
			rig.coordinator.pending = store
			rig.coordinator.LastParks(t.Context(), "swe")
		},
	}},
	"ReleaseSeat": {{
		name: "a seat handed on, whose runs are its successor's",
		call: func(_ *testing.T, rig *coordRig) { rig.coordinator.ReleaseSeat("swe") },
	}},
	"SeatRuns": {{
		name: "the screening's two answers",
		call: func(_ *testing.T, rig *coordRig) { rig.coordinator.SeatRuns("swe") },
	}},
	"WaitsInMeet": {{
		name: "whether the router reads on with no run at work",
		call: func(_ *testing.T, rig *coordRig) { rig.coordinator.WaitsInMeet("swe") },
	}},
	"SeatHeldBySandbox": {{
		name: "the busy half of it",
		call: func(_ *testing.T, rig *coordRig) { rig.coordinator.SeatHeldBySandbox("swe") },
	}},
	"ResumesBlocked": {
		// IT ENDS NOTHING: it reads this node's memory of the runs whose
		// last resume failed on a condition only an operator clears, asks
		// the lease seam whether this node still holds each one's seat
		// under the lease its attempt was taken with, and forgets, in that
		// memory alone, one it no longer does. It asks the store nothing
		// and writes nothing to it, so whatever becomes of the run is the
		// next completion's or recovery's to say. Driven with the run
		// remembered both ways, so the count and the letting go are each
		// reached.
		{
			name:    "the alarm's reading of a run waiting for the operator, its seat held",
			arrange: blockedUnder(rigLease),
			call:    readsBlocked,
		},
		{
			name:    "the alarm's reading of a run remembered under a lease this node no longer holds",
			arrange: blockedUnder(Fence{Owner: "node-a:1", Epoch: rigLease.Epoch - 1}),
			call:    readsBlocked,
		},
	},
	"EndingsStuck": {{
		// IT ENDS NOTHING: it reads this node's memory of the tries at the endings it
		// keeps, and asks the lease seam whether the node still holds each one's seat.
		name: "the alarm's reading of a run whose ending failed for ten minutes",
		arrange: func(_ *testing.T, rig *coordRig) {
			rig.coordinator.mu.Lock()
			defer rig.coordinator.mu.Unlock()
			rig.coordinator.retries["t1"] = &answerRetry{handle: "swe",
				stuck: endingSeries{since: rig.now.Add(-EndingStuckAfter), last: "refused", owed: true}}
			rig.coordinator.oweLocked("swe", "t1")
		},
		call: func(t *testing.T, rig *coordRig) { t.Logf("EndingsStuck: %+v", rig.coordinator.EndingsStuck()) },
	}},
	"LaunchStopped": {{
		// IT ENDS NOTHING: it hands the frame launching a run the stop
		// decided on it — already ended by the stop's own ending — and
		// forgets it.
		name: "the launching frame taking the stop that ended its run",
		call: func(_ *testing.T, rig *coordRig) { rig.coordinator.LaunchStopped("t1") },
	}},
	"HoldSeat": {{
		name: "a delivery that reached a seat this node counts as held",
		call: func(t *testing.T, rig *coordRig) { rig.coordinator.HoldSeat(t.Context(), "swe") },
	}},
	"HandBack": {{
		// IT ENDS NOTHING: it hands mail back on the seat's inbox, and reads
		// and writes no run's row.
		name: "the engine handing back what the seat put off",
		call: func(t *testing.T, rig *coordRig) { _, _ = rig.coordinator.HandBack(t.Context(), "swe", AnyRunKey) },
	}},
	"AwaitRuns": {{
		// IT ENDS NOTHING: it holds the inbox and lists the seat's runs until the store
		// answers, then hands mail back, and writes no run's row.
		name: "the seat's mail waiting until its runs can be read",
		call: func(t *testing.T, rig *coordRig) {
			rig.coordinator.AwaitRuns(t.Context(), "swe", coord.ErrUnavailable)
			rig.fireRetries()
		},
	}},
	"AwaitsRuns": {{
		name: "whether the seat's mail waits for its runs to be read",
		call: func(t *testing.T, rig *coordRig) { rig.coordinator.AwaitsRuns(t.Context(), "swe") },
	}},
	"RunsRead": {{
		// IT ENDS NOTHING: a wait in memory is forgotten.
		name: "a delivery decided on the seat's runs",
		call: func(t *testing.T, rig *coordRig) { rig.coordinator.RunsRead(t.Context(), "swe") },
	}},
	"AwaitMeet": {{
		// IT ENDS NOTHING: it asks what it was given until that is answered, then hands mail
		// back, and writes no run's row.
		name: "a meet's messages waiting until what decides them can be read",
		call: func(t *testing.T, rig *coordRig) {
			rig.coordinator.AwaitMeet(t.Context(), "swe", uuid.New(),
				func(context.Context) error { return nil }, coord.ErrUnavailable)
			rig.fireRetries()
		},
	}},
	"AwaitsMeet": {{
		name: "whether a meet's messages wait for what decides them to be read",
		call: func(t *testing.T, rig *coordRig) { rig.coordinator.AwaitsMeet("swe", uuid.New()) },
	}},
	"WaitingMeets": {{
		name: "which meets' messages a reader of the inbox can't see",
		call: func(t *testing.T, rig *coordRig) { rig.coordinator.WaitingMeets("swe") },
	}},
	"MeetRead": {{
		// IT ENDS NOTHING: a wait in memory is forgotten.
		name: "a meet's message decided",
		call: func(t *testing.T, rig *coordRig) { rig.coordinator.MeetRead(t.Context(), "swe", uuid.New()) },
	}},
	"HandBackFrom": {{
		// IT ENDS NOTHING: it recounts the seat from the store and hands mail back
		// on its inbox, and writes no run's row.
		name: "the engine handing back what waits on a run that gave a message back",
		call: func(t *testing.T, rig *coordRig) { _, _ = rig.coordinator.HandBackFrom(t.Context(), "swe", "t1") },
	}},
	"OnlySaves": {{
		name: "a reading of whether the run's end waits for its session alone",
		call: func(t *testing.T, rig *coordRig) { t.Logf("OnlySaves: %v", rig.coordinator.OnlySaves("t1")) },
	}},
	"KeyBusy": {{
		name: "whether a run still holds the key a delivery would wait aside under",
		call: func(t *testing.T, rig *coordRig) { _, _ = rig.coordinator.KeyBusy(t.Context(), "swe", RunKey("t1")) },
	}},
	"ClaimMeet": {{
		// IT ENDS NOTHING: a meet's claim reserves a slot in the
		// coordinator's memory, and reads and writes no run's row.
		name: "a meet's call claiming one of the seat's slots",
		call: func(t *testing.T, rig *coordRig) { _, _ = rig.coordinator.ClaimMeet(t.Context(), meetAsk("c-meet")) },
	}},
	"BindMeetClaim": {{
		// IT ENDS NOTHING: the bind names the turn the start runs, in memory.
		name: "a meet's start binding its claim to its turn",
		call: func(t *testing.T, rig *coordRig) {
			id, err := rig.coordinator.ClaimMeet(t.Context(), meetAsk("c-meet"))
			if err != nil {
				return
			}
			if release, err := rig.coordinator.BindMeetClaim(id, "t-meet"); err == nil {
				release()
			}
		},
	}},
	"LendMeetClaim": {{
		// IT ENDS NOTHING: a slot is reserved for a parked run's next job, in memory.
		name: "a meet's call claiming a slot for a run that waits for a person",
		call: func(t *testing.T, rig *coordRig) {
			run := PendingRun{TurnID: "t-parked", AgentHandle: "swe", ConversationKey: "c-parked"}
			if id, err := rig.coordinator.LendMeetClaim(run, uuid.New()); err == nil {
				rig.coordinator.ReleaseMeetClaim(id)
			}
		},
	}},
	"MayCarryOn": {{
		name: "whether a parked run gets a slot of its seat now",
		call: func(_ *testing.T, rig *coordRig) {
			_ = rig.coordinator.MayCarryOn(PendingRun{TurnID: "t-parked", AgentHandle: "swe"})
		},
	}},
	"ReleaseMeetClaim": {{
		// IT ENDS NOTHING: an unbound claim is given back in memory.
		name: "a call giving back a claim no start bound",
		call: func(t *testing.T, rig *coordRig) {
			if id, err := rig.coordinator.ClaimMeet(t.Context(), meetAsk("c-meet")); err == nil {
				rig.coordinator.ReleaseMeetClaim(id)
			}
		},
	}},
	"Detach": {{
		// IT ENDS NOTHING of its own: it runs the function under the
		// coordinator's lifetime, and a started turn reaches its run as any
		// turn does, through its launch.
		name: "a meet's started turn run under the coordinator's lifetime",
		call: func(_ *testing.T, rig *coordRig) { rig.coordinator.Detach(func(context.Context) {}) },
	}},
	"SeatCount": {{
		name: "the seat's counts against its cap",
		call: func(_ *testing.T, rig *coordRig) { rig.coordinator.SeatCount("swe") },
	}},
	"HeldBeside": {{
		name: "the runs a launch starts beside",
		call: func(_ *testing.T, rig *coordRig) { rig.coordinator.HeldBeside("swe", "t9") },
	}},
	"ReadsNotes": {{
		name: "whether a harness takes another run's message, reading no row",
		call: func(_ *testing.T, rig *coordRig) { rig.coordinator.ReadsNotes("claude-code") },
	}},
	"ConversationBusy": {{
		name: "whether a run works a delivery's conversation, reading the seat's rows",
		call: func(t *testing.T, rig *coordRig) { _, _ = rig.coordinator.ConversationBusy(t.Context(), "swe", "c") },
	}},
	"FinishingOn": {{
		name: "a read of what keeps a conversation busy, which ends nothing",
		call: func(t *testing.T, rig *coordRig) {
			run, _, _ := rig.pending.Get(t.Context(), "t1")
			_, _ = rig.coordinator.FinishingOn("swe", run.ConversationKey, []PendingRun{run})
		},
	}},
	"Readmit": {{
		name: "a signal that a seat's conditions may have cleared",
		call: func(_ *testing.T, rig *coordRig) {
			rig.coordinator.Readmit("paused", "swe")
			rig.fireRetries()
		},
	}},
	"SaveRunning": {{
		// IT ENDS NOTHING: a save's stamp is a place on the row its license
		// grants only a running job, and what came of it moves no status; what
		// becomes of the run is its poll's to say.
		name: "a running box the poll offers for a save of its session",
		call: func(t *testing.T, rig *coordRig) {
			run, _, _ := rig.pending.Get(t.Context(), "t1")
			rig.coordinator.SaveRunning(t.Context(), run, rig.runner)
		},
	}},
	"SavedMemoryDir": {{
		name: "a launch asking where its harness's notes are saved while it works",
		call: func(_ *testing.T, rig *coordRig) { rig.coordinator.SavedMemoryDir("claude-code") },
	}},
	"SaveMemory": {{
		// IT ENDS NOTHING: a save writes its seat's memory and never the row, and one
		// declined or failed leaves the notes to the run's end.
		name:    "a box saving the notes its job changed",
		arrange: savesMemory,
		call: func(t *testing.T, rig *coordRig) {
			run, _, _ := rig.pending.Get(t.Context(), "t1")
			if _, err := rig.coordinator.SaveMemory(t.Context(), "t1", run.LaunchID, MemorySave{
				Files: []MemorySent{{Path: "notes/a.md", Content: "a"}}}); err != nil {
				t.Logf("SaveMemory: %v", err)
			}
		},
	}},
	"LeavePeerReads": {{
		// IT ENDS NOTHING: a read it cuts is one this node could not ask.
		name: "a draining node waiting for no peer's read",
		call: func(_ *testing.T, rig *coordRig) { rig.coordinator.LeavePeerReads() },
	}},
	"SaveHosted": {{
		// IT ENDS NOTHING: a drain's save is a save as an offered one is, of a
		// job the drain leaves running.
		name: "a draining node saving its Direct jobs' sessions",
		call: func(t *testing.T, rig *coordRig) {
			rig.coordinator.SaveHosted(t.Context())
		},
	}},
	"BoxBudget": {{
		name: "the budget the waiter recounts",
		call: func(_ *testing.T, rig *coordRig) { rig.coordinator.BoxBudget() },
	}},
	"RoomWaits": {{
		name: "the launches and agents waiting for room on the node, read for an alarm",
		call: func(_ *testing.T, rig *coordRig) { rig.coordinator.RoomWaits() },
	}},
	"PodWaits": {{
		name: "the agents waiting for room in their boxes' namespace, read for an alarm",
		call: func(_ *testing.T, rig *coordRig) { rig.coordinator.PodWaits() },
	}},
	"ClaimRoom": {{
		// IT ENDS NOTHING: a turn's room is held in the coordinator's memory, and a
		// turn refused it waits on the seat's inbox.
		name:    "a turn about to start asking for its run's room",
		arrange: func(_ *testing.T, rig *coordRig) { rig.coordinator.boxBudget = NewBoxBudget(memoryRoom(4), nil) },
		call: func(t *testing.T, rig *coordRig) {
			claim, _, _ := rig.coordinator.ClaimRoom(t.Context(),
				RoomAsk{Handle: "swe", Wakes: []string{"w1"}, Needs: hostRoom(4)})
			claim.Release()
		},
	}},
	"RoomNow": {{
		// IT ENDS NOTHING, as ClaimRoom does not: refused, the turn is its caller's to
		// answer for.
		name:    "a meet's turn asking for its run's room",
		arrange: func(_ *testing.T, rig *coordRig) { rig.coordinator.boxBudget = NewBoxBudget(memoryRoom(4), nil) },
		call: func(t *testing.T, rig *coordRig) {
			claim, _ := rig.coordinator.RoomNow(t.Context(), "swe", "t-meet", hostRoom(4))
			claim.Release()
		},
	}},
	"LetRoomGo": {{
		name: "a meet's start giving its room back before it waits for one of the node's turns",
		call: func(_ *testing.T, rig *coordRig) { rig.coordinator.LetRoomGo("t1") },
	}},
	"HasRoom": {{
		name:    "whether a turn of the seat would be given room",
		arrange: func(_ *testing.T, rig *coordRig) { rig.coordinator.boxBudget = NewBoxBudget(memoryRoom(4), nil) },
		call: func(t *testing.T, rig *coordRig) {
			_, _ = rig.coordinator.HasRoom(t.Context(), "swe", "", hostRoom(4))
		},
	}},
	"LeaveRoomLine": {{
		name: "mail of the seat that waits for room no more",
		call: func(_ *testing.T, rig *coordRig) { rig.coordinator.LeaveRoomLine("swe", []string{"w1"}) },
	}},
	"BoxPass": {{
		// A recount reads the rows it is handed and moves none of them.
		name:    "a pass recounting what this run's box holds",
		arrange: func(_ *testing.T, rig *coordRig) { rig.coordinator.boxBudget = NewBoxBudget(memoryRoom(4), nil) },
		call: func(t *testing.T, rig *coordRig) {
			run, _, _ := rig.pending.Get(t.Context(), "t1")
			run.BoxRoom = memoryRoom(4)
			budget := rig.coordinator.BoxBudget()
			rig.coordinator.BoxPass(t.Context(), budget.Mark(), []PendingRun{run})
		},
	}},
	"Manager": {{
		name: "the manager a caller mints a box through",
		call: func(_ *testing.T, rig *coordRig) { rig.coordinator.Manager() },
	}},
	"Retire": {{
		name: "a cell of an earlier process, back for the boxes it left, whose runs the poll reads",
		call: func(_ *testing.T, rig *coordRig) {
			rig.coordinator.Retire(map[Placement]Provider{Direct: NewFakeProvider()})
		},
	}},
	"SetManager": {{
		name: "a live reload of providers.sandbox",
		call: func(_ *testing.T, rig *coordRig) { rig.coordinator.SetManager(rig.manager) },
	}},
	"Stop": {{
		name: "a node shutting down, whose recorded answers its successor drives",
		call: func(_ *testing.T, rig *coordRig) { rig.coordinator.Stop() },
	}},
	// THE KEPT-BOX WATCH ENDS NOTHING: a kept box is a settled run's, whose
	// record is gone, and the watch reads only the kept boxes' records and the log.
	"KeepsBox": {{
		name: "a host's sweep asking whether a box it found is kept",
		call: func(t *testing.T, rig *coordRig) {
			run, _, _ := rig.pending.Get(t.Context(), "t1")
			_, _ = rig.coordinator.KeepsBox(t.Context(), rig.coordinator.Manager(),
				HostBox{SandboxID: run.SandboxID, TurnID: run.TurnID}, run)
		},
	}},
	// IT KEEPS A SETTLED RUN'S BOX AND ENDS NO RUN: every step of the ending but that is the holder's.
	"KeepHosted": {{
		name:    "a host's pass over the runs of seats other nodes hold",
		arrange: func(_ *testing.T, rig *coordRig) { rig.coordinator.lease = notLeased },
		call: func(t *testing.T, rig *coordRig) {
			if runs, err := rig.pending.ListActive(t.Context()); err == nil {
				rig.coordinator.KeepHosted(t.Context(), runs, true)
			}
		},
	}},
	"KeptBoxOf": {{
		name: "a next turn's launch reading the box its last turn left",
		call: func(t *testing.T, rig *coordRig) {
			_, _, _ = rig.coordinator.KeptBoxOf(t.Context(), "t1", "", HomeReader{})
		},
	}},
	// THE LAUNCH'S OWN ASK of another node: it reads no run, and ends with its launch.
	"WhileAsking": {{
		name: "a next turn's launch asking another node for the box its last turn left",
		call: func(t *testing.T, rig *coordRig) {
			_ = rig.coordinator.WhileAsking(t.Context(), HomeReader{}, func(context.Context, *HeldWait) {})
		},
	}},
	// A read of the log moves no run, so neither drive can stop one: the
	// property holds trivially, sealing off or naming a box.
	"SealedBoxOf": {{
		name: "a next turn's lead read on a node that seals no box",
		call: func(t *testing.T, rig *coordRig) { _, _, _ = rig.coordinator.SealedBoxOf(t.Context(), "swe", "t1") },
	}, {
		name: "a next turn's lead read of the sealed box its last turn left",
		arrange: func(_ *testing.T, rig *coordRig) {
			log := newSealedLog()
			log.rows["t1"] = executorkeep.BoxArchiveRow{Handle: "swe", Turn: "t1"}
			rig.coordinator.kept.archives = log
		},
		call: func(t *testing.T, rig *coordRig) { _, _, _ = rig.coordinator.SealedBoxOf(t.Context(), "swe", "t1") },
	}},
	// AND SO IS THE LOOK AT WHETHER A SEALED BOX CAN BE RESTORED, for a message that waits.
	"SealedAway": {{
		name: "a look at a sealed box a message waits for",
		arrange: func(_ *testing.T, rig *coordRig) {
			log := newSealedLog()
			log.rows["t1"] = executorkeep.BoxArchiveRow{Handle: "swe", Turn: "t1"}
			rig.coordinator.kept.archives = log
		},
		call: func(t *testing.T, rig *coordRig) { _ = rig.coordinator.SealedAway(t.Context(), "swe", "t1") },
	}},
	// AN ASK TO SEAL A KEPT BOX MOVES NO RUN: it reads the kept boxes' records and the
	// executor log, and seals only a waiting box, a settled run's, so the run
	// in front of it, in whatever status, is answered from the log as no box
	// kept here and left as it was.
	"SealAsked": {{
		name: "a next turn's ask on another node to seal the box this turn left",
		call: func(t *testing.T, rig *coordRig) {
			_ = rig.coordinator.SealAsked(t.Context(), ArchiveAsk{Request: BoxArchiveRequest{
				Version: BoxArchiveWireVersion, ID: "ask-t1", Node: "node-a:1", From: "node-b:1", Handle: "swe",
				BaseTurn: "t1", Turn: "t2", ConversationKey: "chat:D1"}, AnswerBy: time.Now(),
				Holds: func(context.Context) error { return nil }})
		},
	}},
	"KickKeptWatch": {{
		name: "a launch asking the kept-box watch for a pass",
		call: func(_ *testing.T, rig *coordRig) { rig.coordinator.KickKeptWatch() },
	}},
	"WatchKept": {{
		name: "a pass of the kept-box watch",
		call: func(t *testing.T, rig *coordRig) { rig.coordinator.WatchKept(t.Context()) },
	}},
	"RunKeptWatch": {{
		name: "the kept-box watch of a node that is stopping",
		call: func(t *testing.T, rig *coordRig) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			rig.coordinator.RunKeptWatch(ctx)
		},
	}},
	"HostWaits": {{
		name: "the alarm reading which boxes wait for their hosts",
		call: func(t *testing.T, rig *coordRig) { t.Logf("HostWaits: %+v", rig.coordinator.HostWaits()) },
	}},
	"SealsPutOff": {{
		name: "the alarm reading which kept boxes wait for their seal",
		call: func(t *testing.T, rig *coordRig) { t.Logf("SealsPutOff: %+v", rig.coordinator.SealsPutOff()) },
	}},
}

// placements is how a run REACHES each status a record can hold, by the route
// the engine takes to it.
//
// A ROSTER RATHER THAN A SWITCH, held to [Active] in BOTH DIRECTIONS by
// [TestEveryStatusHasAPlacement] — the same rule
// [TestEveryCoordinatorEntryPointIsDriven] applies to the methods, and the
// same both-ways, which is what a switch could not be. One direction is half a
// guard either way round: a status added to the state machine has to say how a
// run reaches it before anything here can certify what happens from there, and
// an arrangement for a status later dropped from [Active] is an arm nothing
// runs while looking exactly like coverage — these statuses are string
// constants, so the compiler never sees it go dead.
var placements = map[string]func(t *testing.T, rig *coordRig){
	StatusLaunching: func(_ *testing.T, rig *coordRig) {
		// The job is started and its box attached; the conversation a
		// resume re-enters is not on the row yet.
		rig.launching("t1")
	},
	StatusRunning: func(_ *testing.T, rig *coordRig) {
		rig.launch("t1")
	},
	StatusResumed: func(t *testing.T, rig *coordRig) {
		rig.launch("t1")
		// THROUGH THE COMPLETION'S OWN TAIL, because a claim is scoped
		// to the launch it is taken for and the status it comes out of
		// — a claim arranged any other way would be one this package
		// cannot actually take.
		run := rig.get("t1")
		if _, won, err := rig.pending.ClaimForResume(t.Context(), "t1",
			CompletionTail(run.LaunchID), rigLease); err != nil || !won {
			t.Fatalf("ClaimForResume = %v, %v", won, err)
		}
	},
	StatusAwaiting: func(_ *testing.T, rig *coordRig) {
		rig.launch("t1")
		rig.park("t1")
	},
	StatusAnswered: func(t *testing.T, rig *coordRig) {
		rig.launch("t1")
		rig.park("t1")
		// A person's reply recorded against the question, its resume
		// still owed — which a node that stopped between the two leaves
		// for the seat's next holder.
		run := rig.get("t1")
		words, answer := chatReply(answerOnTheDM, "the release branch", nil).answerOf(rig.now)
		if _, won, err := rig.pending.RecordAnswer(t.Context(), "t1", run.LaunchID,
			sealedOnto(t, rigAnswers(), run, words, answer), rigLease); err != nil || !won {
			t.Fatalf("RecordAnswer = %v, %v", won, err)
		}
	},
	StatusFinishing: func(t *testing.T, rig *coordRig) {
		// THE WAY A RUN REACHES IT: its job's harness found in its passes after
		// the turn, the answer claimed, the turn's own end decided while the
		// passes run, and that ending moved to wait on them.
		ctx := t.Context()
		rig.launch("t1")
		run := rig.get("t1")
		if _, won, err := rig.pending.MarkFinishing(ctx, "t1", run.LaunchID,
			[]HarnessPass{PassMemory}, time.Hour); err != nil || !won {
			t.Fatalf("MarkFinishing = %v, %v", won, err)
		}
		if _, won, err := rig.pending.ClaimForResume(ctx, "t1", CompletionTail(run.LaunchID),
			rigLease); err != nil || !won {
			t.Fatalf("ClaimForResume = %v, %v", won, err)
		}
		decided, ok, err := rig.pending.DecideEnding(ctx, "t1", Decision{
			License: License{Fence: rigLease, WhileIn: Active, Launch: EveryLaunch}, Reclaim: true})
		if err != nil || !ok {
			t.Fatalf("DecideEnding = %v, %v", ok, err)
		}
		if moved, err := rig.pending.MoveToFinishing(ctx, "t1", decided.Ending.ID); err != nil || !moved {
			t.Fatalf("MoveToFinishing = %v, %v", moved, err)
		}
	},
	StatusReseed: func(t *testing.T, rig *coordRig) {
		rig.launch("t1")
		rig.park("t1")
		// The pause reaper took the box; the run is not over, because the
		// answer can still arrive and re-seed from the pushed branch.
		if won, err := rig.pending.ExpirePause(t.Context(), "t1"); err != nil || !won {
			t.Fatalf("ExpirePause = %v, %v", won, err)
		}
	},
}

// place puts this rig's run in one status and counts the seat as the engine
// would.
//
// A STATUS IT DOES NOT KNOW FAILS RATHER THAN SKIPS, which is the roster's
// first direction reaching the one caller: the matrix drives every status in
// [Active], so one added to the state machine has to say how a run reaches it
// before anything here can certify what happens from there.
func place(t *testing.T, rig *coordRig, status string) {
	t.Helper()
	arrange, known := placements[status]
	if !known {
		t.Fatalf("no arrangement for status %q: this matrix drives every status in Active, "+
			"so a new one has to say how a run reaches it before anything can certify "+
			"what happens to a turn suspended into it", status)
	}
	arrange(t, rig)
	rig.coordinator.countRun("swe", status)
}

// Every status a run can hold is placed, and every placement names one.
//
// THE SECOND DIRECTION, which [place] cannot reach: it fails on a status it
// does not know, and nothing at all happens to a placement for a status that
// has left [Active]. That arm would simply stop running, silently, and read as
// a status this matrix still covers.
func TestEveryStatusHasAPlacement(t *testing.T) {
	t.Parallel()
	for _, status := range Active {
		if placements[status] == nil {
			t.Errorf("no placement for %q: this matrix drives every status in Active, so a "+
				"status added to the state machine has to say how a run reaches it", status)
		}
	}
	for status := range placements {
		if !slices.Contains(Active, status) {
			t.Errorf("placements arranges %q, which is not in Active any more: the arm is "+
				"never driven and certifies nothing", status)
		}
	}
}

// jobFinished queues the result a launch's finished job comes back with, so a
// completion has something to collect.
func jobFinished(_ *testing.T, rig *coordRig) {
	rig.runner.Finish(Result{Success: true, Text: "done"})
}

// savesMemory has t1's harness save its notes as it works, on a node that keeps them,
// with what its launch handed its box on record.
func savesMemory(t *testing.T, rig *coordRig) {
	t.Helper()
	rig.coordinator.memory = &memoryApplies{}
	rig.coordinator.keep = &sessionKeep{now: func() time.Time { return rig.now }}
	manager, err := NewManager(ManagerOptions{Providers: map[Placement]Provider{Direct: rig.provider},
		Runners: map[string]Runner{"claude-code": savingRunner{FakeRunner: rig.runner,
			save: func(context.Context, MemorySave) (MemoryTake, error) {
				return MemoryTake{Harness: "claude-code", Launch: "launch-digest",
					Changes: []executorkeep.FileChange{memoryChange("notes/a.md", "a")}}, nil
			}}}})
	if err != nil {
		t.Fatal(err)
	}
	rig.coordinator.SetManager(manager)
	raw, err := HandedSecrets{}.encode()
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := rig.coordinator.keep.SealHanded("t1", raw)
	if err != nil {
		t.Fatal(err)
	}
	run := rig.get("t1")
	rig.pending.writeHanded(t.Context(), "t1", handedSet{Launch: run.LaunchID, LaunchSeq: run.LaunchSeq, Sealed: sealed})
}

// jobAsks is the job that stopped to ask a person something.
//
// ASKED AS A JOB ASKS, through the store and under the launch the row holds,
// whatever status the matrix placed the run in: only a running job's ask is
// recorded, and a row placed past it refuses one, as it refuses a call that
// outlived its job. The completion then collects whatever the row holds.
func jobAsks(t *testing.T, rig *coordRig) {
	t.Helper()
	run := rig.get("t1")
	if _, err := rig.pending.RecordAsk(t.Context(), "t1", run.LaunchID, whichBranch()); err != nil {
		t.Fatalf("RecordAsk: %v", err)
	}
	rig.runner.Finish(Result{})
}

// collectFails is the box that died between finishing and being read back.
func collectFails(t *testing.T, rig *coordRig) {
	jobFinished(t, rig)
	rig.runner.CollectErr = errors.New("the box died mid-read")
}

// resumeFails is the re-entry that broke without reaching outside the engine,
// which is the one failure that KEEPS the engine's hold.
func resumeFails(t *testing.T, rig *coordRig) {
	jobFinished(t, rig)
	rig.resumer.err = errors.New("the node lost the seat mid-resume")
}

// resumeAbandoned is the re-entry that must not be re-entered again: it broke
// after its writes had landed, or it panicked.
func resumeAbandoned(t *testing.T, rig *coordRig) {
	jobFinished(t, rig)
	rig.resumer.err = fmt.Errorf("%w: the reviewer's provider went away", ErrResumeAbandoned)
}

// noConversation is a row with nothing to resume INTO: a row with no
// suspension, which the launch path never writes — a run holds
// [StatusLaunching] until its conversation is written — so it is written here
// directly.
//
// [PendingStore.BeginLaunch] is the one write that drops a suspension, so the
// status [place] chose is put back after it.
func noConversation(t *testing.T, rig *coordRig) {
	jobFinished(t, rig)
	run := rig.get("t1")
	if run.Ending != nil {
		// A FINISHING ROW'S ENDING IS DECIDED: no write drops its suspension, and
		// its completion resumes nothing whatever the row carries.
		return
	}
	if _, err := rig.pending.BeginLaunch(t.Context(), run, Fence{}); err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	if run.Status == StatusLaunching {
		return
	}
	if err := rig.pending.SetStatus(t.Context(), "t1", run.Status, Fence{}); err != nil {
		t.Fatalf("SetStatus %s: %v", run.Status, err)
	}
}

// completes hands the coordinator the completion its waiter would publish.
func completes(t *testing.T, rig *coordRig) {
	t.Helper()
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		// LOGGED, NEVER FAILED. Every drive here is meant to fail somewhere
		// — that is the point — and what the call returns is asserted by the
		// named cases that own each path. The only question in this file is
		// whether a run that stopped said so.
		t.Logf("OnCompleted: %v", err)
	}
}

// completesUnreadable is the same completion with the settle's own read of the
// row refused: the failure that reaches the coordinator INSIDE a tail it cannot
// repeat, the turn having been re-entered. Its own drive, since the matrix
// refuses a call for the whole drive and the resume reads the row too.
//
// IT ASSERTS NO REPORT. [Coordinator.settleClaimed]'s two call sites sit behind
// a resume returning nil or [ErrResumeAbandoned] (other failures give the claim
// back, [Coordinator.unclaim]), both an OWNED re-entry, so from the statuses
// whose claim is won [entryDrive.run] takes the turn-ended-its-own-hold
// exemption; from [StatusLaunching] and [StatusResumed] the claim is refused and
// the earlier skip fires. It certifies only that the path RUNS; that the settle
// REPORTS is held by [TestASettleWhoseRecordCannotBeReadEndsTheRunAnyway].
func completesUnreadable(t *testing.T, rig *coordRig) {
	t.Helper()
	rig.unreadOnceResumed()
	completes(t, rig)
}

// answersByTurn hands the coordinator the answer an operator gave by naming
// the run, as the dispatcher does off the seat's inbox.
func answersByTurn(t *testing.T, rig *coordRig) {
	t.Helper()
	given := answerByTurnOnTheRow(t, rig)
	if _, err := rig.coordinator.AnswerByTurn(t.Context(), given,
		events.New(given, events.TraceContext{})); err != nil {
		t.Logf("AnswerByTurn: %v", err)
	}
	// THE RESUME IS QUEUED, never inline: it runs on the retry the record
	// armed, admitted as every retry is.
	rig.fireRetries()
}

// answersOnControl delivers an answer by turn the way the seat receives one: on
// its control topic.
func answersOnControl(t *testing.T, rig *coordRig) {
	t.Helper()
	given := answerByTurnOnTheRow(t, rig)
	if err := rig.coordinator.OnEvent(t.Context(), events.New(given, events.TraceContext{})); err != nil {
		t.Logf("OnEvent: %v", err)
	}
	rig.fireRetries()
}

// parkedOnItsOwnCall marks t1's job as parked on its own call alone, whatever
// status the row was placed in: what the engine's wake carries on where the
// row waits.
func parkedOnItsOwnCall(t *testing.T, rig *coordRig) {
	t.Helper()
	if _, _, err := rig.pending.mutate(t.Context(), "t1", func(run *PendingRun) bool {
		run.Question = CallWaitQuestion("delegate")
		run.ParkedCalls = []CallWait{{Tool: "delegate", Seq: 1, Ask: true, Job: run.LaunchID}}
		return true
	}); err != nil {
		t.Logf("marking the call park: %v", err)
	}
}

// wakesOnControl delivers the engine's wake for t1 on the seat's control
// topic, naming the job the row holds now.
func wakesOnControl(t *testing.T, rig *coordRig) {
	t.Helper()
	run, _, _ := rig.pending.Get(t.Context(), "t1")
	wake := types.ExecutorWaitOver{TurnID: "t1", Agent: sweID, AgentHandle: "swe", LaunchID: run.LaunchID}
	if err := rig.coordinator.OnEvent(t.Context(), events.New(wake, events.TraceContext{})); err != nil {
		t.Logf("OnEvent: %v", err)
	}
	rig.fireRetries()
}

// answerByTurnOnTheRow is the answer answer_executor gives t1, naming the
// question the row is on now, as answer_executor names it off the row it
// checked, whatever status the row was placed in.
func answerByTurnOnTheRow(t *testing.T, rig *coordRig) types.ExecutorAnswerGiven {
	t.Helper()
	run, _, _ := rig.pending.Get(t.Context(), "t1")
	given := types.ExecutorAnswerGiven{
		TurnID: "t1", Agent: sweID, AgentHandle: "swe", Answer: "the release branch",
		AnsweredBy: "founder", AnsweredByKind: "human", OperatorID: "pat:founder-token",
		LaunchID: run.LaunchID,
	}
	if given.LaunchID == "" {
		given.LaunchID = "launch-of-a-run-with-no-record"
	}
	return given
}

// stopsTheSeat is the pause a person put on the seat with `stop_running`,
// reaching the node that holds it.
func stopsTheSeat(t *testing.T, rig *coordRig) {
	t.Helper()
	if err := rig.coordinator.StopSeat(t.Context(), "swe", RunStop{
		By: "founder", ByKind: "human", OperatorID: "pat:founder-token",
	}); err != nil {
		t.Logf("StopSeat: %v", err)
	}
}

// endsHosted is the stop of the node whose host t1's box is on, as job says the node found it.
func endsHosted(job HostedJob) func(*testing.T, *coordRig) {
	return func(t *testing.T, rig *coordRig) {
		t.Helper()
		run, _, _ := rig.pending.Get(t.Context(), "t1")
		if unended := rig.coordinator.EndHosted(t.Context(), []HostedJob{
			{Run: run, AtWork: job.AtWork, Ending: job.Ending}}); len(unended) != 0 {
			t.Logf("EndHosted: %q work on", unended)
		}
	}
}

// settlesParked is a pickup pass judging the seat's parked runs.
func settlesParked(t *testing.T, rig *coordRig) {
	t.Helper()
	if _, err := rig.coordinator.SettleParked(t.Context(), "swe"); err != nil {
		t.Logf("SettleParked: %v", err)
	}
}

// judgedUnresumable is an engine that judges every parked run unresumable.
func judgedUnresumable(_ *testing.T, rig *coordRig) {
	rig.coordinator.unresumable = func(context.Context, PendingRun) (*Unresumable, error) {
		return &Unresumable{Reason: types.ExecutorFailureItemFinished, Detail: "the item was finished"}, nil
	}
}

// blockedUnder is this node remembering that t1's last resume failed on a
// condition only an operator clears, under fence, its hand-back landed: the
// state [Coordinator.ResumesBlocked] reads. Written into the memory itself,
// because what puts it there is a completion's resume failing, which is
// OnCompleted's drive and not this one's.
func blockedUnder(fence Fence) func(*testing.T, *coordRig) {
	return func(_ *testing.T, rig *coordRig) {
		rig.coordinator.mu.Lock()
		defer rig.coordinator.mu.Unlock()
		if rig.coordinator.blocked == nil {
			rig.coordinator.blocked = map[string]blockedResume{}
		}
		rig.coordinator.blocked["t1"] = blockedResume{agent: "swe", kind: "disk_full", since: rig.now,
			fence: fence, counted: true}
	}
}

// readsBlocked is the reading the engine takes into the executor_resume_blocked
// alarm on every evaluation.
func readsBlocked(t *testing.T, rig *coordRig) {
	t.Logf("ResumesBlocked: %+v", rig.coordinator.ResumesBlocked())
}

// recovers takes the seat under a fresh lease, as a node claiming it does.
func recovers(t *testing.T, rig *coordRig) {
	t.Helper()
	if err := rig.recoverSeat(t.Context(), "node-b:1", 9); err != nil {
		t.Logf("RecoverSeat: %v", err)
	}
}

// Every exported entry point is named here, and every name here is an entry
// point.
//
// BOTH DIRECTIONS, in the tradition of [internal/solo]'s roster guard: a new
// method with no drive is the next silent stop, and a drive for a method that
// has been renamed or removed is a case that certifies nothing while looking
// like coverage.
func TestEveryCoordinatorEntryPointIsDriven(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeOf(&Coordinator{})
	exported := map[string]bool{}
	for i := range typ.NumMethod() {
		exported[typ.Method(i).Name] = true
	}
	for name := range exported {
		if len(coordinatorEntries[name]) == 0 {
			t.Errorf("(*Coordinator).%s is not driven by coordinatorEntries: write how it "+
				"reaches a run, even if the answer is that it cannot — a path that ends a "+
				"suspended run without reporting is what this roster exists to catch", name)
		}
	}
	for name, drives := range coordinatorEntries {
		if !exported[name] {
			t.Errorf("coordinatorEntries names %q, which is not an exported method of "+
				"*Coordinator any more: the drive certifies nothing", name)
		}
		for _, drive := range drives {
			if drive.name == "" || drive.call == nil {
				t.Errorf("%s has a drive with no name or nothing to call", name)
			}
		}
	}
}

// AND A RUN THAT STOPS REPORTS IT, from whatever status it held and whichever
// store call was refused.
//
// The file comment above is the property; this is the matrix. Each drive runs
// once per status in [Active] against a store that works — which is itself a
// case, since a path that reports nothing when everything succeeds is the same
// defect — and then once per store call that drive made from that status, with
// that one call refused.
func TestAStoppedRunReportsItUnderEveryRefusedStoreCall(t *testing.T) {
	t.Parallel()
	for method, drives := range coordinatorEntries {
		for _, drive := range drives {
			t.Run(method+"/"+drive.name, func(t *testing.T) {
				t.Parallel()
				for _, status := range Active {
					t.Run("from "+status, func(t *testing.T) {
						t.Parallel()
						for _, call := range drive.run(t, status, "") {
							t.Run("with "+call+" refused", func(t *testing.T) {
								t.Parallel()
								drive.run(t, status, call)
							})
						}
					})
				}
			})
		}
	}
}

// run drives one entry point from one status with one store call refused (or
// none), asserts the property, and reports the store calls the drive made.
func (d entryDrive) run(t *testing.T, status, refused string) []string {
	t.Helper()
	rig := newCoordRig(t)
	place(t, rig, status)
	if d.arrange != nil {
		d.arrange(t, rig)
	}
	store := &refusingStore{inner: rig.coordinator.pending, refuse: refusals(refused)}
	rig.coordinator.pending = store

	before, found, err := rig.pending.Get(t.Context(), "t1")
	if err != nil {
		t.Fatalf("reading the run before the drive: %v", err)
	}
	comingBack := willComeBack(before, found)
	reported := len(rig.stoppedTurns())
	owned := rig.resumer.ownedHolds()

	d.call(t, rig)

	after, found, err := rig.pending.Get(t.Context(), "t1")
	if err != nil {
		t.Fatalf("reading the run after the drive: %v", err)
	}
	stops := rig.stoppedTurns()[reported:]
	switch {
	case !comingBack || willComeBack(after, found):
		// Either there was nothing to lose, or nothing was lost.
	case rig.resumer.ownedHolds() > owned:
		// The turn was re-entered and its own frame took down what it had
		// raised — see [resumeSpy.owned] for why that is not the same as
		// "the resumer was reached".
	case len(stops) == 0:
		t.Errorf("the run stopped and nothing was told: it went from %q to %s with %q "+
			"refused, so no poll, redelivery, answer or reaper will ever pick it up — "+
			"and whatever was held up while its turn worked is still up",
			before.Status, describeRow(after, found), refused)
	case !slices.Contains(stops, "swe/t1"):
		t.Errorf("reported %v as stopped with %q refused, want the run that stopped", stops, refused)
	}
	return store.calls()
}

// willComeBack reports whether anything would still pick this run up.
//
// DERIVED FROM THE PACKAGE'S OWN DECLARATIONS, so a status added to [Claimable]
// changes this answer with it rather than leaving a second, older opinion here.
// [StatusLaunching] counts although nothing claims it: its turn has not
// suspended yet, so the frame that raised whatever is held up is still on the
// stack and ends it itself. A run whose ending is decided comes back to nothing
// whatever its status says: the row takes no write but the ending's own.
func willComeBack(run PendingRun, found bool) bool {
	return found && run.Ending == nil &&
		(slices.Contains(Claimable, run.Status) || run.Status == StatusLaunching)
}

func describeRow(run PendingRun, found bool) string {
	switch {
	case !found:
		return "no record at all"
	case run.Ending != nil:
		return "status " + run.Status + ", its ending decided"
	}
	return "status " + run.Status
}

// refusingStore refuses ONE named store call and records every call made.
//
// NOT AN EMBEDDED [PendingStore], which is the whole reason this type is long:
// embedding would promote the methods it forgot, so a method added to the
// contract would be un-refusable and every case above would keep passing while
// covering less. Written out, the compiler is the guard.
type refusingStore struct {
	inner PendingStore

	// refuse is every call name to fail. A SET rather than one name because
	// the failures this package has to be correct about come in sequences: a
	// park whose question does not land tries to give its claim back, and an
	// unreachable coordination store refuses both.
	refuse []string

	mu   sync.Mutex
	seen []string
}

var _ PendingStore = (*refusingStore)(nil)

// errRefusedCall is what a refused call answers.
//
// One sentence an operator would actually see from an unreachable coordination
// store, rather than a test marker, because several paths put it in a log line
// or an announcement detail.
var errRefusedCall = errors.New("the coordination store refused the call")

// called records one call and reports whether it is the refused one.
func (s *refusingStore) called(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.Contains(s.seen, name) {
		s.seen = append(s.seen, name)
	}
	return slices.Contains(s.refuse, name)
}

// refuses is the calls it fails from now on.
func (s *refusingStore) refuses(names ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refuse = names
}

// unreadOnceResumed has the runs' rows unreadable from the resume of a turn on,
// which the settle after it reads: what the claim, the collection and the resume
// itself read before that lands.
func (r *coordRig) unreadOnceResumed() {
	store := &refusingStore{inner: r.coordinator.pending}
	r.coordinator.pending = store
	during := r.resumer.during
	r.resumer.during = func(ctx context.Context, run PendingRun) {
		store.refuses("Get")
		if during != nil {
			during(ctx, run)
		}
	}
}

// refusals is the set one matrix case refuses: the named call, or nothing.
func refusals(name string) []string {
	if name == "" {
		return nil
	}
	return []string{name}
}

// calls is every store call this drive made, in first-seen order.
func (s *refusingStore) calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.seen...)
}

func (s *refusingStore) BeginLaunch(ctx context.Context, run PendingRun, fence Fence) (PendingRun, error) {
	if s.called("BeginLaunch") {
		return PendingRun{}, errRefusedCall
	}
	return s.inner.BeginLaunch(ctx, run, fence)
}

func (s *refusingStore) ReserveLaunch(ctx context.Context, run PendingRun, fence Fence) (PendingRun, bool, error) {
	if s.called("ReserveLaunch") {
		return PendingRun{}, false, errRefusedCall
	}
	return s.inner.ReserveLaunch(ctx, run, fence)
}

func (s *refusingStore) MarkRelaunchBox(ctx context.Context, turnID, launch, box string, fence Fence) error {
	if s.called("MarkRelaunchBox") {
		return errRefusedCall
	}
	return s.inner.MarkRelaunchBox(ctx, turnID, launch, box, fence)
}

func (s *refusingStore) WithdrawLaunch(ctx context.Context, turnID string, w Withdrawal) (bool, error) {
	if s.called("WithdrawLaunch") {
		return false, errRefusedCall
	}
	return s.inner.WithdrawLaunch(ctx, turnID, w)
}

func (s *refusingStore) KeepOutcome(ctx context.Context, run PendingRun, kept KeptOutcome) (bool, error) {
	if s.called("KeepOutcome") {
		return false, errRefusedCall
	}
	return s.inner.KeepOutcome(ctx, run, kept)
}

func (s *refusingStore) Outcome(ctx context.Context, run PendingRun) (KeptOutcome, bool, error) {
	if s.called("Outcome") {
		return KeptOutcome{}, false, errRefusedCall
	}
	return s.inner.Outcome(ctx, run)
}

func (s *refusingStore) Get(ctx context.Context, turnID string) (PendingRun, bool, error) {
	if s.called("Get") {
		return PendingRun{}, false, errRefusedCall
	}
	return s.inner.Get(ctx, turnID)
}

func (s *refusingStore) RunsNow(ctx context.Context) (coord.StoreNow[coord.InRuns], error) {
	if s.called("RunsNow") {
		return coord.StoreNow[coord.InRuns]{}, errRefusedCall
	}
	return s.inner.RunsNow(ctx)
}

// RowCrossing is the inner store's, never refused nor recorded: a figure the
// store states about its connection, which reaches nothing.
func (s *refusingStore) RowCrossing() time.Duration { return s.inner.RowCrossing() }

// RowReadCrossing is the inner store's, as [refusingStore.RowCrossing] is.
func (s *refusingStore) RowReadCrossing() time.Duration { return s.inner.RowReadCrossing() }

func (s *refusingStore) ClaimForResume(ctx context.Context, turnID string, tail Tail, fence Fence,
) (PendingRun, bool, error) {
	if s.called("ClaimForResume") {
		return PendingRun{}, false, errRefusedCall
	}
	return s.inner.ClaimForResume(ctx, turnID, tail, fence)
}

func (s *refusingStore) ReleaseClaim(ctx context.Context, turnID string, r Release) (bool, error) {
	if s.called("ReleaseClaim") {
		return false, errRefusedCall
	}
	return s.inner.ReleaseClaim(ctx, turnID, r)
}

func (s *refusingStore) LiftHold(ctx context.Context, turnID string, cond Condition, hold uint64) (bool, error) {
	if s.called("LiftHold") {
		return false, errRefusedCall
	}
	return s.inner.LiftHold(ctx, turnID, cond, hold)
}

func (s *refusingStore) MarkAwaiting(ctx context.Context, turnID string, q Clarification) error {
	if s.called("MarkAwaiting") {
		return errRefusedCall
	}
	return s.inner.MarkAwaiting(ctx, turnID, q)
}

func (s *refusingStore) ClaimOwnership(ctx context.Context, turnID, owner string, epoch int64) (bool, error) {
	if s.called("ClaimOwnership") {
		return false, errRefusedCall
	}
	return s.inner.ClaimOwnership(ctx, turnID, owner, epoch)
}

func (s *refusingStore) SetStatus(ctx context.Context, turnID, status string, fence Fence) error {
	if s.called("SetStatus") {
		return errRefusedCall
	}
	return s.inner.SetStatus(ctx, turnID, status, fence)
}

func (s *refusingStore) DecideEnding(ctx context.Context, turnID string, d Decision,
) (PendingRun, bool, error) {
	if s.called("DecideEnding") {
		return PendingRun{}, false, errRefusedCall
	}
	return s.inner.DecideEnding(ctx, turnID, d)
}

func (s *refusingStore) CollectStop(ctx context.Context, turnID string, c StopCollection,
) (PendingRun, bool, error) {
	if s.called("CollectStop") {
		return PendingRun{}, false, errRefusedCall
	}
	return s.inner.CollectStop(ctx, turnID, c)
}

func (s *refusingStore) Finish(ctx context.Context, turnID, ending string) (PendingRun, bool, error) {
	if s.called("Finish") {
		return PendingRun{}, false, errRefusedCall
	}
	return s.inner.Finish(ctx, turnID, ending)
}

func (s *refusingStore) ExpirePause(ctx context.Context, turnID string) (bool, error) {
	if s.called("ExpirePause") {
		return false, errRefusedCall
	}
	return s.inner.ExpirePause(ctx, turnID)
}

func (s *refusingStore) MarkLost(ctx context.Context, turnID, launch string, loss JobLoss) (bool, error) {
	if s.called("MarkLost") {
		return false, errRefusedCall
	}
	return s.inner.MarkLost(ctx, turnID, launch, loss)
}

func (s *refusingStore) MarkClaimLost(ctx context.Context, turnID, launch string, loss JobLoss,
	fence Fence,
) (bool, error) {
	if s.called("MarkClaimLost") {
		return false, errRefusedCall
	}
	return s.inner.MarkClaimLost(ctx, turnID, launch, loss, fence)
}

func (s *refusingStore) AttachSandbox(ctx context.Context, turnID string, box BoxRef, fence Fence) error {
	if s.called("AttachSandbox") {
		return errRefusedCall
	}
	return s.inner.AttachSandbox(ctx, turnID, box, fence)
}

func (s *refusingStore) MarkBoxPaused(ctx context.Context, turnID, launch string, at time.Time) error {
	if s.called("MarkBoxPaused") {
		return errRefusedCall
	}
	return s.inner.MarkBoxPaused(ctx, turnID, launch, at)
}

func (s *refusingStore) MarkRoomWait(ctx context.Context, turnID string, at time.Time) error {
	if s.called("MarkRoomWait") {
		return errRefusedCall
	}
	return s.inner.MarkRoomWait(ctx, turnID, at)
}

func (s *refusingStore) ReleaseBox(ctx context.Context, turnID string) error {
	if s.called("ReleaseBox") {
		return errRefusedCall
	}
	return s.inner.ReleaseBox(ctx, turnID)
}

func (s *refusingStore) MarkSuspended(ctx context.Context, turnID string, state Suspension) (bool, error) {
	if s.called("MarkSuspended") {
		return false, errRefusedCall
	}
	return s.inner.MarkSuspended(ctx, turnID, state)
}

func (s *refusingStore) TurnLog(ctx context.Context, run PendingRun) (BridgeLog, error) {
	if s.called("TurnLog") {
		return BridgeLog{}, errRefusedCall
	}
	return s.inner.TurnLog(ctx, run)
}

func (s *refusingStore) BridgeLog(ctx context.Context, run PendingRun) (BridgeLog, error) {
	if s.called("BridgeLog") {
		return BridgeLog{}, errRefusedCall
	}
	return s.inner.BridgeLog(ctx, run)
}

func (s *refusingStore) Handed(ctx context.Context, run PendingRun) (string, error) {
	if s.called("Handed") {
		return "", errRefusedCall
	}
	return s.inner.Handed(ctx, run)
}

func (s *refusingStore) JoinHanded(ctx context.Context, turnID, job string, files HandedFiles,
	add func(sealed string) (next, incomplete string)) error {
	if s.called("JoinHanded") {
		return errRefusedCall
	}
	return s.inner.JoinHanded(ctx, turnID, job, files, add)
}

func (s *refusingStore) AddHanded(ctx context.Context, run PendingRun, files HandedFiles,
	add func(sealed string) (string, string)) (bool, error) {
	if s.called("AddHanded") {
		return false, errRefusedCall
	}
	return s.inner.AddHanded(ctx, run, files, add)
}

func (s *refusingStore) Leads(ctx context.Context, run PendingRun) (TurnLeads, error) {
	if s.called("Leads") {
		return TurnLeads{}, errRefusedCall
	}
	return s.inner.Leads(ctx, run)
}

func (s *refusingStore) WatchLog(ctx context.Context, turnID string) (<-chan LogView, error) {
	if s.called("WatchLog") {
		return nil, errRefusedCall
	}
	return s.inner.WatchLog(ctx, turnID)
}

func (s *refusingStore) AppendBridgeCall(ctx context.Context, turnID string, a BridgeAppend) (bool, error) {
	if s.called("AppendBridgeCall") {
		return false, errRefusedCall
	}
	return s.inner.AppendBridgeCall(ctx, turnID, a)
}

func (s *refusingStore) StepHold(ctx context.Context, turnID, launch string,
	step func(RunHold, coord.StoreNow[coord.InRuns]) RunHold) (RunHold, bool, error) {

	if s.called("StepHold") {
		return RunHold{}, false, errRefusedCall
	}
	return s.inner.StepHold(ctx, turnID, launch, step)
}

func (s *refusingStore) RecordAsk(ctx context.Context, turnID, launch string, ask Ask) (AskOutcome, error) {
	if s.called("RecordAsk") {
		return "", errRefusedCall
	}
	return s.inner.RecordAsk(ctx, turnID, launch, ask)
}

func (s *refusingStore) TakeStep(ctx context.Context, turnID, launch, step, call string) (bool, error) {
	if s.called("TakeStep") {
		return false, errRefusedCall
	}
	return s.inner.TakeStep(ctx, turnID, launch, step, call)
}

func (s *refusingStore) ClaimPut(ctx context.Context, turnID, launch string) (HeldPut, error) {
	if s.called("ClaimPut") {
		return "", errRefusedCall
	}
	return s.inner.ClaimPut(ctx, turnID, launch)
}

func (s *refusingStore) MarkPut(ctx context.Context, turnID, launch string, answerers Audience,
	askedAt time.Time,
) (bool, error) {
	if s.called("MarkPut") {
		return false, errRefusedCall
	}
	return s.inner.MarkPut(ctx, turnID, launch, answerers, askedAt)
}

func (s *refusingStore) ListActive(ctx context.Context) ([]PendingRun, error) {
	if s.called("ListActive") {
		return nil, errRefusedCall
	}
	return s.inner.ListActive(ctx)
}

func (s *refusingStore) KeepOver(ctx context.Context, run PendingRun) error {
	if s.called("KeepOver") {
		return errRefusedCall
	}
	return s.inner.KeepOver(ctx, run)
}

func (s *refusingStore) RunsOver(ctx context.Context, handle string) (coord.RunsOver, error) {
	if s.called("RunsOver") {
		return coord.RunsOver{}, errRefusedCall
	}
	return s.inner.RunsOver(ctx, handle)
}

func (s *refusingStore) ListRuns(ctx context.Context) ([]PendingRun, error) {
	if s.called("ListRuns") {
		return nil, errRefusedCall
	}
	return s.inner.ListRuns(ctx)
}

func (s *refusingStore) AddCodeHolds(ctx context.Context, turnID string, keys []string) (bool, error) {
	if s.called("AddCodeHolds") {
		return false, errRefusedCall
	}
	return s.inner.AddCodeHolds(ctx, turnID, keys)
}

func (s *refusingStore) AddMemoryAuthors(ctx context.Context, turnID string,
	authors []provenance.Author) (bool, error) {
	if s.called("AddMemoryAuthors") {
		return false, errRefusedCall
	}
	return s.inner.AddMemoryAuthors(ctx, turnID, authors)
}

func (s *refusingStore) HoldEmails(ctx context.Context, turnID string,
	held executorkeep.EmailHeld) (executorkeep.EmailHeld, error) {
	if s.called("HoldEmails") {
		return "", errRefusedCall
	}
	return s.inner.HoldEmails(ctx, turnID, held)
}

func (s *refusingStore) HoldWords(ctx context.Context, turnID, of string) error {
	if s.called("HoldWords") {
		return errRefusedCall
	}
	return s.inner.HoldWords(ctx, turnID, of)
}

func (s *refusingStore) RecordMemoryTake(ctx context.Context, turnID, launch string,
	came MemoryOutcome) (string, bool, error) {
	if s.called("RecordMemoryTake") {
		return "", false, errRefusedCall
	}
	return s.inner.RecordMemoryTake(ctx, turnID, launch, came)
}

func (s *refusingStore) SettleMemoryTake(ctx context.Context, turnID, opID string,
	settle func(executorkeep.LeftOuts) executorkeep.LeftOuts) (bool, error) {
	if s.called("SettleMemoryTake") {
		return false, errRefusedCall
	}
	return s.inner.SettleMemoryTake(ctx, turnID, opID, settle)
}

func (s *refusingStore) RecordBrowserHold(ctx context.Context, turnID string, hold BrowserHold) (bool, error) {
	if s.called("RecordBrowserHold") {
		return false, errRefusedCall
	}
	return s.inner.RecordBrowserHold(ctx, turnID, hold)
}

func (s *refusingStore) RaiseCodeFloor(ctx context.Context, turnID, launchID string,
	raise func(current string) (string, bool),
) (bool, error) {
	if s.called("RaiseCodeFloor") {
		return false, errRefusedCall
	}
	return s.inner.RaiseCodeFloor(ctx, turnID, launchID, raise)
}

func (s *refusingStore) GrantRepo(ctx context.Context, turnID, launchID string, g RepoGrant,
) (RunRepo, GrantOutcome, error) {
	if s.called("GrantRepo") {
		return RunRepo{}, "", errRefusedCall
	}
	return s.inner.GrantRepo(ctx, turnID, launchID, g)
}

func (s *refusingStore) ListActiveForSeat(ctx context.Context, handle string) ([]PendingRun, error) {
	if s.called("ListActiveForSeat") {
		return nil, errRefusedCall
	}
	return s.inner.ListActiveForSeat(ctx, handle)
}

func (s *refusingStore) ListActiveForSeatID(ctx context.Context, seat uuid.UUID) ([]PendingRun, error) {
	if s.called("ListActiveForSeatID") {
		return nil, errRefusedCall
	}
	return s.inner.ListActiveForSeatID(ctx, seat)
}

func (s *refusingStore) RecordAnswer(ctx context.Context, turnID, launch string,
	answer RecordedAnswer, fence Fence,
) (PendingRun, bool, error) {
	if s.called("RecordAnswer") {
		return PendingRun{}, false, errRefusedCall
	}
	return s.inner.RecordAnswer(ctx, turnID, launch, answer, fence)
}

func (s *refusingStore) RecordRefusal(ctx context.Context, turnID, launch string,
	answer RecordedAnswer, refusal AnswerRefusal, fence Fence,
) (PendingRun, bool, error) {
	if s.called("RecordRefusal") {
		return PendingRun{}, false, errRefusedCall
	}
	return s.inner.RecordRefusal(ctx, turnID, launch, answer, refusal, fence)
}

func (s *refusingStore) DeclineAnswer(ctx context.Context, turnID, launch string,
	answer []string, handBack []HandedBack, fence Fence,
) (PendingRun, bool, error) {
	if s.called("DeclineAnswer") {
		return PendingRun{}, false, errRefusedCall
	}
	return s.inner.DeclineAnswer(ctx, turnID, launch, answer, handBack, fence)
}

func (s *refusingStore) OweHandBack(ctx context.Context, turnID string, letGo LetGo,
) (PendingRun, bool, error) {
	if s.called("OweHandBack") {
		return PendingRun{}, false, errRefusedCall
	}
	return s.inner.OweHandBack(ctx, turnID, letGo)
}

func (s *refusingStore) ReviveAnswer(ctx context.Context, turnID string, revival Revival,
) (PendingRun, bool, error) {
	if s.called("ReviveAnswer") {
		return PendingRun{}, false, errRefusedCall
	}
	return s.inner.ReviveAnswer(ctx, turnID, revival)
}

func (s *refusingStore) TakeAnswer(ctx context.Context, turnID, launch string, fence Fence) (bool, error) {
	if s.called("TakeAnswer") {
		return false, errRefusedCall
	}
	return s.inner.TakeAnswer(ctx, turnID, launch, fence)
}

func (s *refusingStore) TakeHeldAnswer(ctx context.Context, turnID, launch string, fence Fence) (bool, error) {
	if s.called("TakeHeldAnswer") {
		return false, errRefusedCall
	}
	return s.inner.TakeHeldAnswer(ctx, turnID, launch, fence)
}

func (s *refusingStore) WithdrawQuestion(ctx context.Context, turnID, launch string, fence Fence,
	atDeadline bool,
) (bool, error) {
	if s.called("WithdrawQuestion") {
		return false, errRefusedCall
	}
	return s.inner.WithdrawQuestion(ctx, turnID, launch, fence, atDeadline)
}

func (s *refusingStore) ClaimWaitOver(ctx context.Context, turnID, launch string, fence Fence,
) (PendingRun, bool, error) {
	if s.called("ClaimWaitOver") {
		return PendingRun{}, false, errRefusedCall
	}
	return s.inner.ClaimWaitOver(ctx, turnID, launch, fence)
}

func (s *refusingStore) HearInMeet(ctx context.Context, turnID string, h Hearing) (HeardOutcome, error) {
	if s.called("HearInMeet") {
		return "", errRefusedCall
	}
	return s.inner.HearInMeet(ctx, turnID, h)
}

func (s *refusingStore) LeaveMeet(ctx context.Context, turnID string, id uuid.UUID) (bool, error) {
	if s.called("LeaveMeet") {
		return false, errRefusedCall
	}
	return s.inner.LeaveMeet(ctx, turnID, id)
}

func (s *refusingStore) TakeWaitOver(ctx context.Context, turnID, launch string, fence Fence) (bool, error) {
	if s.called("TakeWaitOver") {
		return false, errRefusedCall
	}
	return s.inner.TakeWaitOver(ctx, turnID, launch, fence)
}

func (s *refusingStore) ReviveWaitOver(ctx context.Context, turnID string, revival Revival,
) (PendingRun, bool, error) {
	if s.called("ReviveWaitOver") {
		return PendingRun{}, false, errRefusedCall
	}
	return s.inner.ReviveWaitOver(ctx, turnID, revival)
}

func (s *refusingStore) MarkHeldCall(ctx context.Context, turnID, launch string, fence Fence) (HeldCall, bool, error) {
	if s.called("MarkHeldCall") {
		return HeldCall{}, false, errRefusedCall
	}
	return s.inner.MarkHeldCall(ctx, turnID, launch, fence)
}

func (s *refusingStore) RecordHeldResult(ctx context.Context, turnID, launch string, made HeldMade,
	fence Fence) (bool, error) {
	if s.called("RecordHeldResult") {
		return false, errRefusedCall
	}
	return s.inner.RecordHeldResult(ctx, turnID, launch, made, fence)
}

func (s *refusingStore) GiveDelegateVerdict(ctx context.Context, turnID, launch, heldID string,
	v HeldVerdict) (HeldCall, bool, error) {
	if s.called("GiveDelegateVerdict") {
		return HeldCall{}, false, errRefusedCall
	}
	return s.inner.GiveDelegateVerdict(ctx, turnID, launch, heldID, v)
}

func (s *refusingStore) EscalateHeld(ctx context.Context, turnID, launch, heldID string,
	e HeldEscalation) (bool, error) {
	if s.called("EscalateHeld") {
		return false, errRefusedCall
	}
	return s.inner.EscalateHeld(ctx, turnID, launch, heldID, e)
}

func (s *refusingStore) ClearHandBack(ctx context.Context, turnID string, ids []string) (bool, error) {
	if s.called("ClearHandBack") {
		return false, errRefusedCall
	}
	return s.inner.ClearHandBack(ctx, turnID, ids)
}

func (s *refusingStore) FileNote(ctx context.Context, turnID string, filing NoteFiling,
) (NoteFiled, PendingRun, error) {
	if s.called("FileNote") {
		return "", PendingRun{}, errRefusedCall
	}
	return s.inner.FileNote(ctx, turnID, filing)
}

func (s *refusingStore) FileWake(ctx context.Context, turnID string, filing WakeFiling) (RunNote, error) {
	if s.called("FileWake") {
		return RunNote{}, errRefusedCall
	}
	return s.inner.FileWake(ctx, turnID, filing)
}

func (s *refusingStore) HandBackWakes(ctx context.Context, turnID, launch string, ids []string) ([]RunNote, error) {
	if s.called("HandBackWakes") {
		return nil, errRefusedCall
	}
	return s.inner.HandBackWakes(ctx, turnID, launch, ids)
}

func (s *refusingStore) KeepDropped(ctx context.Context, turnID string, copies ...DroppedCopy) (bool, error) {
	if s.called("KeepDropped") {
		return false, errRefusedCall
	}
	return s.inner.KeepDropped(ctx, turnID, copies...)
}

func (s *refusingStore) HeldDropped(ctx context.Context, turnID string) ([]DroppedCopy, error) {
	if s.called("HeldDropped") {
		return nil, errRefusedCall
	}
	return s.inner.HeldDropped(ctx, turnID)
}

func (s *refusingStore) TakeDropped(ctx context.Context, turnID string, wakes []string) ([]DroppedCopy, error) {
	if s.called("TakeDropped") {
		return nil, errRefusedCall
	}
	return s.inner.TakeDropped(ctx, turnID, wakes)
}

func (s *refusingStore) ForgetDropped(ctx context.Context, turnID, wake string) (DroppedCopy, bool, error) {
	if s.called("ForgetDropped") {
		return DroppedCopy{}, false, errRefusedCall
	}
	return s.inner.ForgetDropped(ctx, turnID, wake)
}

func (s *refusingStore) JoinMeet(ctx context.Context, turnID string, id uuid.UUID) (bool, error) {
	if s.called("JoinMeet") {
		return false, errRefusedCall
	}
	return s.inner.JoinMeet(ctx, turnID, id)
}

func (s *refusingStore) TakeNotes(ctx context.Context, turnID string, take NoteTake) ([]RunNote, error) {
	if s.called("TakeNotes") {
		return nil, errRefusedCall
	}
	return s.inner.TakeNotes(ctx, turnID, take)
}

func (s *refusingStore) ServeNotes(ctx context.Context, turnID string, serve NoteServe) ([]RunNote, error) {
	if s.called("ServeNotes") {
		return nil, errRefusedCall
	}
	return s.inner.ServeNotes(ctx, turnID, serve)
}

func (s *refusingStore) AgainNotes(ctx context.Context, turnID string, ask NoteAgain) ([]string, []string, error) {
	if s.called("AgainNotes") {
		return nil, nil, errRefusedCall
	}
	return s.inner.AgainNotes(ctx, turnID, ask)
}

func (s *refusingStore) SettleTake(ctx context.Context, turnID string, settle NoteSettle) ([]RunNote, error) {
	if s.called("SettleTake") {
		return nil, errRefusedCall
	}
	return s.inner.SettleTake(ctx, turnID, settle)
}

func (s *refusingStore) ServeHook(ctx context.Context, turnID string, serve HookServe) ([]RunNote, error) {
	if s.called("ServeHook") {
		return nil, errRefusedCall
	}
	return s.inner.ServeHook(ctx, turnID, serve)
}

func (s *refusingStore) SettleHook(ctx context.Context, turnID string, settle HookSettle) ([]RunNote, error) {
	if s.called("SettleHook") {
		return nil, errRefusedCall
	}
	return s.inner.SettleHook(ctx, turnID, settle)
}

func (s *refusingStore) MarkPulled(ctx context.Context, turnID, launch string) (bool, error) {
	if s.called("MarkPulled") {
		return false, errRefusedCall
	}
	return s.inner.MarkPulled(ctx, turnID, launch)
}

func (s *refusingStore) MarkSessionStart(ctx context.Context, turnID, launch string, start SessionStart) (bool, error) {
	if s.called("MarkSessionStart") {
		return false, errRefusedCall
	}
	return s.inner.MarkSessionStart(ctx, turnID, launch, start)
}

func (s *refusingStore) MarkBridgeConnected(ctx context.Context, turnID, launch string) (bool, error) {
	if s.called("MarkBridgeConnected") {
		return false, errRefusedCall
	}
	return s.inner.MarkBridgeConnected(ctx, turnID, launch)
}

func (s *refusingStore) BindSession(ctx context.Context, turnID string, bind SessionBind) (PendingRun, error) {
	if s.called("BindSession") {
		return PendingRun{}, errRefusedCall
	}
	return s.inner.BindSession(ctx, turnID, bind)
}

func (s *refusingStore) ReleaseSessionClaim(ctx context.Context, turnID, sessionID string) error {
	if s.called("ReleaseSessionClaim") {
		return errRefusedCall
	}
	return s.inner.ReleaseSessionClaim(ctx, turnID, sessionID)
}

func (s *refusingStore) OweRefusal(ctx context.Context, turnID, launch string, owed OwedRefusal,
	fence Fence,
) (bool, error) {
	if s.called("OweRefusal") {
		return false, errRefusedCall
	}
	return s.inner.OweRefusal(ctx, turnID, launch, owed, fence)
}

func (s *refusingStore) MarkEndedAtDeadline(ctx context.Context, turnID, launch string) (bool, error) {
	if s.called("MarkEndedAtDeadline") {
		return false, errRefusedCall
	}
	return s.inner.MarkEndedAtDeadline(ctx, turnID, launch)
}

func (s *refusingStore) MarkEndedAtTurnCap(ctx context.Context, turnID, launch string) (bool, error) {
	if s.called("MarkEndedAtTurnCap") {
		return false, errRefusedCall
	}
	return s.inner.MarkEndedAtTurnCap(ctx, turnID, launch)
}

func (s *refusingStore) MarkEndedPastHarness(ctx context.Context, turnID, launch string) (bool, error) {
	if s.called("MarkEndedPastHarness") {
		return false, errRefusedCall
	}
	return s.inner.MarkEndedPastHarness(ctx, turnID, launch)
}

func (s *refusingStore) MarkEndedHeld(ctx context.Context, turnID, launch string, why HeldEnd, answered int) (bool, error) {
	if s.called("MarkEndedHeld") {
		return false, errRefusedCall
	}
	return s.inner.MarkEndedHeld(ctx, turnID, launch, why, answered)
}

func (s *refusingStore) MarkEndedAsked(ctx context.Context, turnID, launch string, rested time.Duration,
	read time.Time) (bool, error) {

	if s.called("MarkEndedAsked") {
		return false, errRefusedCall
	}
	return s.inner.MarkEndedAsked(ctx, turnID, launch, rested, read)
}

func (s *refusingStore) MarkHarnessEnd(ctx context.Context, turnID, launch string, read EndRead) (bool, error) {
	if s.called("MarkHarnessEnd") {
		return false, errRefusedCall
	}
	return s.inner.MarkHarnessEnd(ctx, turnID, launch, read)
}

func (s *refusingStore) MarkResumeBegun(ctx context.Context, turnID, launch string, fence Fence,
	begun ResumeBegun) (bool, error) {

	if s.called("MarkResumeBegun") {
		return false, errRefusedCall
	}
	return s.inner.MarkResumeBegun(ctx, turnID, launch, fence, begun)
}

func (s *refusingStore) WatchNotes(ctx context.Context, turnID string) (<-chan NotesView, error) {
	if s.called("WatchNotes") {
		return nil, errRefusedCall
	}
	return s.inner.WatchNotes(ctx, turnID)
}

func (s *refusingStore) StampCapture(ctx context.Context, turnID string, capture SessionCapture) (bool, error) {
	if s.called("StampCapture") {
		return false, errRefusedCall
	}
	return s.inner.StampCapture(ctx, turnID, capture)
}

func (s *refusingStore) SettleBegun(ctx context.Context, turnID string, capture SessionCapture) (bool, error) {
	if s.called("SettleBegun") {
		return false, errRefusedCall
	}
	return s.inner.SettleBegun(ctx, turnID, capture)
}

func (s *refusingStore) ReserveSave(ctx context.Context, turnID string, save SessionCapture) (bool, error) {
	if s.called("ReserveSave") {
		return false, errRefusedCall
	}
	return s.inner.ReserveSave(ctx, turnID, save)
}

func (s *refusingStore) StandBy(ctx context.Context, turnID string, capture SessionCapture) (bool, error) {
	if s.called("StandBy") {
		return false, errRefusedCall
	}
	return s.inner.StandBy(ctx, turnID, capture)
}

func (s *refusingStore) TakeOver(ctx context.Context, turnID string, standby, capture SessionCapture) (bool, error) {
	if s.called("TakeOver") {
		return false, errRefusedCall
	}
	return s.inner.TakeOver(ctx, turnID, standby, capture)
}

func (s *refusingStore) StandDown(ctx context.Context, turnID string, standby SessionCapture) (bool, error) {
	if s.called("StandDown") {
		return false, errRefusedCall
	}
	return s.inner.StandDown(ctx, turnID, standby)
}

func (s *refusingStore) MarkUnstarted(ctx context.Context, turnID string, mark UnstartedMark) error {
	if s.called("MarkUnstarted") {
		return errRefusedCall
	}
	return s.inner.MarkUnstarted(ctx, turnID, mark)
}

func (s *refusingStore) RetireSessions(ctx context.Context, turnID string, loss executorkeep.Loss,
	sessions []string) error {
	if s.called("RetireSessions") {
		return errRefusedCall
	}
	return s.inner.RetireSessions(ctx, turnID, loss, sessions)
}

func (s *refusingStore) OweEnd(ctx context.Context, turnID string, ending json.RawMessage,
	facts EndFacts) (PendingRun, bool, error) {

	if s.called("OweEnd") {
		return PendingRun{}, false, errRefusedCall
	}
	return s.inner.OweEnd(ctx, turnID, ending, facts)
}

func (s *refusingStore) MarkBoxDone(ctx context.Context, turnID, ending, keptOn string) (bool, error) {
	if s.called("MarkBoxDone") {
		return false, errRefusedCall
	}
	return s.inner.MarkBoxDone(ctx, turnID, ending, keptOn)
}

func (s *refusingStore) MarkBoxKeeper(ctx context.Context, turnID, ending, node, boot string) (bool, error) {
	if s.called("MarkBoxKeeper") {
		return false, errRefusedCall
	}
	return s.inner.MarkBoxKeeper(ctx, turnID, ending, node, boot)
}

func (s *refusingStore) MarkFinishing(ctx context.Context, turnID, launch string, passes []HarnessPass,
	bound time.Duration) (PendingRun, bool, error) {
	if s.called("MarkFinishing") {
		return PendingRun{}, false, errRefusedCall
	}
	return s.inner.MarkFinishing(ctx, turnID, launch, passes, bound)
}

func (s *refusingStore) RecordAnswerRead(ctx context.Context, turnID, launch string, fence Fence,
	read AnswerRead) (bool, error) {
	if s.called("RecordAnswerRead") {
		return false, errRefusedCall
	}
	return s.inner.RecordAnswerRead(ctx, turnID, launch, fence, read)
}

func (s *refusingStore) MoveToFinishing(ctx context.Context, turnID, ending string) (bool, error) {
	if s.called("MoveToFinishing") {
		return false, errRefusedCall
	}
	return s.inner.MoveToFinishing(ctx, turnID, ending)
}

func (s *refusingStore) HastenPasses(ctx context.Context, turnID, launch string, why PassHaste,
	within time.Duration) (bool, error) {
	if s.called("HastenPasses") {
		return false, errRefusedCall
	}
	return s.inner.HastenPasses(ctx, turnID, launch, why, within)
}

func (s *refusingStore) EndPasses(ctx context.Context, turnID, launch string, outcome PassOutcome,
	why string) (bool, error) {
	if s.called("EndPasses") {
		return false, errRefusedCall
	}
	return s.inner.EndPasses(ctx, turnID, launch, outcome, why)
}

func (s *refusingStore) ClaimPasses(ctx context.Context, turnID, launch string, collector PassCollector,
) (PendingRun, bool, error) {
	if s.called("ClaimPasses") {
		return PendingRun{}, false, errRefusedCall
	}
	return s.inner.ClaimPasses(ctx, turnID, launch, collector)
}

func (s *refusingStore) ReleasePasses(ctx context.Context, turnID string, r PassRelease) (bool, error) {
	if s.called("ReleasePasses") {
		return false, errRefusedCall
	}
	return s.inner.ReleasePasses(ctx, turnID, r)
}

func (s *refusingStore) CollectPasses(ctx context.Context, turnID string, c PassCollection) (PendingRun, bool, error) {
	if s.called("CollectPasses") {
		return PendingRun{}, false, errRefusedCall
	}
	return s.inner.CollectPasses(ctx, turnID, c)
}

func (s *refusingStore) ClearEnd(ctx context.Context, turnID string, owed json.RawMessage) (bool, error) {
	if s.called("ClearEnd") {
		return false, errRefusedCall
	}
	return s.inner.ClearEnd(ctx, turnID, owed)
}
