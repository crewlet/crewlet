package livestate

import (
	"cmp"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/decision"
)

// The in-flight executors.
//
// TWO SOURCES, and neither is enough alone. The lifecycle EVENTS make the
// panel live, but the stream is lossy and in-memory: a process that came up
// mid-run never saw its start, one that missed a completion kept a ghost for
// good. The DURABLE RUN RECORD in the coordination store is the truth about
// which runs exist, so it is read at boot and every [ReconcileInterval], and
// what it says replaces what the events built — except where an event is newer
// than the read. No age-out: a run parked on a question for days must stay.

// ReconcileInterval is how often the durable run record is read back over the
// live set.
//
// THIRTY SECONDS, because it bounds only the rare case of an event that never
// arrived: how long a run whose completion was lost can be drawn as running.
// It costs one coordination-store listing per node per interval, the same read
// the `executors` question makes; half a minute is inside the time a person
// watching the panel would take to act.
const ReconcileInterval = 30 * time.Second

// heldExecutor is one run in the live set, and when THIS PROCESS last learned
// something about it — on its own clock, so the reconcile compares two instants
// read off one clock rather than a publisher's against a store's.
type heldExecutor struct {
	entry ExecutorEntry
	seen  time.Time
}

// runKey is one launch of a turn's run, the key its end is held by: a turn may
// launch more than once (a relaunch after an answer), and an ending names the
// launch it ended ([types.ExecutorFinished.LaunchID] and its siblings).
func runKey(turnID, launch string) string { return turnID + "|" + launch }

// runEnding reports whether an event of this type ends a run's launch, but for
// a job given up unreached, which [LiveState.Apply] moves nothing by.
func runEnding(eventType string) bool {
	switch eventType {
	case "executor_finished", "executor_failed", "executor_stopped", "executor_passes_over":
		return true
	}
	return false
}

// endingKey is the key a REPEAT of an ending is known by. A run's LOSS AND ITS
// STOP have one of their own: a run whose job ended can still be lost, its box
// not read back, or be stopped before its turn resumes, which repeats nothing.
func endingKey(eventType, turnID, launch string) string {
	key := runKey(turnID, launch)
	if eventType == "executor_failed" || eventType == "executor_stopped" {
		return key + "|run"
	}
	return key
}

// repeatedEnding reports whether env is an ending the set was already moved by.
func (s *LiveState) repeatedEnding(env Envelope, payload map[string]any) bool {
	return runEnding(env.Type) &&
		s.endedRuns.has(endingKey(env.Type, str(payload, "turn_id"), str(payload, "launch_id")), s.clock())
}

// launchEnded reports whether any ending of the launch was seen.
func (s *LiveState) launchEnded(turnID, launch string) bool {
	now := s.clock()
	return s.endedRuns.has(runKey(turnID, launch), now) ||
		s.endedRuns.has(endingKey("executor_failed", turnID, launch), now)
}

// leaveFinishing drops turnID's run from the set where it holds launch
// finishing, reporting whether it did.
func (s *LiveState) leaveFinishing(turnID, launch string) bool {
	held := s.executors[turnID]
	if held == nil || held.entry.Status != ExecutorFinishing || held.entry.LaunchID != launch {
		return false
	}
	s.endedRuns.put(runKey(turnID, launch), s.clock())
	delete(s.executors, turnID)
	return true
}

// runEnd is what the set made of a run's ending, by the launch it names.
type runEnd int

const (
	// endUnheld: the set holds no run of the turn.
	endUnheld runEnd = iota
	// endHeld: the ending names the launch the set held, which left it.
	endHeld
	// endLeft: the set holds another launch of the turn, so the ending is of
	// one the turn has left — a repeat, at any age — and moves nothing.
	endLeft
)

