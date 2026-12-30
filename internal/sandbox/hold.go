package sandbox

import (
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/toolname"
)

// # A run held open by what its agent left running
//
// A run's main agent can end its turn with sub-agents or shells still at work.
// Its box then asks the engine what to do ([RunHold.Next]), naming them, and
// the engine answers from what the agent chose (`finish_run`), asks the agent,
// or applies the default policy: sub-agents are waited for, shells end with
// the run. The state is on the run's row, so any node answers the same.
//
// NOTHING BOUNDS A HOLD IN ALL. Every check interval the agent is asked again,
// and the hold goes on only while it answers that it should. See ADR-0213.

// workLeftRunning is what a run is told of the choice its agent makes before it
// ends its turn, and of what happens where it makes none, written for tools, the
// names the run is listed ([buildSystem]): said in its standing instructions as
// well as in the tool's description, since a harness may show its tools only
// once they are searched, and only to a run listed `finish_run`, which its
// bridge lists where its box asks. Not in the seat's executor prompt, which is
// written before a launch picks the member of the chain whose box runs it
// (ADR-0214). shellLimit is its harness's own bound on a shell ([ShellLimiter]),
// which it has to know before it starts one.
func workLeftRunning(tools []string, shellLimit string) string {
	if !slices.Contains(tools, toolname.FinishRun) {
		return ""
	}
	return "## Work still running when you finish\n" +
		"Where sub-agents or shells still run as you end your turn, say with `" + toolname.FinishRun +
		"` whether they are stopped or waited for. Unsaid, sub-agents are waited for and shells are stopped." +
		strings.TrimRight(" "+shellLimit, " ")
}

// WorkKind is what a piece of background work is.
type WorkKind string

// The kinds of background work a harness reports.
const (
	WorkSubagent WorkKind = "subagent"
	WorkShell    WorkKind = "shell"
	// WorkUnknown is what a kind this build does not know is kept as: a newer
	// box's. It holds a run as a sub-agent does, which loses nothing.
	WorkUnknown WorkKind = "unknown"
)

// Valid reports whether k is a kind this build knows.
func (k WorkKind) Valid() bool { return k == WorkSubagent || k == WorkShell }

// HeldWork is one piece of background work a run's main agent left running, as
// its harness names it. Its name is the agent's own words: a command line, a
// sub-agent's description.
type HeldWork struct {
	ID   string   `json:"id"`
	Kind WorkKind `json:"kind"`
	Name string   `json:"name,omitempty" untrusted:"name"`
}

// MaxHeldWork and MaxWorkIDBytes bound what a hold keeps of the work a box
// lists, on the run's row ([holdRowBytes]). Sixty-four pieces is past what a
// turn leaves running; an id is a harness's own, the longest measured a
// conversation's uuid with a task's number, 44 bytes.
const (
	MaxHeldWork    = 64
	MaxWorkIDBytes = 80
)

// ValidWorkID reports whether id can name a piece of work: plain characters
// within [MaxWorkIDBytes], so it is written as it is and an agent can repeat it,
// and nothing [redact.Secrets] would change, as a [HeldName] is kept.
func ValidWorkID(id string) bool {
	return id != "" && len(id) <= MaxWorkIDBytes && !strings.ContainsFunc(id, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune("-_.:/", r)
	}) && redact.Secrets(id) == id
}

// WorkID is the id a hold knows a piece of work by: its box's own where that is
// plain, else a stand-in derived from it with key, which the engine keeps, so the
// same work has the same id in every report. Empty for work given none, which
// nothing could tell from other work, or from itself under another name.
func WorkID(id string, key []byte) string {
	if id == "" || ValidWorkID(id) {
		return id
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id))
	return "work-" + hex.EncodeToString(mac.Sum(nil)[:8])
}

// keptWork is the work a hold is decided over: the first [MaxHeldWork] of it,
// what holds a run with no choice made ahead of shells.
func keptWork(work []HeldWork) []HeldWork {
	if len(work) <= MaxHeldWork {
		return work
	}
	kept := slices.Clone(work)
	rank := func(w HeldWork) int {
		if w.Kind == WorkShell {
			return 1
		}
		return 0
	}
	slices.SortStableFunc(kept, func(a, b HeldWork) int { return cmp.Compare(rank(a), rank(b)) })
	return kept[:MaxHeldWork]
}

// HoldChoice is what an agent chose for the work it leaves running. The zero
// value is no choice.
type HoldChoice string

