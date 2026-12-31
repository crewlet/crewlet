package queries

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/livestate"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/runanswer"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// EVERY KEY AN EXECUTOR'S ROW CARRIES IS CLASSIFIED, in both directions, and
// what a run was asked, asked back and answered is its seat's BODY (ADR-0033).
//
// The row is the board everybody reads, so a key added to [runRow] reaches
// everybody's overview unless [runKeys] says what it is. A key the row writes
// and the table does not name fails here, as does a name the table keeps for
// a key the row no longer writes. The four keys the owner's decision lists as
// a run's body, and the provider entry (company configuration), are held by
// name, because the classification is what a careless edit would move.
//
// Mutation: add a key to runRow, or drop a row of runKeys, and this goes red;
// classify `task_description` or `provider_key` as status and it goes red too.
func TestEveryExecutorRowKeyIsClassified(t *testing.T) {
	t.Parallel()
	// A RUN THAT ASKED IN EVERY SHAPE AT ONCE, which none does, from a job with a
	// browser, because `decision`, `questions`, `held_call`, `held_arguments` and
	// `browser` are the keys the row leaves out rather than sends empty (absent,
	// never null).
	row := runRow(sandbox.PendingRun{Decision: &decision.Decision{}, Questions: []decision.Question{{}},
		HeldCall: &sandbox.HeldCall{},
		Launch:   sandbox.LaunchRecord{Browser: &types.ExecutorBrowser{State: browser.EnsureReady}}},
		sandbox.BridgeLog{}, runOpened{})
	for key := range row {
		shown, ok := runKeys[key]
		if !ok {
			t.Errorf("the run row carries %q and runKeys does not classify it — "+
				"say whether it is status, body, the question or the tracker's", key)
			continue
		}
		if shown < runStatus || shown > runConfig {
			t.Errorf("%q is classified %d, which is no class", key, shown)
		}
	}
	for key := range runKeys {
		if _, ok := row[key]; !ok {
			t.Errorf("runKeys classifies %q and the run row does not carry it", key)
		}
	}
	for key, want := range map[string]runShown{
		"task_description": runBody,
		"reply":            runBody,
		"bridge_calls":     runBody,
		"question":         runQuestion,
		"questions":        runQuestion,
		"held_call":        runQuestion,
		"held_arguments":   runConsent,
		"work_item":        runTracker,
		"provider_key":     runConfig,
	} {
		if got := runKeys[key]; got != want {
			t.Errorf("%q is classified %d, want %d", key, got, want)
		}
	}
}

// A READER WITH NO REACH IS SHOWN STATUS AND NOTHING ELSE, and a reader with
// every reach is shown the whole row: the mask withholds by the table and by
// nothing else.
//
// Mutation: drop the default arm's delete in serialiseRun and add an
// unclassified key, and the first half goes red.
func TestAMaskedRunCarriesOnlyItsStatus(t *testing.T) {
	t.Parallel()
	run := sandbox.PendingRun{TurnID: "t1", AgentHandle: "swe",
		AudienceHandles: []string{"ana"}, Decision: &decision.Decision{}, Questions: []decision.Question{{}},
		HeldCall: &sandbox.HeldCall{ID: "held-1", Server: "tracker", Tool: "tr_close_issue"},
		Launch:   sandbox.LaunchRecord{Browser: &types.ExecutorBrowser{State: browser.EnsureWithheld}}}
	status := serialiseRun(run, sandbox.BridgeLog{}, livestate.Reach{}, runOpened{}, runanswer.Waiting{})
	for key := range status {
		if runKeys[key] != runStatus {
			t.Errorf("a reader with no reach was shown %q, which is not status", key)
		}
	}
	if status["body_withheld"] != true {
		t.Errorf("body_withheld = %v for a reader shown no body", status["body_withheld"])
	}
	whole := serialiseRun(run, sandbox.BridgeLog{}, livestate.Reach{Body: true, Tracker: true, Config: true}, runOpened{}, runanswer.Waiting{})
	if got, want := slices.Sorted(maps.Keys(whole)), slices.Sorted(maps.Keys(runKeys)); !slices.Equal(got, want) {
		t.Errorf("a reader with every reach was shown %v, want every key %v", got, want)
	}
	if whole["body_withheld"] != false {
		t.Errorf("body_withheld = %v for a reader shown the body", whole["body_withheld"])
	}
}