// applySandbox maintains the in-flight sandbox set from one lifecycle event,
// and reports what it made of an ending.
func (s *LiveState) applySandbox(env Envelope, payload map[string]any) runEnd {
	turnID := str(payload, "turn_id")
	if turnID == "" {
		return endUnheld
	}
	switch env.Type {
	case "executor_finished", "executor_failed", "executor_stopped", "executor_passes_over":
		// A TURN THAT ENDED WHILE ITS HARNESS RUNS ITS PASSES after it keeps
		// its entry, finishing, until their end is announced (ADR-2865).
		if env.Type == "executor_finished" && flag(payload, "finishing") {
			if held := s.executors[turnID]; held != nil && held.entry.LaunchID == str(payload, "launch_id") {
				held.entry.Status, held.seen = ExecutorFinishing, s.clock()
				held.entry.QuestionWaits = false
			}
			return endUnheld
		}
		// A FAILED OR STOPPED RUN LEAVES THE SET AS A FINISHED ONE DOES, at
		// once, or a lost run reads as running until an age-out and a stop
		// until the next reconcile. ONLY THE LAUNCH IT NAMES: a turn
		// launches again after a resume, and the sandbox retries an owed
		// ending until it lands, so a repeat can arrive past the end mark's
		// horizon while the turn's next launch runs.
		launch := str(payload, "launch_id")
		s.endedRuns.put(runKey(turnID, launch), s.clock())
		s.endedRuns.put(endingKey(env.Type, turnID, launch), s.clock())
		s.leaveEnding(turnID)
		switch held := s.executors[turnID]; {
		case held == nil:
			return endUnheld
		case held.entry.LaunchID != launch:
			return endLeft
		}
		delete(s.executors, turnID)
		if env.Type == "executor_finished" {
			s.noteJobOver(str(payload, "agent_id"), turnID, launch)
		}
		return endHeld

	case "executor_answered":
		// AN ANSWER THE RUN CARRIES ON WITH, or its question withdrawn as the
		// engine ended it: its question waits on nobody now, which a run held
		// open shows at once rather than at the next reconcile, its status
		// running throughout (ADR-0213). Only the question it answers.
		held := s.executors[turnID]
		if outcome := str(payload, "outcome"); held != nil && (outcome == "resumed" || outcome == "withdrawn") &&
			str(payload, "launch_id") == held.entry.AskedIn {
			held.entry.QuestionWaits, held.entry.AskedIn = false, ""
		}
		return endUnheld

	case "executor_launched":
		before := s.executors[turnID]
		s.executors[turnID] = &heldExecutor{seen: s.clock(), entry: ExecutorEntry{
			TurnID:      turnID,
			Role:        str(payload, "role"),
			AgentHandle: str(payload, "agent_handle"),
			AgentID:     str(payload, "agent_id"),
			Harness:     str(payload, "harness"),
			ProviderKey: str(payload, "provider_key"),
			Model:       str(payload, "model"),
			SandboxID:   str(payload, "sandbox_id"),
			Task:        str(payload, "task"),
			Emails:      env.Emails,
			Status:      ExecutorRunning,
			StartedAt:   env.Timestamp,
			WorkItem:    workItemOf(payload),
			// The node that announced the start is the one that
			// launched the run and drives it.
			Owner:    str(payload, "node"),
			LaunchID: str(payload, "launch_id"),
		}}
		// CARRIED ON IN A MEET BESIDE A QUESTION its person still has: shown as it was,
		// since nothing asks it again.
		if asked := str(payload, "asked_in"); asked != "" && before != nil && before.entry.AskedIn == asked {
			s.executors[turnID].entry.keepQuestion(before.entry)
		}

	default:
		// A clarification request. The start may have been missed — the
		// API can come up mid-run — so a minimal entry is synthesized
		// rather than the signal dropped.
		held := s.executors[turnID]
		if held == nil {
			held = &heldExecutor{entry: ExecutorEntry{
				TurnID:      turnID,
				Role:        str(payload, "role"),
				AgentHandle: str(payload, "agent_handle"),
				AgentID:     str(payload, "agent_id"),
				Harness:     str(payload, "harness"),
				SandboxID:   str(payload, "sandbox_id"),
				Status:      ExecutorRunning,
				StartedAt:   env.Timestamp,
				WorkItem:    workItemOf(payload),
				Owner:       str(payload, "node"),
			}}
			s.executors[turnID] = held
		}
		held.seen = s.clock()
		// WHAT THE RUN READ SINCE ITS LAUNCH, which its question can quote.
		held.entry.Emails = held.entry.Emails.With(env.Emails)
		// A QUESTION PUT WHILE THE RUN IS HELD OPEN leaves it running, its box
		// working: a person is still asked, and nothing is paused (ADR-0213).
		putHeld := flag(payload, "held")
		if !putHeld {
			held.entry.Status = ExecutorAwaiting
		}
		held.entry.QuestionWaits = true
		held.entry.Question = str(payload, "question")
		held.entry.QuestionContext = str(payload, "question_context")
		held.entry.Decision = decisionOf(payload)
		held.entry.Questions = questionsOf(payload)
		held.entry.Audience = str(payload, "audience")
		held.entry.AudienceHandles = handlesOf(payload, "audience_handles")
		held.entry.AudienceAdministrators = flag(payload, "audience_administrators")
		// THE QUESTION'S JOB AND ITS HELD CALL, so the answer offered is
		// the one the engine takes; an older publisher's names neither.
		if launch := str(payload, "launch_id"); launch != "" {
			held.entry.LaunchID = launch
		}
		held.entry.AskedIn = held.entry.LaunchID
		held.entry.HeldCall = heldCallOf(payload)
		// A parked run collected its question and paused its box to wait: the
		// question is published once the box is held, so its instant is
		// the pause's until the record's own reading replaces it.
		if !putHeld {
			held.entry.PausedAt = env.Timestamp
		}
	}
	return endUnheld
}