// The choices `finish_run` takes.
const (
	HoldEnd      HoldChoice = "end"
	HoldKeepOpen HoldChoice = "keep_open"
)

// Valid reports whether c is a choice an agent can make.
func (c HoldChoice) Valid() bool { return c == HoldEnd || c == HoldKeepOpen }

// HoldBy is whose choice a hold is.
type HoldBy string

// Who a run is held by: its agent's choice, or the default policy where the
// agent made none.
const (
	HeldByAgent   HoldBy = "agent"
	HeldByDefault HoldBy = "default"
)

// Valid reports whether b is a holder this build knows.
func (b HoldBy) Valid() bool { return b == HeldByAgent || b == HeldByDefault }

// HoldDo is what a box does next.
type HoldDo string

// The answers a box is given: put the engine's note in front of the main
// agent, look again later, or end the run.
const (
	HoldSay  HoldDo = "say"
	HoldWait HoldDo = "hold"
	HoldStop HoldDo = "end"
)

// HoldWhy is why the engine answered as it did: what a note says first, and
// how an ended run's work is marked.
type HoldWhy string

// Why a note is said or a run ended.
const (
	// WhyUnchosen: work runs that the agent has chosen nothing for.
	WhyUnchosen HoldWhy = "unchosen"
	// WhyFinished: something the agent waited for finished, or something of its
	// own ended before it rested, and its harness does not tell it; or, ending,
	// everything it waited for did.
	WhyFinished HoldWhy = "finished"
	// WhyCheck: the check came due; or, ending, went unanswered.
	WhyCheck HoldWhy = "check"
	// WhyChosen: the agent chose to end the run.
	WhyChosen HoldWhy = "chosen"
	// WhyDefault: the agent chose nothing, so the default policy ended it.
	WhyDefault HoldWhy = "default"
	// WhyUnlisted: the agent chose to wait for work that its box does not list,
	// which finished before its turn ended or never had that id.
	WhyUnlisted HoldWhy = "unlisted"
	// WhyAsked: the agent asked a person, and the run waits for nothing any more,
	// so it ends and parks on the question, unanswered.
	WhyAsked HoldWhy = "asked"
	// WhySpent: a sub-agent still worked with no step left under the run's cap,
	// which its next request would have passed.
	WhySpent HoldWhy = "spent"
	// WhyAnswered: the person answered the question the agent asked while held;
	// or, ending, a box that can take no note ends with the answer still to give.
	WhyAnswered HoldWhy = "answered"
)

// holdAsks is how many times an agent is asked what to do with work it chose
// nothing for before the default policy applies: a turn that ended without the
// tool is asked once more. A check is asked once.
const holdAsks = 2

// holdAskSteps is the agent steps one ask costs, the tool's call and the
// turn's end: a run with fewer left under its cap is not asked.
const holdAskSteps = 2