// A RUN'S ROW SAYS WHETHER ITS JOB HAS A BROWSER, to everybody who reads the
// board: `ready` or `withheld` as the job's launch readied it, and no key at all
// for a job whose record names none. Whether there is a browser is the run's
// status; why it was withheld is the seat's leads' (`executor_browser`), so a
// reader the run's body is withheld from reads the word and nothing more.
//
// Mutation: classify `browser` as the run's body, and the reader shown no body
// is told nothing of it.
func TestARunsRowSaysWhetherItsJobHasABrowser(t *testing.T) {
	t.Parallel()
	runWith := func(b *types.ExecutorBrowser) sandbox.PendingRun {
		return sandbox.PendingRun{TurnID: "t1", AgentHandle: "swe", Launch: sandbox.LaunchRecord{Browser: b}}
	}
	for _, c := range []struct {
		name string
		run  sandbox.PendingRun
		want any
	}{
		{"a ready browser", runWith(&types.ExecutorBrowser{State: browser.EnsureReady,
			Chromium: "158.0.8127.18", ChromiumMajor: 158}), browser.EnsureReady},
		{"a withheld browser", runWith(&types.ExecutorBrowser{State: browser.EnsureWithheld,
			Reason: browser.ReasonNodeMissing, Cause: browser.CauseNotOnPath}), browser.EnsureWithheld},
		{"a job with none", runWith(nil), nil},
	} {
		for _, reach := range []livestate.Reach{{}, {Body: true, Tracker: true, Config: true}} {
			row := serialiseRun(c.run, sandbox.BridgeLog{}, reach, runOpened{}, runanswer.Waiting{})
			got, present := row["browser"]
			switch {
			case c.want == nil && present:
				t.Errorf("%s, body shown %t: the row says browser %v, want no key", c.name, reach.Body, got)
			case c.want != nil && got != c.want:
				t.Errorf("%s, body shown %t: the row says browser %v, want %v", c.name, reach.Body, got,
					c.want)
			}
		}
	}
}

// WHAT BECAME OF AN ANSWER IS ON THE RUN'S ROW: the answer recorded on it (by
// its deliveries, who gave it and when) and the answers its question let go
// of. A person who answered reads their own answer's fate there, by the id
// answer_executor gave them, and the first recorded answer is shown as the one
// that won. Ids and names only, never what anybody wrote.
//
// WHO GAVE IT, AS ITS SEAL SAYS: the answerer is sealed with the answer and
// kept nowhere in the clear, so a node whose keyring does not open the seal
// names nobody rather than guessing.
//
// Mutation: name the answerer whatever the seal says, and the unopened row
// names somebody.
func TestARunRowSaysWhatBecameOfItsAnswers(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 28, 0, 35, 6, 0, time.UTC)
	seal := answerSealOf(t, "the fleet's key material")
	run := sandbox.PendingRun{TurnID: "t1", LaunchID: "launch-t1", Status: sandbox.StatusAnswered,
		DeclinedAnswers: []string{"a0"}}
	answer, err := seal.Seal(run, sandbox.AnswerWords{Text: "use main", Via: types.AnswerViaOperator,
		By: "morgan", ByKind: "human"}, sandbox.RecordedAnswer{RecordedAt: at, EventIDs: []string{"a1"}})
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	run.Answer = &answer
	sources := Sources{FleetTime: fleettime.New(nil, nil), RunAnswers: seal}
	row := runRow(run, sandbox.BridgeLog{}, sources.opened(run, false))
	if got := row["answer_ids"]; !slices.Equal(got.([]string), []string{"a1"}) {
		t.Errorf("answer_ids = %v, want the recorded answer's delivery", got)
	}
	if row["answered_by"] != "morgan" || row["answered_at"] != isoOrEmpty(at) {
		t.Errorf("answered_by %v at %v, want morgan at %s", row["answered_by"], row["answered_at"], at)
	}
	if got := row["declined_answers"]; !slices.Equal(got.([]string), []string{"a0"}) {
		t.Errorf("declined_answers = %v, want the answer the question let go of", got)
	}
	for key, value := range row {
		if s, ok := value.(string); ok && s == "use main" {
			t.Errorf("%s carries what the answer said", key)
		}
	}
	elsewhere := Sources{FleetTime: fleettime.New(nil, nil), RunAnswers: answerSealOf(t, "another fleet's key material")}
	if by := elsewhere.answeredBy(run); by != "" {
		t.Errorf("a seal this node cannot open names %q as the answerer, want nobody", by)
	}
	if by := (Sources{FleetTime: fleettime.New(nil, nil)}).answeredBy(run); by != "" {
		t.Errorf("a node with no seal names %q as the answerer, want nobody", by)
	}
	unanswered := sandbox.PendingRun{TurnID: "t2", Status: sandbox.StatusAwaiting}
	empty := runRow(unanswered, sandbox.BridgeLog{}, sources.opened(unanswered, false))
	if got := empty["answer_ids"]; got == nil || len(got.([]string)) != 0 || empty["answered_by"] != "" {
		t.Errorf("a run with no recorded answer shows %v by %v, want empty", got, empty["answered_by"])
	}
}