// keepQuestion puts on e the question before's run asked, as its person still has it, and what the
// run held of its agent's emails as it asked, which the question can quote.
func (e *ExecutorEntry) keepQuestion(before ExecutorEntry) {
	e.Emails = e.Emails.With(before.Emails)
	e.Question, e.QuestionContext, e.Decision = before.Question, before.QuestionContext, before.Decision
	e.Questions, e.Audience, e.AudienceHandles = before.Questions, before.Audience, before.AudienceHandles
	e.AudienceAdministrators = before.AudienceAdministrators
	e.QuestionWaits, e.AskedIn = before.QuestionWaits, before.AskedIn
}

// ReconcileExecutors replaces the live set with what the durable run record
// holds, read at `asOf` on this process's clock, and reports what moved.
// THE RECORD WINS, except for events learned AFTER the read began:
//   - a run the set holds and the record does not is dropped, unless its last
//     event arrived after the read began;
//   - a run the record holds is put in as the record states it, unless its
//     entry changed after the read began or its launch's ENDING was already
//     seen: the record lags a run's end.
//
// The end marks are not pruned to the runs the record lists: a mark is also
// what makes a repeat of the ending a no-op, which a repeat announced after
// the record dropped the run still needs. The cap bounds them.
func (s *LiveState) ReconcileExecutors(records []ExecutorRecord, asOf time.Time) (change Change) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// THE RECORD IS WHAT A SEAT'S RUNS ARE READ FROM, so a reconcile that
	// moves a run moves its seat's state too — a run that waited on a
	// question for longer than this process has been up is found here.
	before := s.states()
	defer s.noteMoved(before, &change)
	s.runsRead = true
	s.reconcileEndings(records, asOf)

	listed := make(map[string]ExecutorRecord, len(records))
	for _, rec := range records {
		if rec.Ending == nil && rec.Entry.TurnID != "" && rec.Entry.Status.Valid() {
			listed[rec.Entry.TurnID] = rec
		}
	}
	moved := false
	for turnID, held := range s.executors {
		if _, ok := listed[turnID]; ok || !held.seen.Before(asOf) {
			continue
		}
		delete(s.executors, turnID)
		moved = true
	}
	for turnID, rec := range listed {
		if s.launchEnded(turnID, rec.LaunchID) {
			continue
		}
		held := s.executors[turnID]
		if held != nil && !held.seen.Before(asOf) {
			continue
		}
		entry := rec.Entry
		if held != nil {
			// What only the announcement carries survives the record:
			// the start event's one-line summary of the brief, and the
			// instant it was published.
			entry.Task = cmp.Or(held.entry.Task, entry.Task)
			entry.StartedAt = cmp.Or(held.entry.StartedAt, entry.StartedAt)
			if sameEntry(held.entry, entry) {
				continue
			}
		}
		s.executors[turnID] = &heldExecutor{entry: entry, seen: asOf}
		moved = true
	}
	change.Executors = moved
	return change
}