// RunHold is the state of one job's hold, on its run's row. The zero value is
// a job that has not been held.
type RunHold struct {
	// Launch is the job this is the hold of: a later job's starts afresh.
	Launch string `json:"launch,omitempty"`

	// What a person is shown of a run being held, empty for one that is not:
	// when the hold began, which no later ask moves; the work waited for,
	// bounded, and how many more there are; when the agent is next asked; and
	// whose choice the hold is. Both times are the runs bucket's clock's.
	HeldSince   coord.Stored[coord.InRuns] `json:"held_since,omitzero"`
	HeldFor     []HeldWork                 `json:"held_for,omitempty"`
	HeldForMore int                        `json:"held_for_more,omitempty"`
	NextCheckAt coord.Stored[coord.InRuns] `json:"next_check_at,omitzero"`
	HoldBy      HoldBy                     `json:"hold_by,omitempty"`

	// HeardAt is when the box last reported, which is what says it still can
	// (heldsilent.go): zero for one told to end.
	HeardAt coord.Stored[coord.InRuns] `json:"heard_at,omitzero"`

	// AskedAt is when the job's question was recorded ([PendingStore.RecordAsk]),
	// zero for a job that asked nothing: a report its box tried at rest after it
	// ends the run though none landed ([HeldAsked]).
	AskedAt coord.Stored[coord.InRuns] `json:"asked_at,omitzero"`

	// AskedIn is the job that asked the question this one was carried on beside
	// (meetbeside.go), empty where the job asked it itself: the name the question
	// keeps ([PendingRun.QuestionJob]).
	AskedIn string `json:"asked_in,omitempty"`

	// WaitsFrom is when a job carried on beside its question ended and the run went
	// back to waiting for its person ([PendingRun.CountedPark]): zero while it works.
	WaitsFrom time.Time `json:"waits_from,omitzero"`

	// PutAt is when an engine claimed putting the job's question to its audience
	// while the run is held, and Put that it did ([PendingStore.ClaimPut],
	// [PendingStore.MarkPut]). Answered is a put question answered, its answer
	// the run's ([PendingStore.RecordAnswer]); AnswerSaid the say that hands it to
	// the agent, and AnswerTaken that the box took that say. One the box never
	// took resumes the run at its collection. The coordination store holds them,
	// on the run's row: the whole company has to agree on them now.
	PutAt       coord.Stored[coord.InRuns] `json:"put_at,omitzero"`
	Put         bool                       `json:"put,omitempty"`
	Answered    bool                       `json:"answered,omitempty"`
	AnswerSaid  int                        `json:"answer_said,omitempty"`
	AnswerTaken bool                       `json:"answer_taken,omitempty"`

	// Withdrawn is the job's question as the engine's end withdrew it, written
	// with the row's question cleared ([PendingStore.WithdrawQuestion]); empty for
	// one it did not. The mark that the withdrawal is decided: no later collection
	// parks on it, and each names it in the run's report and, put, announces it
	// withdrawn ([Coordinator.withdrawAsked]). AskedAt and PutAt stay for that
	// announcement's identity ([withdrawnRecord]).
	Withdrawn string `json:"withdrawn,omitempty"`

	// Ended is why the box was told to end, which it is told again however
	// often it asks; empty for a job that was not. Stragglers is how many may still ask
	// a model once the run's own agent asks nothing more ([RunHold.Straggling]).
	Ended      HoldWhy `json:"ended,omitempty"`
	Stragglers int     `json:"stragglers,omitempty"`

	// Choice is what the agent chose, WaitFor the work it named (none is all
	// of it) and then what the run is held for, and Covers the work the choice
	// was made for: of what the box lists next after it, a choice being made
	// while the turn still runs, what no later turn started ([RunHold.chosenFor]).
	Choice  HoldChoice `json:"choice,omitempty"`
	WaitFor []string   `json:"wait_for,omitempty"`
	Covers  []string   `json:"covers,omitempty"`
	Covered bool       `json:"covered,omitempty"`

	// Since is when the interval being held began, the instant of the choice where
	// there is one, and AskAfter the agent's own shorter wait in seconds, zero for
	// the check's.
	Since    coord.Stored[coord.InRuns] `json:"interval_since,omitzero"`
	AskAfter int                        `json:"ask_after,omitempty"`

	// Said counts the notes given to the box, so one whose answer was lost is
	// given again under the same number; Why is the last one's reason, Open
	// whether it is yet to be answered, SaidAt when it was first given, Named
	// the work it names ([WhyFinished], [WhyUnlisted]), and Unanswered the asks
	// in a row that got no choice.
	Said       int                        `json:"said,omitempty"`
	Why        HoldWhy                    `json:"why,omitempty"`
	Open       bool                       `json:"open,omitempty"`
	SaidAt     coord.Stored[coord.InRuns] `json:"said_at,omitzero"`
	Named      []string                   `json:"named,omitempty"`
	Unanswered int                        `json:"unanswered,omitempty"`

	// asked is whether the job's question is on the row, nobody whether the
	// engine answers it itself, and call whether it is a held call's, which
	// runs on its answer, as [PendingRun.JobHold] reads them.
	asked, nobody, call bool

	// Extra is every key of the hold this build does not know (wirekeys.go).
	Extra map[string]json.RawMessage `json:"-"`
}

// MarshalJSON writes the hold with the keys a later build added to it.
func (h RunHold) MarshalJSON() ([]byte, error) {
	type plain RunHold
	return marshalCarrying(plain(h), wireKeys(reflect.TypeFor[RunHold]()), h.Extra)
}

// UnmarshalJSON reads the hold and keeps the keys this build does not know.
func (h *RunHold) UnmarshalJSON(raw []byte) error {
	type plain RunHold
	p := plain(*h)
	extra, err := unmarshalCarrying(raw, &p, wireKeys(reflect.TypeFor[RunHold]()))
	if err != nil {
		return err
	}
	*h = RunHold(p)
	h.Extra = extra
	return nil
}