// A RUN ROW SAYS ITS ANSWER IS A REFUSAL (ADR-0114). A reply too large for its
// run is recorded as the question's outcome in the answer's place, and the row
// names it as an answer is named — its deliveries, its sender and when — so a
// reader tells the two apart by `answer_refused` alone: how many messages the
// reply was and its two figures, never its words, and null on a row whose
// answer is one.
//
// Mutation: leave the key off the row, and a refusal reads on every board as
// an answer its run carries on with.
func TestARunRowSaysItsAnswerIsARefusal(t *testing.T) {
	t.Parallel()
	seal := answerSealOf(t, "the fleet's key material")
	run := sandbox.PendingRun{TurnID: "t1", LaunchID: "launch-t1", Status: sandbox.StatusAnswered}
	refusal := sandbox.AnswerRefusal{EventIDs: []string{"a1", "a2"}, Bytes: 600 << 10, MaxBytes: 512 << 10}
	answer, err := seal.Seal(run, sandbox.AnswerWords{Via: types.AnswerViaChat, By: "morgan", ByKind: "human",
		Refusal: &refusal}, sandbox.RecordedAnswer{Via: types.AnswerViaChat, EventIDs: refusal.EventIDs,
		RecordedAt: time.Date(2026, 10, 28, 0, 35, 6, 0, time.UTC)})
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	run.Answer, run.AnswerRefusal = &answer, &refusal
	sources := Sources{FleetTime: fleettime.New(nil, nil), RunAnswers: seal}
	row := runRow(run, sandbox.BridgeLog{}, sources.opened(run, false))
	got, ok := row["answer_refused"].(map[string]any)
	if !ok || got["messages"] != 2 || got["bytes"] != 600<<10 || got["max_bytes"] != 512<<10 {
		t.Errorf("answer_refused = %v, want two messages at 600 KiB past 512 KiB", row["answer_refused"])
	}
	if ids := row["answer_ids"]; !slices.Equal(ids.([]string), refusal.EventIDs) || row["answered_by"] != "morgan" {
		t.Errorf("the refused reply is named as %v by %v, want its deliveries and its sender", ids,
			row["answered_by"])
	}
	plain := sandbox.PendingRun{TurnID: "t2", LaunchID: "launch-t2", Status: sandbox.StatusAnswered}
	words, err := seal.Seal(plain, sandbox.AnswerWords{Text: "use main", Via: types.AnswerViaChat},
		sandbox.RecordedAnswer{Via: types.AnswerViaChat, EventIDs: []string{"b1"}})
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	plain.Answer = &words
	if got := runRow(plain, sandbox.BridgeLog{}, sources.opened(plain, false))["answer_refused"]; got != nil {
		t.Errorf("a row answered with words carries answer_refused %v, want null", got)
	}
}

// answerSealOf is a fleet keyring's answer seal, under key material of its own.
func answerSealOf(t *testing.T, material string) *sandbox.AnswerSeal {
	t.Helper()
	seal, err := sandbox.NewAnswerSeal(recordseal.OneKey("answers", material))
	if err != nil {
		t.Fatalf("NewAnswerSeal: %v", err)
	}
	return seal
}

// A RUN'S ROW SAYS WHAT THE TAKE OF ITS HARNESS MEMORY LEFT OUT, each file, or
// entry of one, by why, so an apply no data node took is read on the board rather
// than in a node's log alone, null for the size of one nobody sized; a run whose
// take left nothing out says null.
//
// Mutations, each red: leave the key off the row; send 0 for a size not read; name
// the file alone for an entry of it.
func TestARunRowSaysWhatItsMemoryTakeLeftOut(t *testing.T) {
	t.Parallel()
	left := executorkeep.LeftOuts{Files: []executorkeep.LeftOut{{Path: "a.md", Why: executorkeep.LeftUnapplied},
		{Path: "state.sqlite", Why: executorkeep.LeftStoreRefused, Size: 38 << 20},
		{Path: "settings.json", Why: executorkeep.LeftInvalid, Config: true, Entry: "model"}}}
	run := sandbox.PendingRun{TurnID: "t1", LaunchID: "launch-t1", Status: sandbox.StatusRunning, MemoryLeftOut: sandbox.NewRunLeftOut("op-1", left)}
	sources := Sources{FleetTime: fleettime.New(nil, nil)}
	got, err := json.Marshal(runRow(run, sandbox.BridgeLog{}, sources.opened(run, false))["memory_left_out"])
	if want := `{"files":[{"path":"a.md","why":"unapplied","size":null},` +
		`{"path":"state.sqlite","why":"store_refused","size":39845888},` +
		`{"path":"settings.json","entry":"model","why":"invalid","size":null}],"more":0}`; err != nil || string(got) != want {
		t.Errorf("memory_left_out = %s (%v), want %s", got, err, want)
	}
	run.MemoryLeftOut = nil
	if got, _ := runRow(run, sandbox.BridgeLog{}, sources.opened(run, false))["memory_left_out"].(*RunMemoryLeftOut); got != nil {
		t.Errorf("a run whose take left nothing out says %v, want null", got)
	}
}