// ActiveExecutors returns in-flight detached jobs, oldest-first.
//
// Oldest-first so the longest-running job — the one most likely to need
// attention, such as one blocked on a clarification — sorts to the top of the
// panel. NOTHING IS AGED OUT: a run leaves the set when it ends or when the
// durable record stops holding it, never because it has been running long,
// since a run parked on a question can rightly wait for days.
func (s *LiveState) ActiveExecutors() []ExecutorEntry {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]ExecutorEntry, 0, len(s.executors))
	for _, held := range s.executors {
		entry := held.entry
		entry.WorkItem = cloneItem(entry.WorkItem)
		entry.AudienceHandles = slices.Clone(entry.AudienceHandles)
		if entry.HeldCall != nil {
			held := *entry.HeldCall
			entry.HeldCall = &held
		}
		out = append(out, entry)
	}
	slices.SortFunc(out, func(a, b ExecutorEntry) int {
		return cmp.Or(newStamp(a.StartedAt).chronological(newStamp(b.StartedAt)),
			strings.Compare(a.TurnID, b.TurnID))
	})
	return out
}

// sameEntry reports whether two entries say the same thing: the item compared
// by value rather than by pointer, and the question's audience as a list, an
// empty one the same as none.
//
// FIELD BY FIELD THROUGH reflect, because the audience is a slice and a struct
// holding one cannot be compared with `==`: a hand-written list of fields here
// would be a second list of the entry's fields, which a field added later
// would be missing from — and a field missing from this comparison is a change
// the reconcile never pushes.
func sameEntry(a, b ExecutorEntry) bool {
	if len(a.AudienceHandles) == 0 {
		a.AudienceHandles = nil
	}
	if len(b.AudienceHandles) == 0 {
		b.AudienceHandles = nil
	}
	return reflect.DeepEqual(a, b)
}

// heldCallOf reads the call a run's question holds for approval off its
// announcement, nil for a question about no call, or one whose call names no
// id, which nothing could answer.
func heldCallOf(payload map[string]any) *HeldCall {
	m := mapping(payload, "held_call")
	if m == nil || str(m, "id") == "" {
		return nil
	}
	return &HeldCall{
		ID: str(m, "id"), Server: str(m, "server"), Tool: str(m, "tool"),
		Raw: str(m, "raw"), Digest: str(m, "digest"), HeldAt: str(m, "held_at"),
	}
}

// decisionOf reads the choice a run's question offers off its announcement,
// nil for an open question or one this build cannot read as a decision: the
// question and its context still reach the screen, and the record the next
// reconcile reads supplies the rest.
func decisionOf(payload map[string]any) *decision.Decision {
	raw, ok := payload["decision"]
	if !ok || raw == nil {
		return nil
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var d decision.Decision
	if json.Unmarshal(encoded, &d) != nil || len(d.Options) == 0 {
		return nil
	}
	return &d
}

// handlesOf reads the seat handles an announcement lists under key.
func handlesOf(payload map[string]any, key string) []string {
	listed, _ := payload[key].([]any)
	var handles []string
	for _, v := range listed {
		if handle, ok := v.(string); ok && handle != "" {
			handles = append(handles, handle)
		}
	}
	return handles
}

// questionsOf reads the several questions a run asked at once off its announcement,
// nil for one that asked one, or for any this build cannot read ([decisionOf]).
func questionsOf(payload map[string]any) []decision.Question {
	encoded, err := json.Marshal(payload["questions"])
	if err != nil {
		return nil
	}
	var questions []decision.Question
	if json.Unmarshal(encoded, &questions) != nil || decision.ValidateQuestionsAt("", questions) != nil {
		return nil
	}
	return questions
}