// JobHold is the hold of the job the run holds now: the zero hold where the
// record's is an earlier job's, which a relaunch carries.
func (r PendingRun) JobHold() RunHold {
	var h RunHold
	if r.Hold != nil && r.Hold.Launch == r.LaunchID {
		h = *r.Hold
	}
	// AN ANSWERED QUESTION HOLDS NOTHING MORE, though it stays on the row until
	// the box takes the answer, so a decline can wait on it again.
	h.asked, h.nobody, h.call = r.asked() && !h.Answered, r.EngineAnswers(), r.HeldCall != nil
	return h
}

// personAsked reports whether the job's question is a person's own to answer
// in words, which holds the run on: a held call's runs on its answer, and a
// call's or another run's the engine answers, so each parks the run instead.
func (h RunHold) personAsked() bool { return h.asked && !h.nobody && !h.call }

// ParksOnAnswer reports whether the job asked what only the run's end puts (a
// held call, or a question the engine answers), so it parks on it and chooses
// nothing more ([RunHold.Choose]); a person's question keeps the hold.
func (h RunHold) ParksOnAnswer() bool { return h.asked && !h.personAsked() }

// Asked reports whether the job's question waits for an answer
// ([PendingStore.RecordAsk]). A person's question holds the run on for what
// still runs, and parks it once nothing does; a call's or another run's ends it
// for that ([RunHold.Choose]).
func (h RunHold) Asked() bool { return h.asked }

// ToPut reports whether a person's question is still to be put to its
// audience while the run is held: claimed by no engine, or claimed and not
// yet put, which any engine finishes, the publish keyed so a repeat is one.
func (h RunHold) ToPut() bool { return h.personAsked() && h.Ended == "" && !h.Put }

// putClaimed reports whether an engine claimed putting the question to its
// audience ([RunHold.PutAt]): its announcement may be out, whether or not the
// put was marked, so the person may have it.
func (h RunHold) putClaimed() bool { return h.Put || !h.PutAt.IsZero() }

// HoldReport is what a box says as its main agent rests with work running.
type HoldReport struct {
	// Work is what still runs.
	Work []HeldWork
	// TurnAges is how long ago the main agent's turn that started a piece of work
	// opened, by the work's id: none for a piece whose box doesn't say. A TURN IS
	// FROM REST TO REST, however many requests it makes. An age, so that no
	// instant of the box's clock is held against the store's.
	TurnAges map[string]time.Duration
	// Wakes is the ids of the shells whose end their harness tells a sub-agent of,
	// which then works again: at the run's end, or its cap's, each is one at work.
	Wakes map[string]bool
	// Untold is the ids of what ended and nobody tells the agent of: its box keeps
	// its harness from it, or its harness opens no turn on it. So every note names
	// them ([HoldAnswer.Untold]). At most [MaxHeldWork], each a [WorkID].
	Untold []string
	// Working is a box whose main agent has a turn: it says only that it is
	// there, and nothing is decided until the agent rests.
	Working bool
	// Said is the number of the last note the main agent was given, whose
	// turn has ended; zero for none.
	Said int
	// Tells is whether the harness itself opens a turn for its main agent on
	// each finish, so the engine need not say it.
	Tells bool
	// StepsLeft is the agent steps left under the run's cap, each request
	// counted as it is made; negative for a run with none. ONE AND NOT NONE WHILE
	// THE LAST ALLOWED IS STILL BEING ANSWERED: at none a run waits for no
	// sub-agent, and to end it then would cut that request off.
	StepsLeft int
	// Deaf is a box that cannot put a note in front of a resting agent.
	Deaf bool
}

// HoldAnswer is what the engine tells the box.
type HoldAnswer struct {
	Do  HoldDo
	Why HoldWhy
	// Said numbers the note to say, and Named is the work it names.
	Said  int
	Named []string
	// Untold is what else ended that the note tells of, whatever it is for
	// ([HoldReport.Untold]).
	Untold []string
	// Stands is the choice that holds for some of the work a [WhyUnchosen] note
	// lists whether or not it is answered, Waits what of it a HoldKeepOpen waits
	// for, and Named the work it was not made for. Empty where the default policy
	// has all that is listed.
	Stands HoldChoice
	Waits  []string
	// Wait is how long until the hold is next due, for a box told to hold or
	// given a note.
	Wait time.Duration
}