// A QUESTION KEEPS ITS NAME AND ITS AGE THROUGH A MEET ITS RUN GOES ON IN: the row names
// the job that asked it, which a person's half-written answer still names, and dates their
// wait by when they got it, however often the run paused since. A question its own job parked
// on is named by that job, and waits since its pause.
//
// Mutations, each red: name the question by the job the row holds; date the wait by the
// newest pause.
func TestAQuestionKeepsItsNameAndItsAgeThroughAMeet(t *testing.T) {
	t.Parallel()
	asked := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	run := sandbox.PendingRun{TurnID: "t1", LaunchID: "launch-2", Status: sandbox.StatusAwaiting, SandboxID: "box-1",
		Question: "which branch?", AskedAt: asked, PausedAt: asked.Add(3 * time.Hour),
		Hold: &sandbox.RunHold{Launch: "launch-2", AskedIn: "launch-1", Put: true}}
	first := run
	first.LaunchID, first.Hold = "launch-1", nil
	for name, c := range map[string]struct {
		run   sandbox.PendingRun
		since time.Time
	}{"after a meet": {run, asked}, "as it first parked": {first, asked.Add(3 * time.Hour)}} {
		row := runRow(c.run, sandbox.BridgeLog{}, runOpened{})
		if row["asked_in"] != "launch-1" || row["launch_id"] != c.run.LaunchID || row["question_waits"] != true ||
			row["waiting_since"] != isoOrEmpty(c.since) {
			t.Errorf("%s the row reads asked_in %v, launch_id %v, waiting %v since %v; want launch-1's question, "+
				"waiting since %v", name, row["asked_in"], row["launch_id"], row["question_waits"], row["waiting_since"],
				c.since)
		}
	}
}

// A HELD RUN'S ROW SAYS SO TO EVERYBODY, and what it is held for only to whoever
// reads the seat's trail: a command line and a sub-agent's name are its agent's
// words. A run held for nothing, or ending, says null.
//
// Mutations, each red: hand the names, or the ids, to a reader shown no body;
// leave the hold out of their row; keep an ending run's.
func TestAHeldRunsRowNamesItsWorkOnlyToTheSeatsReaders(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	run := sandbox.PendingRun{TurnID: "t1", LaunchID: "launch-t1", Status: sandbox.StatusRunning, Hold: &sandbox.RunHold{
		Launch: "launch-t1", HeldSince: coord.StoredOn[coord.InRuns](at),
		NextCheckAt: coord.StoredOn[coord.InRuns](at.Add(2 * time.Hour)), HoldBy: sandbox.HeldByAgent,
		HeldFor: []sandbox.HeldWork{{ID: "task-4", Kind: sandbox.WorkShell, Name: "npm run dev"}}, HeldForMore: 1}}
	row := func(run sandbox.PendingRun, r livestate.Reach) *runHold {
		hold, ok := serialiseRun(run, sandbox.BridgeLog{}, r, runOpened{}, runanswer.Waiting{})["hold"].(*runHold)
		if !ok {
			t.Fatal("the row carries no hold")
		}
		return hold
	}
	want := runHold{HeldSince: "2026-01-02T03:04:05Z", NextCheckAt: "2026-01-02T05:04:05Z", HeldForMore: 1,
		HoldBy: sandbox.HeldByAgent, HeldFor: run.Hold.HeldFor}
	if got := row(run, livestate.Reach{Body: true}); got == nil || !reflect.DeepEqual(*got, want) {
		t.Errorf("the seat's reader is told %+v, want %+v", got, want)
	}
	want.HeldFor = []sandbox.HeldWork{{Kind: sandbox.WorkShell}}
	if got := row(run, livestate.Reach{}); got == nil || !reflect.DeepEqual(*got, want) {
		t.Errorf("everybody else is told %+v, want %+v", got, want)
	}
	ending, earlier := run, run
	ending.Ending = &sandbox.RecordedEnding{}
	earlier.LaunchID = "launch-t1-again"
	for name, run := range map[string]sandbox.PendingRun{"ending": ending, "relaunched": earlier} {
		if got := row(run, livestate.Reach{Body: true}); got != nil {
			t.Errorf("a run %s is told held for %+v", name, got)
		}
	}
}