// asking is how much of the report's work can still ask a model: each sub-agent, each
// piece of a kind this build does not know, and each shell that wakes a sub-agent.
func (r HoldReport) asking() int {
	n := 0
	for _, w := range r.Work {
		if w.Kind != WorkShell || r.Wakes[w.ID] {
			n++
		}
	}
	return n
}

// Choose records what the agent chose, for what the box lists next that no later
// turn started. A job told to end keeps its end, and one stopped for a held call,
// a call or another run chooses nothing; a person's question leaves it to the agent.
func (h RunHold) Choose(choice HoldChoice, waitFor []string, askAfter time.Duration,
	now coord.StoreNow[coord.InRuns]) RunHold {

	if h.Ended != "" || h.ParksOnAnswer() {
		return h
	}
	h.Choice, h.WaitFor = choice, slices.Clone(waitFor)
	h.Covers, h.Covered = nil, false
	h.Since, h.AskAfter = coord.StoredOn[coord.InRuns](now.Shown()), int(askAfter/time.Second)
	h.Open, h.Named, h.Unanswered = false, nil, 0
	return h
}

// chosenFor is the ids of report's work that the choice was made for: all but what a
// turn the harness opened itself after the choice started, before its box first
// reported at rest. The agent had nothing of it to choose for, so it is asked about.
// What the agent named is always its choice's, and so is work whose box doesn't say
// which turn started it. A report that took long to come makes a turn look younger by
// as much, so it errs towards asking again.
func (h RunHold) chosenFor(report HoldReport, now coord.StoreNow[coord.InRuns]) []string {
	ids := make([]string, 0, len(report.Work))
	for _, w := range report.Work {
		age, said := report.TurnAges[w.ID]
		if said && h.Since.StoodFor(now, age) && !slices.Contains(h.WaitFor, w.ID) {
			continue
		}
		ids = append(ids, w.ID)
	}
	return ids
}

// unheld reports whether nothing ever held the run open: no choice, no note, no
// work waited for.
func (h RunHold) unheld() bool {
	return h.HeldSince.IsZero() && h.Choice == "" && !h.Open && h.Said == 0 && len(h.WaitFor) == 0
}

// Next is the hold after report, and what the box is told. check is the seat's
// check interval.
func (h RunHold) Next(report HoldReport, check time.Duration, now coord.StoreNow[coord.InRuns]) (RunHold, HoldAnswer) {
	if h.Ended != "" {
		return h, HoldAnswer{Do: HoldStop, Why: h.Ended}
	}
	report.Untold = h.untold(report)
	if len(report.Work) == 0 && len(report.Untold) == 0 && !report.Working && h.unheld() && (!h.asked || h.nobody) &&
		!h.Answered {
		// NOTHING RUNS AND NOTHING WAS HELD: a box at rest asks only whether its
		// agent asked a person, or has an answer to be given. Answered and left as
		// it was, since recorded, the end would stop the work a later turn of the
		// same job starts.
		return h, HoldAnswer{Do: HoldStop, Why: WhyFinished}
	}
	h.HeardAt = coord.StoredOn[coord.InRuns](now.Shown())
	if report.Working {
		// ITS AGENT IN A TURN, unpaced: a working box reports early on any change.
		return h, HoldAnswer{Do: HoldWait, Wait: check}
	}
	report.Work = keptWork(report.Work)
	next, answer := h.decide(report, check, now)
	switch answer.Do {
	case HoldSay:
		next = next.listed(answer.Why, report.Work)
		if answer.Why == WhyUnchosen {
			answer.Stands, answer.Waits, answer.Named = next.standing(report.Work)
		}
		answer.Wait = check
		answer.Untold = slices.DeleteFunc(report.Untold, func(id string) bool { return slices.Contains(answer.Named, id) })
	case HoldStop:
		none := coord.Stored[coord.InRuns]{}
		next.HeldSince, next.NextCheckAt, next.HeardAt = none, none, none
		next.HeldFor, next.HeldForMore, next.HoldBy = nil, 0, ""
		next.Ended, next.Stragglers = answer.Why, max(report.asking(), next.Stragglers)
	}
	return next, next.paced(answer)
}

// listed is the hold once a note for why has listed work to the agent. A
// [WhyUnlisted] note says silence keeps the run open for all it lists, a later
// turn's work among it and what started since the note before, so that is what
// the choice covers from then on. Added to what the run waits for, never in its
// place: a piece that ended meanwhile is still to be told of.
func (h RunHold) listed(why HoldWhy, work []HeldWork) RunHold {
	if why != WhyUnlisted {
		return h
	}
	h.Covers, h.WaitFor = slices.Clone(h.Covers), slices.Clone(h.WaitFor)
	for _, w := range work {
		if !slices.Contains(h.Covers, w.ID) {
			h.Covers = append(h.Covers, w.ID)
		}
		if !slices.Contains(h.WaitFor, w.ID) {
			h.WaitFor = append(h.WaitFor, w.ID)
		}
	}
	return h
}

// standing is what the agent chose where that holds for some of work, what of it the
// run waits for, and the rest of work, which the choice was not made for.
func (h RunHold) standing(work []HeldWork) (choice HoldChoice, waits, rest []string) {
	for _, w := range work {
		switch {
		case !slices.Contains(h.Covers, w.ID):
			rest = append(rest, w.ID)
			continue
		case slices.Contains(h.WaitFor, w.ID):
			waits = append(waits, w.ID)
		}
		choice = h.Choice
	}
	if choice == "" {
		return "", nil, nil
	}
	return choice, waits, rest
}

// canAsk reports whether the box can put a note in front of the agent, and the
// agent has the steps to act on it.
func (h RunHold) canAsk(report HoldReport) bool {
	return !h.ParksOnAnswer() && !report.Deaf && (report.StepsLeft < 0 || report.StepsLeft >= holdAskSteps)
}

// untold is what of report ended with the agent still to be told: nothing once
// it chose to end or can take no note, and nothing its last note named, or a box
// that lists it on would be told of it for good.
func (h RunHold) untold(report HoldReport) []string {
	if report.Working || h.Choice == HoldEnd || !h.canAsk(report) {
		return nil
	}
	told := h.Why == WhyFinished && h.Said > 0 && report.Said >= h.Said
	return slices.DeleteFunc(slices.Clone(report.Untold), func(id string) bool { return told && slices.Contains(h.Named, id) })
}

// HeldAnswerBeat is the longest a box waits between reports while its run's
// question is put to a person and unanswered: their answer is said at the next
// report, so this is how late it reaches the agent. THIRTY SECONDS, the live
// views' own reconcile interval, at about ten writes of the row per five
// minutes for each run that asks, where [HoldBeat] alone would leave a person's
// answer up to five minutes unread.
const HeldAnswerBeat = 30 * time.Second

// paced is answer with its wait held to [HeldAnswerBeat] while the hold's put
// question waits on its answer: only a report at rest, since a box whose agent
// is in a turn reports early on any change, and a cap there writes nothing new.
func (h RunHold) paced(answer HoldAnswer) HoldAnswer {
	if answer.Do != HoldStop && h.personAsked() && h.Put && h.Ended == "" {
		answer.Wait = min(answer.Wait, HeldAnswerBeat)
	}
	return answer
}

// decide is [RunHold.Next] before an ended hold's shown state is cleared.
func (h RunHold) decide(report HoldReport, check time.Duration, now coord.StoreNow[coord.InRuns]) (RunHold, HoldAnswer) {
	ids := make([]string, len(report.Work))
	for i, w := range report.Work {
		ids[i] = w.ID
	}
	if h.Answered && h.AnswerSaid > 0 && report.Said >= h.AnswerSaid {
		h.AnswerTaken = true
	}
	if h.asked && !h.nobody && (len(ids) == 0 || h.call) {
		// A PERSON'S QUESTION WITH NOTHING LEFT RUNNING parks the run, as one
		// asked unheld does: its answer resumes it. Held, it was put to them
		// at once, and an answer reaches the agent as a note (ADR-0213). A
		// held call runs on its answer, so it parks the run as it always has.
		return h, HoldAnswer{Do: HoldStop, Why: WhyAsked}
	}
	if h.asked && h.nobody {
		// PARKED ON A CALL OF ITS OWN, or on another run: it can go on with nothing
		// until that returns, so it chooses nothing more, and what it chose would
		// keep the result from it. The default policy's end is bounded by the check.
		h.Open, h.Choice, h.WaitFor = false, "", nil
	}
	canAsk := h.canAsk(report)
	if len(report.Untold) > 0 && len(h.WaitFor) > 0 {
		// THE NEXT NOTE TELLS OF THESE, so they are waited for no more. None left is
		// a choice met, never one for all that runs.
		h.WaitFor = slices.DeleteFunc(slices.Clone(h.WaitFor), func(id string) bool { return slices.Contains(report.Untold, id) })
		if len(h.WaitFor) == 0 && !h.Covered {
			h.Covers, h.Covered = h.chosenFor(report, now), true
		}
	}
	tells := h.Why == WhyFinished || h.Why == WhyUnlisted || h.Why == WhyAnswered // worth saying with nothing left running
	if h.Open && (len(ids) > 0 || tells) {
		if report.Said < h.Said && canAsk {
			if h.SaidAt.StoodFor(now, check) {
				// A NOTE THE AGENT WAS NOT GIVEN IN A WHOLE INTERVAL is a check nobody
				// answered, or a box that keeps losing it would be held for good.
				return h, HoldAnswer{Do: HoldStop, Why: WhyCheck}
			}
			// THE NOTE'S ANSWER WAS LOST, or its turn has not ended: said again
			// under its own number, which the box admits once.
			return h, HoldAnswer{Do: HoldSay, Why: h.Why, Said: h.Said, Named: h.Named}
		}
		if h.Why != WhyFinished && h.Why != WhyAnswered {
			h.Unanswered++
		}
		switch {
		case h.Why == WhyCheck:
			return h, HoldAnswer{Do: HoldStop, Why: WhyCheck}
		case h.Why == WhyUnlisted && len(ids) > 0 && canAsk && h.Unanswered < holdAsks:
			return h.say(WhyUnlisted, h.Named, now)
		}
	}
	h.Open = false

	if h.Answered && h.AnswerSaid == 0 {
		// THE PERSON'S ANSWER IS THE AGENT'S NEXT TURN, once no earlier note is
		// still to be taken. A box that can take none ends, and its collection
		// resumes the run with the answer (ADR-0213).
		if !canAsk {
			return h, HoldAnswer{Do: HoldStop, Why: WhyAnswered}
		}
		var said HoldAnswer
		h, said = h.say(WhyAnswered, nil, now)
		h.AnswerSaid = h.Said
		return h, said
	}

	if h.Choice != "" && !h.Covered {
		h.Covers, h.Covered = h.chosenFor(report, now), true
		unlisted := slices.DeleteFunc(slices.Clone(h.WaitFor), func(id string) bool { return slices.Contains(ids, id) })
		if h.Choice == HoldKeepOpen && (len(h.WaitFor) == 0 || len(unlisted) > 0) {
			// AN ID NOBODY LISTS HOLDS THE RUN FOR ALL THE CHOICE COVERS until the
			// agent says which it meant: read as finished, a mistyped one would end
			// the run, and the tool cannot refuse it, since work started in the
			// same turn is not listed yet either.
			h.WaitFor = slices.Clone(h.Covers)
		}
		if len(unlisted) > 0 && canAsk && (len(ids) > 0 || !report.Tells) {
			return h.say(WhyUnlisted, unlisted, now)
		}
	}
	// THE WORK NO CHOICE COVERS is asked about, then left to the default policy:
	// its sub-agents are waited for, its shells end with the run. A choice made
	// before it started says nothing of it.
	asked, unchosen := false, []string(nil)
	for _, w := range report.Work {
		if h.Choice != "" && slices.Contains(h.Covers, w.ID) {
			continue
		}
		asked = true
		if w.Kind != WorkShell {
			unchosen = append(unchosen, w.ID)
		}
	}
	if asked && canAsk && h.Unanswered < holdAsks {
		return h.say(WhyUnchosen, nil, now)
	}

	// WHAT FINISHED OF THE WORK THE RUN WAS HELD FOR, whoever chose it, is told
	// before anything ends on it, or its result would reach nobody.
	var waiting, finished []string
	for _, id := range h.WaitFor {
		if slices.Contains(ids, id) {
			waiting = append(waiting, id)
		} else {
			finished = append(finished, id)
		}
	}
	for _, id := range unchosen {
		if !slices.Contains(waiting, id) {
			waiting = append(waiting, id)
		}
	}
	h.WaitFor = waiting
	if report.Tells {
		finished = nil
	}
	if finished = append(finished, report.Untold...); len(finished) > 0 && canAsk {
		return h.say(WhyFinished, finished[:min(len(finished), MaxHeldWork)], now)
	}
	if len(waiting) == 0 {
		why := WhyDefault
		switch {
		case len(ids) == 0 || h.Choice == HoldKeepOpen:
			why = WhyFinished
		case h.Choice == HoldEnd:
			why = WhyChosen
		}
		return h, HoldAnswer{Do: HoldStop, Why: why}
	}
	if report.StepsLeft == 0 && report.asking() > 0 {
		// A SPENT CAP WAITS FOR NO SUB-AGENT: its next request would take the run past
		// the cap, which fails it whatever its agent answered, and only the run's end
		// stops one. So a shell beside it is waited for no longer either; one alone is.
		if h.personAsked() {
			return h, HoldAnswer{Do: HoldStop, Why: WhyAsked}
		}
		return h, HoldAnswer{Do: HoldStop, Why: WhySpent}
	}
	if report.StepsLeft == 0 {
		// WAITING AT ITS SPENT CAP for a command, whose end nobody can tell its agent of. A
		// request that still comes is a sub-agent's, which a command of its own woke: not
		// every harness lists such a command.
		h.Stragglers = 1
	}

	if h.Since.IsZero() {
		h.Since = coord.StoredOn[coord.InRuns](now.Shown())
	}
	interval := check
	if own := time.Duration(h.AskAfter) * time.Second; own > 0 {
		interval = min(own, check)
	}
	h.show(report.Work, waiting, interval, now)
	if h.Since.StoodFor(now, interval) {
		if !canAsk {
			return h, HoldAnswer{Do: HoldStop, Why: WhyCheck}
		}
		return h.say(WhyCheck, nil, now)
	}
	return h, HoldAnswer{Do: HoldWait, Wait: h.Since.Until(now, interval)}
}

// stragglerRequests is how many model requests a sub-agent may still make once its run's
// own agent asks nothing more: the one under way, and one more in the few seconds an end
// takes to reach its harness, no request of an agent's turn being shorter than about one.
const stragglerRequests = 2

// Straggling is how far past its cap a run's requests may go: ITS AGENT HAS ANSWERED
// WITHIN THE CAP and asks nothing more, the box told to end, or waiting at the spent cap
// for a command. So what its sub-agents still ask is no overrun, and must not cost it the
// answer. Zero for any other run, whose every request its cap bounds.
func (h RunHold) Straggling() int { return max(h.Stragglers, 0) * stragglerRequests }

// say is the hold with one more note given to the box.
func (h RunHold) say(why HoldWhy, named []string, now coord.StoreNow[coord.InRuns]) (RunHold, HoldAnswer) {
	h.Said++
	h.Why, h.Open, h.Named = why, true, named
	h.SaidAt = coord.StoredOn[coord.InRuns](now.Shown())
	return h, HoldAnswer{Do: HoldSay, Why: why, Said: h.Said, Named: named}
}

// HeldName is a piece of held work's name as the engine keeps it: bounded and
// redacted as a stopped shell's is ([BoundShells]). The route takes every name
// through it as a report is read, whatever the box sent.
func HeldName(name string) string { return shellLine(redact.Secrets(name)) }

// ShownWork is the first limit pieces of work, as a person or an agent is shown
// them, each name a [HeldName]: again, for work that did not come in through
// the route.
func ShownWork(work []HeldWork, limit int) []HeldWork {
	shown := slices.Clone(work[:min(len(work), limit)])
	for i := range shown {
		shown[i].Name = HeldName(shown[i].Name)
	}
	return shown
}

// show records what a person is shown of the hold: work's pieces named in
// held, asked about again an interval after this one began.
func (h *RunHold) show(work []HeldWork, held []string, interval time.Duration, now coord.StoreNow[coord.InRuns]) {
	if h.HeldSince.IsZero() {
		h.HeldSince = coord.StoredOn[coord.InRuns](now.Shown())
	}
	waited := slices.DeleteFunc(slices.Clone(work), func(w HeldWork) bool { return !slices.Contains(held, w.ID) })
	h.HeldFor = ShownWork(waited, MaxShellsNamed)
	h.HeldForMore = len(waited) - len(h.HeldFor)
	h.NextCheckAt = coord.Stored[coord.InRuns]{}
	if !h.Since.IsZero() {
		h.NextCheckAt = coord.StoredOn[coord.InRuns](h.Since.Shown().Add(interval))
	}
	h.HoldBy = HeldByDefault
	if h.Choice == HoldKeepOpen {
		h.HoldBy = HeldByAgent
	}
}
