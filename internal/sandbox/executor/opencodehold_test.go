package executor_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// holdPlay is one run of the over plugin against a scripted hold client
// (opencode_hold_probe.mjs): the helpers it started, the reports and acks it
// wrote them, and what it said to the session, in order, and the word it left.
type holdPlay struct {
	started  []map[string]any
	reported []map[string]any
	given    []bool
	givenTo  []int
	// delivered is each note number the helpers were told is in front of the
	// agent, and deliveredTo the helper told.
	delivered   []int
	deliveredTo []int
	prompted    []map[string]any
	word        string
	// opened is when the turn of each report's work opened, by the work's id, the
	// probe's clock starting at 1,000,000.
	opened []map[string]any
	// held is whether each request about to be made was kept from the model, and
	// stream the lines the plugin left for the run's script to put on the stream.
	held   []bool
	stream string
	// left is the steps left the last report said, after each step played.
	left []any
}

// playHold plays steps, each a JSON object, with more set over the options a run
// that asks is given, and over those of the probe itself.
func playHold(t *testing.T, more map[string]any, steps ...string) holdPlay {
	t.Helper()
	dir := t.TempDir()
	options := map[string]any{"file": filepath.Join(dir, "over"), "hold": "https://engine.example.com/mcp/t/hold",
		"helper": "/box/notehelper", "tries": filepath.Join(dir, "tries"), "notes": "msg_0123456789abcdef01234567", "unheardMs": 60000,
		"count": filepath.Join(dir, "count.json")}
	for k, v := range more {
		options[k] = v
	}
	raw, _ := json.Marshal(options)
	cmd := exec.CommandContext(t.Context(), nodeForNotes(t), "opencode_hold_probe.mjs", string(raw), "["+strings.Join(steps, ",")+"]") //nolint:gosec // the probe under test
	cmd.Env = append(os.Environ(), "CREWLET_RUN_SESSION=ses_main")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the probe: %v\n%s", err, out)
	}
	var got struct {
		Did []struct {
			Started, Prompted map[string]any
			Line              *struct {
				Report    *map[string]any `json:"report"`
				Given     *bool           `json:"given"`
				Delivered *int            `json:"delivered"`
			}
			Helper int
			Word   *string
			Held   *bool
		}
	}
	if err = json.Unmarshal(out, &got); err != nil {
		t.Fatalf("the probe's report: %v\n%s", err, out)
	}
	var play holdPlay
	var left any
	for _, did := range got.Did {
		switch {
		case did.Started != nil:
			play.started = append(play.started, did.Started)
		case did.Line != nil && did.Line.Delivered != nil:
			play.delivered = append(play.delivered, *did.Line.Delivered)
			play.deliveredTo = append(play.deliveredTo, did.Helper)
		case did.Line != nil && did.Line.Given != nil:
			play.given = append(play.given, *did.Line.Given)
			play.givenTo = append(play.givenTo, did.Helper)
		case did.Line != nil && did.Line.Report != nil:
			play.opened = append(play.opened, executor.TakeOpenings(*did.Line.Report))
			play.reported = append(play.reported, *did.Line.Report)
			left = (*did.Line.Report)["steps_left"]
		case did.Line != nil:
			play.reported = append(play.reported, nil)
		case did.Prompted != nil:
			play.prompted = append(play.prompted, did.Prompted)
		case did.Held != nil:
			play.held = append(play.held, *did.Held)
		case did.Word != nil:
			play.word, play.left = *did.Word, append(play.left, left)
		}
	}
	kept, err := os.ReadFile(fmt.Sprint(options["file"], ".shells"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	play.stream = string(kept)
	return play
}

// holdEvents is events of OpenCode 2.3.2's, each under an id of its own.
type holdEvents struct{ n int }

func (h *holdEvents) emit(events ...string) string {
	return `{"emit":[` + strings.Join(events, ",") + `]}`
}

func (h *holdEvents) event(kind, data string) string {
	h.n++
	return fmt.Sprintf(`{"id":"evt_%d","type":%q,"data":{%s}}`, h.n, kind, data)
}

func (h *holdEvents) of(kind, session string) string {
	return h.event(kind, `"sessionID":"`+session+`"`)
}

// turn is a turn of session's that ends with its step message.
func (h *holdEvents) turn(session, message string) string {
	return h.of("session.execution.started", session) + "," + h.of("session.step.started", session) + "," +
		h.event("session.step.ended", `"sessionID":"`+session+`","assistantMessageID":"`+message+`"`) + "," +
		h.of("session.execution.succeeded", session)
}

func (h *holdEvents) shell(id string) string {
	return h.event("shell.created", `"info":{"id":"`+id+`","command":"make watch"}`)
}

// shellOf is a shell session started.
func (h *holdEvents) shellOf(id, session string) string {
	return h.event("shell.created", `"info":{"id":"`+id+`","command":"make all","metadata":{"sessionID":"`+session+`"}}`)
}

func (h *holdEvents) child(id string) string {
	return h.event("session.created", `"sessionID":"`+id+`","parentID":"ses_main","title":"read the logs"`) + "," +
		h.of("session.execution.started", id)
}

// heldWork is a piece of work as a report carries it.
func heldWork(id, kind, name string) map[string]any {
	return map[string]any{"id": id, "kind": kind, "name": name}
}

const (
	sayWord = `{"word":{"do":"say","say":"What now?","said":1}}`
	endWord = `{"word":{"do":"end","why":"chosen"}}`
)

// firstOf is the first of m, nil for none.
func firstOf(m []map[string]any) map[string]any {
	if len(m) == 0 {
		return nil
	}
	return m[0]
}

// rests is the reports of play made with its agent at rest, by their work.
func rests(play holdPlay) (out [][]any) {
	for _, r := range play.reported {
		if working, _ := r["working"].(bool); r != nil && !working {
			work, _ := r["work"].([]any)
			out = append(out, work)
		}
	}
	return out
}

// AN OPENCODE RUN THAT ASKS ENDS ON THE ENGINE'S WORD ALONE: it hands the note
// helper's hold client the shells and the subagents its main agent rests beside,
// again as that changes and only then, and leaves its word at `end`, to stand
// whatever happens after. The route reaches the helper in its environment alone,
// and the helper's stderr is the run's.
//
// Mutations: list a working subagent's shells; say one it left wakes nobody, or the main
// agent's wakes one; leave the word at rest, as a run that asks nothing does; list the
// shells alone; report what did not change; put the route on the command line; take the
// word back.
func TestAnOpenCodeRunThatAsksEndsOnTheEnginesWordAlone(t *testing.T) {
	t.Parallel()
	var h holdEvents
	shell, child := heldWork("sh_1", "shell", "make watch"), heldWork("ses_sub", "subagent", "read the logs")
	play := playHold(t, nil,
		h.emit(h.child("ses_sub"), h.shell("sh_1"), h.turn("ses_main", "msg_1")), `{"tick":600000}`,
		h.emit(h.turn("ses_sub", "msg_s")), h.emit(h.turn("ses_main", "msg_2")), endWord,
		h.emit(h.turn("ses_main", "msg_3")), `{"tick":600000}`)
	if want := [][]any{{child, shell}, {shell}}; !reflect.DeepEqual(rests(play), want) {
		t.Errorf("at rest it reported %v, want %v", rests(play), want)
	}
	for _, r := range play.reported {
		if r["said"] != 0.0 || r["tells"] != nil || r["steps_left"] != nil {
			t.Errorf("reported %+v, want no note heard, and nothing of the helper's flags or a cap", r)
		}
	}
	want := map[string]any{"file": "/box/notehelper", "route": "https://engine.example.com/mcp/t/hold",
		"args":  []any{"-adapter", "hold-stdio", "-hold-env", "CREWLET_HOLD_URL", "-tries", "", "-tells"},
		"stdio": []any{"pipe", "pipe", "inherit"}}
	if args, _ := firstOf(play.started)["args"].([]any); len(args) == 7 && strings.HasSuffix(fmt.Sprint(args[5]), "/tries") {
		want["args"].([]any)[5] = args[5]
	}
	if len(play.started) != 1 || !reflect.DeepEqual(play.started[0], want) ||
		strings.Contains(fmt.Sprint(play.started[0]["args"]), "engine.example.com") {
		t.Errorf("it started %v, want once %v", play.started, want)
	}
	if play.word != "msg_2 ended\n" {
		t.Errorf("its word is %q, want its last step, ended", play.word)
	}
	if len(play.reported) != 3 || len(play.prompted) != 0 {
		t.Errorf("it reported %v, the last after it was told to end, and said %v; want at rest, in the "+
			"subagent's end's turn and at rest", play.reported, play.prompted)
	}
	// A SUBAGENT'S COMMANDS ARE ITS OWN WHILE IT WORKS, each asked about otherwise,
	// and what it leaves running is listed once it has ended, as what wakes it.
	left := heldWork("sh_s2", "shell", "make all")
	left["wakes"] = true
	play = playHold(t, nil,
		h.emit(h.child("ses_sub"), h.shellOf("sh_s1", "ses_sub"), h.shellOf("sh_1", "ses_main"), h.turn("ses_main", "msg_1")),
		h.emit(h.event("shell.exited", `"id":"sh_s1"`), h.shellOf("sh_s2", "ses_sub")),
		h.emit(h.turn("ses_sub", "msg_s")), h.emit(h.turn("ses_main", "msg_2")))
	main := heldWork("sh_1", "shell", "make all")
	if want := [][]any{{child, main}, {main, left}}; !reflect.DeepEqual(rests(play), want) {
		t.Errorf("beside a subagent that runs commands it reported %v, want %v", rests(play), want)
	}
	// AND WITH NOTHING LEFT RUNNING THERE IS NOTHING TO ASK.
	play = playHold(t, nil, h.emit(h.shell("sh_1"), h.event("shell.exited", `"id":"sh_1"`), h.turn("ses_main", "msg_1")),
		`{"tick":600000}`)
	if len(rests(play)) != 0 || play.word != "" {
		t.Errorf("with nothing running it reported %v and left %q", play.reported, play.word)
	}
}

// A NOTE THE ENGINE SAYS OPENS ONE TURN, and is reported heard once that turn has
// ended, the box saying meanwhile only that it is there. One said again goes to
// the session under its first id, which OpenCode admits once. The helper is told
// whether each was given.
//
// Mutations: report the note heard as it is given; give a repeat another id; go
// silent while the agent works; hold the run on a note that was never delivered;
// say a refused note given.
func TestAnEnginesNoteOpensOneTurnOfAnOpenCodeRun(t *testing.T) {
	t.Parallel()
	const id = "msg_0123456789abcdef0123456700000001"
	said := func(play holdPlay) (out []any) {
		for _, r := range play.reported {
			out = append(out, fmt.Sprint(r["said"], " ", r["working"] == true))
		}
		return out
	}
	var h holdEvents
	note := map[string]any{"sessionID": "ses_main", "id": id, "text": "What now?"}
	delivered := h.event("session.inbox.delivered", `"sessionID":"ses_main","inboxID":"`+id+`"`)
	resting := h.emit(h.shell("sh_1"), h.turn("ses_main", "msg_1"))

	play := playHold(t, nil, resting, sayWord,
		h.emit(h.of("session.execution.started", "ses_main"), delivered), `{"tick":100000}`,
		h.emit(h.turn("ses_main", "msg_2")), endWord)
	if want := []any{"0 false", "0 true", "1 false"}; !reflect.DeepEqual(said(play), want) {
		t.Errorf("it reported %v, want %v", said(play), want)
	}
	if !reflect.DeepEqual(play.prompted, []map[string]any{note}) || !reflect.DeepEqual(play.given, []bool{true}) {
		t.Errorf("it said %v and told the helper %v, want %v once, given", play.prompted, play.given, note)
	}

	for name, c := range map[string]struct {
		steps []string
		given []bool
	}{
		"never delivered": {[]string{resting, sayWord, `{"tick":60000}`, sayWord}, []bool{true, true}},
		"refused":         {[]string{`{"prompt":"fails"}`, resting, sayWord, sayWord}, []bool{false, true}},
	} {
		play := playHold(t, nil, c.steps...)
		if !reflect.DeepEqual(play.prompted, []map[string]any{note, note}) || !reflect.DeepEqual(play.given, c.given) {
			t.Errorf("%s: it said %v and told the helper %v, want the note again under its id, %v", name,
				play.prompted, play.given, c.given)
		}
		for _, r := range play.reported {
			if r["said"] != 0.0 {
				t.Errorf("%s: it reported %v, want no note heard", name, r)
			}
		}
	}
}

// AN OPENCODE NOTE QUEUED BEHIND A LONG TURN IS NOT LOST: OpenCode's inbox
// holds a note given while the main agent works until that turn ends, so time
// it waits there never counts toward the minute after which it counts as not
// given; the turn's end does not report the agent at rest before the note's
// own turn is heard, and its delivery is read by its id whatever came before.
//
// Mutations: run the clock while the agent works: the note counts as lost
// behind the turn, and the turn's end reports the agent at rest with it
// unheard; stop it at rest too: a note never delivered is never given up.
func TestAnOpenCodeNoteQueuedBehindALongTurnIsNotLost(t *testing.T) {
	t.Parallel()
	const id = "msg_0123456789abcdef0123456700000001"
	var h holdEvents
	delivered := h.event("session.inbox.delivered", `"sessionID":"ses_main","inboxID":"`+id+`"`)
	// The clock looks every twelfth of its minute, and the probe's clock runs a
	// look a tick, so thirteen ticks of that twelfth pass the minute.
	steps := []string{h.emit(h.shell("sh_1"), h.turn("ses_main", "msg_1")), sayWord,
		h.emit(h.of("session.execution.started", "ses_main"))}
	for range 13 {
		steps = append(steps, `{"tick":5000}`)
	}
	steps = append(steps, h.emit(h.of("session.execution.succeeded", "ses_main")),
		h.emit(delivered, h.of("session.execution.started", "ses_main")), h.emit(h.turn("ses_main", "msg_2")))
	play := playHold(t, nil, steps...)
	var said []string
	for _, r := range play.reported {
		said = append(said, fmt.Sprint(r["said"], " ", r["working"] == true))
	}
	if want := []string{"0 false", "0 true", "1 false"}; !slices.Equal(said, want) {
		t.Errorf("it reported %v, want %v: the note kept behind the turn, then heard", said, want)
	}
	if len(play.prompted) != 1 || !slices.Equal(play.given, []bool{true}) || !slices.Equal(play.delivered, []int{1}) {
		t.Errorf("it said %v, told the helper given %v and delivered %v, want the note once, given and delivered",
			play.prompted, play.given, play.delivered)
	}

	// Undelivered past the minute with the agent at rest, it counts as not
	// given: the agent is reported at rest with it unheard.
	steps = []string{h.emit(h.shell("sh_2"), h.turn("ses_main", "msg_3")), sayWord}
	for range 13 {
		steps = append(steps, `{"tick":5000}`)
	}
	said = nil
	for _, r := range playHold(t, nil, steps...).reported {
		said = append(said, fmt.Sprint(r["said"], " ", r["working"] == true))
	}
	if want := []string{"0 false", "0 true", "0 false"}; !slices.Equal(said, want) {
		t.Errorf("at rest, it reported %v, want %v: the note given up past the minute", said, want)
	}
}

// A NOTE IN FRONT OF THE AGENT IS TOLD TO THE HELPER AS OPENCODE DELIVERS IT,
// never as the session takes it: a note taken and never delivered is said again,
// and one told as given would close the question its answer carried (ADR-0213).
// A helper started again is told the newest at once, since the one that exited
// may not have kept it; a delivery of no note of the hold's is nothing.
//
// Mutations: tell it at the prompt; tell a delivery of another id; tell the
// new helper nothing.
func TestAnOpenCodeNoteIsToldDeliveredAsItReachesTheAgent(t *testing.T) {
	t.Parallel()
	const id = "msg_0123456789abcdef0123456700000001"
	var h holdEvents
	resting := h.emit(h.shell("sh_1"), h.turn("ses_main", "msg_1"))
	delivered := h.emit(h.event("session.inbox.delivered", `"sessionID":"ses_main","inboxID":"`+id+`"`))
	other := h.emit(h.event("session.inbox.delivered", `"sessionID":"ses_main","inboxID":"msg_somebodys"`))
	play := playHold(t, nil, resting, sayWord)
	if len(play.delivered) != 0 {
		t.Errorf("a note only taken was told delivered: %v", play.delivered)
	}
	play = playHold(t, nil, resting, sayWord, other, delivered, `{"exit":1}`, `{"tick":1000}`)
	if !reflect.DeepEqual(play.delivered, []int{1, 1}) || !reflect.DeepEqual(play.deliveredTo, []int{0, 1}) {
		t.Errorf("it told helpers %v of deliveries %v, want note 1 to the first and again to the second",
			play.deliveredTo, play.delivered)
	}
}

// A HELPER THAT EXITS WITH THE RUN GOING ON IS STARTED AGAIN, after a pause that
// doubles, and told the run's state anew; one that exits after the end is left.
//
// Mutations: never start it again; start it at once; tell the new one nothing
// until the work changes; start one after the end.
func TestAnOpenCodeRunsHoldClientIsStartedAgainUntilTheRunEnds(t *testing.T) {
	t.Parallel()
	var h holdEvents
	shell := heldWork("sh_1", "shell", "make watch")
	resting := h.emit(h.shell("sh_1"), h.turn("ses_main", "msg_1"))
	play := playHold(t, nil, resting, `{"exit":1}`, `{"tick":999}`, `{"tick":1}`, `{"exit":2}`, `{"tick":1999}`)
	if len(play.started) != 2 || !reflect.DeepEqual(rests(play), [][]any{{shell}, {shell}}) {
		t.Errorf("it started %d helpers and reported %v, want two, each told the shell", len(play.started), rests(play))
	}
	if play = playHold(t, nil, resting, `{"exit":1}`, `{"tick":1000}`, `{"exit":2}`, `{"tick":2000}`); len(play.started) != 3 {
		t.Errorf("it started %d helpers once its pauses were out, want three", len(play.started))
	}
	if play = playHold(t, nil, resting, endWord, `{"exit":0}`, `{"tick":600000}`); len(play.started) != 1 ||
		play.word != "msg_1 ended\n" {
		t.Errorf("after the end it started %d helpers and left %q", len(play.started), play.word)
	}
}

// AN ANSWER GOES TO THE HELPER THAT ASKED, AND AN END SAID BEFORE AN EXIT IS
// HEARD: a note's `given` is written to the helper whose note it was, never its
// replacement, which asked nothing; a helper is started again only once its
// output has closed, so an end it wrote last stops the run.
//
// Mutations: answer whichever helper is current; start again on `exit`.
func TestAnOpenCodeRunAnswersTheHelperThatAsked(t *testing.T) {
	t.Parallel()
	var h holdEvents
	resting := h.emit(h.shell("sh_1"), h.turn("ses_main", "msg_1"))
	play := playHold(t, nil, `{"prompt":"hangs"}`, resting, sayWord, `{"exit":1}`, `{"tick":1000}`, `{"tick":30000}`)
	if len(play.started) != 2 || !reflect.DeepEqual(play.givenTo, []int{0}) {
		t.Errorf("it started %d helpers and answered helper %v, want two, the first answered", len(play.started),
			play.givenTo)
	}
	play = playHold(t, nil, resting, `{"exit":0,"open":true}`, `{"tick":1000}`, endWord, `{"close":0}`, `{"tick":600000}`)
	if len(play.started) != 1 || play.word != "msg_1 ended\n" {
		t.Errorf("with its end read after its exit it started %d helpers and left %q", len(play.started), play.word)
	}
}

// A NAME IS CUT AT A WORD, never through one: the helper redacts what it is
// sent, and a credential the cut ran through would no longer be recognised, so
// the word it runs through is left out whole.
//
// Mutation: cut the name at its bound.
func TestAnOpenCodeRunCutsAWorksNameAtAWord(t *testing.T) {
	t.Parallel()
	var h holdEvents
	key := "sk-ant-api03-" + strings.Repeat("Q", 40)
	words := strings.Repeat("make ", 78) // 390 characters
	for name, c := range map[string]struct{ command, want string }{
		"one cut through": {words + "--token " + key, strings.TrimSpace(words) + " --token"},
		"one that fits":   {"make watch", "make watch"},
		"no word at all":  {strings.Repeat("Q", 500), ""},
	} {
		created := h.event("shell.created", `"info":{"id":"sh_1","command":"`+c.command+`"}`)
		play := playHold(t, nil, h.emit(created, h.turn("ses_main", "msg_1")))
		if got := rests(play); len(got) != 1 || len(got[0]) != 1 || got[0][0].(map[string]any)["name"] != c.want {
			t.Errorf("%s: it reported %v, want the shell named %q", name, got, c.want)
		}
	}
}

// A CAPPED RUN SAYS WHAT IS LEFT UNDER ITS CAP, off the count its other plugin keeps,
// and none where nothing counts: a note it could not answer would be a lost one.
//
// Mutation: report no cap where nothing counts.
func TestACappedOpenCodeRunSaysWhatItsCapLeaves(t *testing.T) {
	t.Parallel()
	for uncounted, want := range map[bool]float64{false: 5, true: 0} {
		var h holdEvents
		more := map[string]any{"cap": 12, "spent": 6} // and the turn's own step
		if uncounted {
			more = map[string]any{"cap": 12, "uncounted": true}
		}
		play := playHold(t, more, h.emit(h.shell("sh_1"), h.turn("ses_main", "msg_1")))
		if len(play.reported) != 1 || play.reported[0]["steps_left"] != want {
			t.Errorf("nothing counting its requests %v, it reported %v, want %v left", uncounted, play.reported, want)
		}
	}
}

// The messages of a request as OpenCode hands them to a plugin's "context" hook
// (measured on 2.3.0, 2.3.2 and 2.6.7), the oldest left out: the main agent's answer,
// its call and the call's result, OpenCode's words on a shell and on a sub-agent that
// ended, a checkpoint, the reminder of a last step, and what somebody wrote.
const (
	ocAnswer   = `{"id":"msg_1","role":"assistant","content":[{"type":"text","text":"Done."}]}`
	ocCalled   = `{"id":"msg_1","role":"assistant","content":[{"type":"tool-call","id":"c1","name":"shell","input":{}}]}`
	ocResult   = `{"role":"tool","content":[{"type":"tool-result","id":"c1","name":"shell","result":{"type":"text","value":"ok"}}]}`
	ocShell    = `{"id":"msg_w1","role":"user","content":[{"type":"text","text":"<shell id=\"sh_1\" state=\"completed\">"}],"metadata":{"source":"shell","shellID":"sh_1","state":"completed"}}`
	ocSub      = `{"id":"msg_w2","role":"user","content":[{"type":"text","text":"<subagent sessionID=\"ses_sub\">"}],"metadata":{"source":"subagent","childID":"ses_sub","state":"completed"}}`
	ocFolded   = `{"id":"msg_c","role":"user","content":[{"type":"text","text":"<conversation-checkpoint>"}],"metadata":{"keepID":"msg_w1","recent":"[Assistant]: Done."}}`
	ocLastStep = `{"role":"assistant","content":[{"type":"text","text":"This is your last step: tools won't run."}]}`
	ocWritten  = `{"id":"msg_n1","role":"user","content":[{"type":"text","text":"One more thing."}]}`
	// ocPlugin is one a plugin wrote, whose metadata is its own to choose (2.6.7, 2.7.0).
	ocPlugin = `{"id":"msg_n1","role":"user","content":[{"type":"text","text":"Lint it."}],"metadata":{"source":"lint"}}`
)

// A REQUEST COUNTS UNDER THE CAP AS IT IS MADE, a sub-agent's told at once: OpenCode counts
// it at its step's end, past the tools it called, heard past the hook of its session's next.
// THE LAST ALLOWED LEAVES ONE UNTIL IT IS ANSWERED, since the engine waits for no sub-agent
// with none, but where another is made past it. One that came to nothing is taken back, and
// one made anew on the same transcript is the same. Before the last two it is no news, nor
// is anything uncapped.
//
// Mutations, each red: count it at its step's end alone, or twice; leave none as the last is
// made, one with only its tools at work, or one past the cap; count one made anew, as one
// more; take back none that was retried, failed, too long or interrupted, or one whose usage
// is known; tell of none, or of each.
func TestAnOpenCodeRequestCountsAsItIsMade(t *testing.T) {
	t.Parallel()
	const read = `{"id":"msg_s1","role":"assistant","content":[{"type":"text","text":"Reading."}]}`
	var h holdEvents
	child := func(id, parent string) string {
		return h.event("session.created", `"sessionID":"`+id+`","parentID":"`+parent+`","title":"survey"`) + "," +
			h.of("session.execution.started", id)
	}
	of := func(kinds ...string) string {
		var events []string
		for _, kind := range kinds {
			events = append(events, h.of("session."+kind, "ses_a"))
		}
		return h.emit(events...)
	}
	failed := func(more string) string {
		return h.emit(h.event("session.step.failed", `"sessionID":"ses_a","error":{"type":"unknown","message":"no"}`+more))
	}
	stopped := func(kind string) string {
		return h.emit(h.event("session.execution."+kind, `"sessionID":"ses_c","reason":"user"`), h.of("session.step.started", "ses_b"))
	}
	asks, again := ocRequest("ses_a"), ocRequest("ses_a", read)
	streamed, counted := of("step.started", "step.streamed"), of("step.ended", "usage.updated")
	spent := of("usage.updated")
	next := of("step.started", "step.streamed")
	begun := h.emit(child("ses_a", "ses_main"), child("ses_b", "ses_main"), child("ses_c", "ses_b"),
		h.answers("stop"), h.of("session.execution.succeeded", "ses_main"))
	for name, c := range map[string]struct {
		made  int // under a cap of six, the main agent's answer among them, none where -1
		steps []string
		want  []any // the steps last told as left, at rest and after each step
	}{
		"each to the cap":           {4, []string{asks, streamed, counted, again, next}, []any{2., 1., 1., 1., 1., 0.}},
		"its end past the next":     {4, []string{asks, again, streamed, counted, next}, []any{2., 1., 1., 1., 1., 0.}},
		"past it, more left":        {3, []string{asks, again, streamed, counted, next}, []any{3., 3., 1., 1., 1., 1.}},
		"made anew":                 {4, []string{asks, asks, again}, []any{2., 1., 1., 1.}},
		"retried":                   {4, []string{asks, of("step.started", "retry.scheduled"), asks}, []any{2., 1., 2., 1.}},
		"failed unanswered":         {4, []string{asks, failed("")}, []any{2., 1., 2.}},
		"failed in its answer":      {4, []string{asks, streamed, failed("")}, []any{2., 1., 1., 2.}},
		"failed, its usage known":   {4, []string{asks, streamed, failed(`,"cost":0,"tokens":{}`), spent}, []any{2., 1., 1., 1., 1.}},
		"too long for its model":    {4, []string{asks, of("compaction.started"), of("usage.updated", "compaction.ended"), asks}, []any{2., 1., 2., 2., 1.}},
		"interrupted":               {4, []string{ocRequest("ses_c"), stopped("interrupted")}, []any{2., 1., 2.}},
		"cut as its session failed": {4, []string{ocRequest("ses_c"), stopped("failed")}, []any{2., 1., 2.}},
		"one past the cap":          {4, []string{asks, ocRequest("ses_b"), ocRequest("ses_c")}, []any{2., 1., 1., 0.}},
		"more than two left":        {2, []string{asks, streamed, counted}, []any{4., 4., 4., 4.}},
		"uncapped":                  {-1, []string{asks, streamed, counted}, []any{nil, nil, nil, nil}},
	} {
		more := map[string]any{"spent": c.made - 1, "cap": 6}
		if c.made < 0 {
			more = nil
		}
		play := playHold(t, more, append([]string{begun}, c.steps...)...)
		if !slices.Equal(play.left, c.want) {
			t.Errorf("%s: it told of %v left, want %v", name, play.left, c.want)
		}
		news := 1
		for i := range c.want[1:] {
			if c.want[i] != c.want[i+1] {
				news++
			}
		}
		if len(play.reported) != news && !strings.HasPrefix(name, "interrupted") && !strings.HasPrefix(name, "cut") {
			t.Errorf("%s: it reported %d times, want %d, at rest and at each change alone", name, len(play.reported), news)
		}
	}
}

// THE ENGINE IS TOLD OF NO SESSION BESIDE THE RUN'S: neither one at work nor a command of
// its is among what the main agent rests beside. Its requests count under the run's cap as
// any other's, but those of OpenCode's own tidy-up, which are no step of the run's.
//
// Mutations, each red: hear its events as the run's own, or none of them; ask whose a
// session's own events are alone, not its shell's; count the tidy-up's, as made or as ended.
func TestAnOpenCodeRunTellsTheEngineOfNoSessionBesideIt(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		session any
		left    []any // told at rest and after each step, its first request taken back once it is to be tried again
	}{
		"one a plugin opened": {map[string]string{"id": "ses_own"}, []any{2., 1., 2., 1., 1., 1.}},
		"the tidy-up's":       {tidySession, []any{2., 2., 2., 2., 2., 2.}},
	} {
		var h holdEvents
		with := map[string]any{"cap": 6, "spent": 3, "kept": filepath.Join(t.TempDir(), "spent"), "sessions": map[string]any{"ses_own": c.session}}
		play := playHold(t, with,
			h.emit(h.event("session.created", `"sessionID":"ses_own","title":"tidy"`), h.of("session.execution.started", "ses_own"),
				h.shellOf("sh_own", "ses_own"), h.shellOf("sh_1", "ses_main"), h.answers("stop"), h.of("session.execution.succeeded", "ses_main")),
			ocRequest("ses_own"), h.emit(h.of("session.step.started", "ses_own"), h.of("session.retry.scheduled", "ses_own")), ocRequest("ses_own"),
			h.emit(h.of("session.step.streamed", "ses_own"), h.of("session.step.ended", "ses_own")),
			h.emit(h.of("session.execution.succeeded", "ses_own")))
		for _, work := range rests(play) {
			if want := []any{heldWork("sh_1", "shell", "make all")}; !reflect.DeepEqual(work, want) {
				t.Errorf("%s: it rests beside %v, want the run's own %v", name, work, want)
			}
		}
		if len(rests(play)) == 0 || !slices.Equal(play.left, c.left) {
			t.Errorf("%s: it told of %v left, want %v", name, play.left, c.left)
		}
	}
}

// ocRequest is a request of session's about to be made with messages.
func ocRequest(session string, messages ...string) string {
	return `{"request":{"sessionID":"` + session + `","messages":[` + strings.Join(messages, ",") + `]}}`
}

// answers is a turn of the main session's that ends in its answer msg_1, or, going
// on, in a step that called a tool.
func (h *holdEvents) answers(finish string) string {
	return h.of("session.execution.started", "ses_main") + "," + h.of("session.step.started", "ses_main") + "," +
		h.of("session.step.streamed", "ses_main") + "," +
		h.event("session.step.ended", `"sessionID":"ses_main","assistantMessageID":"msg_1","finish":"`+finish+`"`)
}

// AN OPENCODE RUN THAT ANSWERED KEEPS ITS ANSWER WHERE ITS CAP LEAVES NO TURN TO READ
// WHAT ENDED: with fewer than two requests left, its answer's own counted once, or once
// the engine has ended it, the request OpenCode makes only to tell its agent of
// ended work never goes out, and the run is over with nothing asked, as nothing runs. Any
// other request goes out: with two left, in a turn at work, a sub-agent's, or one that
// brings what somebody wrote, found in the messages or folded into a checkpoint since the
// answer. A run that asks nothing is held to the same.
//
// Mutations, each red: hold with two left, or only with none; count a request both as it is
// made and as its step ends; read the reminder of a last step as the answer; read no
// checkpoint, or each as an answer's; hold a request that carries a note, or what a plugin
// wrote, or a sub-agent's; leave no word, or one that waits for a shell.
func TestAnOpenCodeRunShortOfRequestsIsNotWokenByWorkThatEnded(t *testing.T) {
	t.Parallel()
	const over = "msg_1 ended\n"
	written := `"sessionID":"ses_main","inboxID":"msg_n1","item":{"type":"user","delivery":"steer"}`
	for name, c := range map[string]struct {
		cap      int    // the run's turn cap, two requests of it made
		asked    bool   // the second, its answer's, was heard as it was made
		finish   string // how its last step ended, "stop" where unsaid
		note     bool   // something somebody wrote was delivered since
		end      bool   // the engine ended the run
		messages []string
		session  string // the request's, the main one where unsaid
		held     bool
	}{
		"a shell's end, one request left":     {cap: 3, messages: []string{ocAnswer, ocShell}, held: true},
		"a shell's end, none left":            {cap: 2, messages: []string{ocAnswer, ocShell}, held: true},
		"a shell's end, two left":             {cap: 4, messages: []string{ocAnswer, ocShell}},
		"a shell's end, no cap":               {messages: []string{ocAnswer, ocShell}},
		"a shell's end, its answer asked for": {cap: 3, asked: true, messages: []string{ocAnswer, ocShell}, held: true},
		"its answer asked for, two left":      {cap: 4, asked: true, messages: []string{ocAnswer, ocShell}},
		"a shell's end, the run ended":        {end: true, messages: []string{ocAnswer, ocShell}, held: true},
		"a shell's end and a sub-agent's":     {cap: 3, messages: []string{ocAnswer, ocShell, ocSub}, held: true},
		"a last step's reminder after it":     {cap: 3, messages: []string{ocAnswer, ocShell, ocLastStep}, held: true},
		"a note beside it":                    {cap: 3, messages: []string{ocAnswer, ocShell, ocWritten}},
		"a plugin's own beside it":            {cap: 3, note: true, messages: []string{ocAnswer, ocShell, ocPlugin}},
		"a turn at work":                      {cap: 3, finish: "tool-calls", messages: []string{ocCalled, ocResult, ocShell}},
		"a turn at work, its call not read":   {cap: 3, finish: "tool-calls", messages: []string{ocCalled, ocShell}},
		"a sub-agent's request":               {cap: 3, messages: []string{ocAnswer, ocShell}, session: "ses_sub"},
		"folded in a checkpoint":              {cap: 3, messages: []string{ocFolded}, held: true},
		"a checkpoint of a turn at work":      {cap: 3, finish: "tool-calls", messages: []string{ocFolded}},
		"a checkpoint a note was folded into": {cap: 3, note: true, messages: []string{ocFolded}},
	} {
		for _, hold := range []string{"https://engine.example.com/mcp/t/hold", ""} {
			if c.end && hold == "" {
				continue // Nobody ends a run that asks nothing.
			}
			var h holdEvents
			finish := "stop"
			if c.finish != "" {
				finish = c.finish
			}
			steps := []string{h.emit(h.shell("sh_1"), h.answers(finish), h.of("session.execution.succeeded", "ses_main"))}
			held := []bool{c.held}
			if c.asked {
				held, steps = []bool{false, c.held}, append([]string{ocRequest("ses_main", ocWritten)}, steps...)
			}
			if c.end {
				steps = append(steps, endWord)
			}
			steps = append(steps, h.emit(h.event("shell.exited", `"id":"sh_1"`)))
			if c.note {
				steps = append(steps, h.emit(h.event("session.inbox.enqueued", written), h.event("session.inbox.delivered", written)))
			}
			// THE REQUEST COMES BEFORE THE EVENTS OF ITS TURN, as at a wake (measured).
			steps = append(steps, ocRequest(cmp.Or(c.session, "ses_main"), c.messages...),
				h.emit(h.of("session.execution.started", "ses_main")))
			play := playHold(t, map[string]any{"hold": hold, "spent": 1, "cap": c.cap}, steps...)
			if !slices.Equal(play.held, held) {
				t.Errorf("%s, asking at %q: its requests were held: %v, want %v", name, hold, play.held, held)
			}
			if ended := play.word == over; ended != c.held {
				t.Errorf("%s, asking at %q: its word is %q, want its end said: %v", name, hold, play.word, c.held)
			}
		}
	}
}

// A HELD TURN IS REST: beside work still running, an OpenCode run short of requests
// goes on asking the engine what becomes of that work, and ends as it does; one that
// asks nothing waits for its sub-agents and for no shell. Each sub-agent that ended
// with nobody to tell it to is named for the stream, once, the one that ends later
// among them, and a run with one alone left never waits on a turn that will not come.
//
// Mutations, each red: count the held turn as work; wait for the turn that would
// tell of a sub-agent; end the run with a sub-agent at work; name none, one the
// agent heard, or each only as its turn is held.
func TestAHeldOpenCodeTurnLeavesTheRunToItsOtherWork(t *testing.T) {
	t.Parallel()
	var h holdEvents
	child := func(id string) string {
		return h.event("session.created", `"sessionID":"`+id+`","parentID":"ses_main","title":"`+id+`"`) + "," +
			h.of("session.execution.started", id)
	}
	ends := func(id string) string { return h.of("session.execution.succeeded", id) }
	unheard := func(ids ...string) (lines string) {
		for _, id := range ids {
			lines += `{"type":"crewlet.unheard","session":"` + id + `"}` + "\n"
		}
		return lines
	}
	begun := h.emit(child("ses_a"), child("ses_b"), h.shell("sh_1"), h.answers("stop"), ends("ses_main"))
	woken := []string{h.emit(ends("ses_a")), ocRequest("ses_main", ocAnswer, ocSub), h.emit(h.of("session.execution.started", "ses_main"))}
	more := func(hold string, made int) map[string]any { // the first answer's step among them
		return map[string]any{"hold": hold, "spent": made - 1, "cap": 6}
	}
	const route = "https://engine.example.com/mcp/t/hold"

	play := playHold(t, more(route, 5), append([]string{begun}, woken...)...)
	b, shell := heldWork("ses_b", "subagent", "ses_b"), heldWork("sh_1", "shell", "make watch")
	if want := [][]any{{heldWork("ses_a", "subagent", "ses_a"), b, shell}, {b, shell}}; !reflect.DeepEqual(rests(play), want) {
		t.Errorf("beside what still runs it reported %v, want %v", rests(play), want)
	}
	if play.word != "" || play.stream != unheard("ses_a") {
		t.Errorf("with a sub-agent at work its word is %q and it names %q", play.word, play.stream)
	}
	rest := append(append([]string{begun}, woken...), h.emit(ends("ses_b")), h.emit(h.event("shell.exited", `"id":"sh_1","exit":0,"status":"exited"`)))
	play = playHold(t, more(route, 5), rest...)
	if want := unheard("ses_a", "ses_b"); play.word != "msg_1 ended\n" || !strings.HasPrefix(play.stream, want) || strings.Count(play.stream, "unheard") != 2 {
		t.Errorf("with all of it over its word is %q and it names %q, want %q", play.word, play.stream, want)
	}
	play = playHold(t, more("", 5), append([]string{begun}, woken...)...)
	if play.word != "" {
		t.Errorf("a run that asks nothing left %q with a sub-agent at work", play.word)
	}
	play = playHold(t, more("", 5), append(append([]string{begun}, woken...), h.emit(ends("ses_b")))...)
	if want := unheard("ses_a", "ses_b"); play.word != "msg_1 ended\n" || play.stream != want {
		t.Errorf("a run that asks nothing, its sub-agents over, left %q and names %q, want %q", play.word, play.stream, want)
	}
	// ONE THE AGENT HEARD, ITS TURN GOING OUT, IS NAMED NOWHERE, a later one unheard or not.
	play = playHold(t, more(route, 2), append(append([]string{begun}, woken...), h.emit(h.answers("stop"), ends("ses_main")), `{"spent":5}`,
		h.emit(ends("ses_b")), ocRequest("ses_main", ocAnswer, ocSub), h.emit(h.of("session.execution.started", "ses_main")))...)
	if !slices.Equal(play.held, []bool{false, true}) || play.stream != unheard("ses_b") {
		t.Errorf("told of the first, and short of requests at the second's end, it held %v and names %q", play.held, play.stream)
	}
}

// THE ENGINE'S NOTE IS NOT SAID WITH TOO FEW REQUESTS LEFT TO ANSWER IT, spent since
// the engine asked by a sub-agent at work: refused, it is reported on at once. Nor is
// one given kept waiting behind a turn that is held: the run is at rest without it.
//
// Mutations, each red: say it all the same; go on waiting for the note given.
func TestAnOpenCodeRunGivesUpTheEnginesNoteOnceItsRequestsAreSpent(t *testing.T) {
	t.Parallel()
	var h holdEvents
	begun := h.emit(h.shell("sh_1"), h.shell("sh_2"), h.answers("stop"), h.of("session.execution.succeeded", "ses_main"))
	play := playHold(t, map[string]any{"spent": 4, "cap": 6}, begun, sayWord) // and the answer's step
	if len(play.prompted) != 0 || !slices.Equal(play.given, []bool{false}) {
		t.Errorf("with one request left it said %v and told the helper given %v", play.prompted, play.given)
	}
	play = playHold(t, map[string]any{"spent": 1, "cap": 6}, begun, sayWord, `{"spent":5}`,
		h.emit(h.event("shell.exited", `"id":"sh_1"`)), ocRequest("ses_main", ocAnswer, ocShell), h.emit(h.of("session.execution.started", "ses_main")))
	last := play.reported[len(play.reported)-1]
	if !slices.Equal(play.given, []bool{true}) || !slices.Equal(play.held, []bool{true}) || last["working"] == true || last["steps_left"] != 1.0 {
		t.Errorf("a note given, its helper told %v, then a turn held, %v: it reported last %v, want at rest with one left", play.given, play.held, last)
	}
}

// A RUN HANDED A HOLD ROUTE ASKS AT IT through the note helper in its box, the
// route in a file of the box's and never in the configuration, which names it;
// one handed none is told of none, and ends by the runner's own rule. Each is told
// its cap and where its requests are counted.
//
// Mutations: put the route in the configuration; name no helper, or one the box
// does not hold; tell two jobs' notes by the same ids; tell the cap only where it
// asks.
func TestAnOpenCodeRunIsToldWhereToAskOnlyWhereItHasARoute(t *testing.T) {
	t.Parallel()
	const route = "https://engine.example.com/mcp/the-token/hold"
	ids := map[any]bool{}
	// The box is one the helper has a build for: a run that asks needs it.
	machine := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[runtime.GOARCH]
	for _, hold := range []string{route, route, ""} {
		b := sandbox.NewFakeSandbox("box-1")
		var mu sync.Mutex
		var ran []string
		b.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
			mu.Lock()
			ran = append(ran, cmd)
			mu.Unlock()
			if cmd == executor.NoteHelperUname {
				return sandbox.ExecResult{Stdout: "Linux " + machine + "\n"}, nil
			}
			return sandbox.ExecResult{}, nil
		}
		_, raw, b := writeOpenCodeConfigOn(t, b, sandbox.RunRequest{Brief: "x", Hold: hold, Limits: sandbox.Limits{MaxTurns: 9}})
		p := executor.PathsFor(b)
		var cfg struct {
			Plugins []json.RawMessage `json:"plugins"`
		}
		if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
			t.Fatal(err)
		}
		var over struct {
			Options map[string]any `json:"options"`
		}
		for _, entry := range cfg.Plugins {
			if strings.Contains(string(entry), p.OpenCodeOverPlugin()+`"`) {
				if err := json.Unmarshal(entry, &over); err != nil {
					t.Fatal(err)
				}
			}
		}
		if strings.Contains(raw, "the-token") {
			t.Errorf("the configuration holds the run's token:\n%s", raw)
		}
		if over.Options["count"] != p.OpenCodeCount() || over.Options["cap"] != 9.0 {
			t.Errorf("a run asking at %q is told of its cap %v", hold, over.Options)
		}
		if hold == "" {
			if len(over.Options) != 3 {
				t.Errorf("a run with no route is told %v", over.Options)
			}
			continue
		}
		named, _ := over.Options["hold"].(string)
		at := strings.TrimSuffix(strings.TrimPrefix(named, "{file:"), "}")
		if got, err := b.ReadFile(t.Context(), at); err != nil || string(got) != route {
			t.Errorf("its plugin asks at %q, which holds %q (%v), want the route", named, got, err)
		}
		if over.Options["tries"] != p.HoldTries() || over.Options["unheardMs"] != 60000.0 {
			t.Errorf("its plugin is told %v", over.Options)
		}
		ids[over.Options["notes"]] = true
		if over.Options["helper"] != p.OpenCodeNoteHelper() {
			t.Errorf("its plugin asks through %v, want the box's note helper", over.Options["helper"])
		}
		mu.Lock()
		installed := slices.ContainsFunc(ran, func(cmd string) bool {
			return strings.Contains(cmd, "mv -f ") && strings.Contains(cmd, p.OpenCodeNoteHelper())
		})
		mu.Unlock()
		if !installed {
			t.Errorf("the note helper was never put in place at %s, so the box has none to ask through", p.OpenCodeNoteHelper())
		}
	}
	if len(ids) != 2 {
		t.Errorf("two jobs' notes go under the ids %v, want each its own", ids)
	}
}

// OPENCODE'S WORK IS OF THE MAIN AGENT'S TURN THAT STARTED IT: what an earlier turn
// left keeps that turn's opening, what a later one starts has the later one's, and a
// command a sub-agent started is of the turn that gave the sub-agent its work.
//
// Mutations: date by the newest turn; date a sub-agent's command by its own start.
func TestAnOpenCodeRunSaysWhichTurnStartedItsWork(t *testing.T) {
	t.Parallel()
	var h holdEvents
	starts, ends := "session.execution.started", "session.execution.succeeded"
	play := playHold(t, nil,
		h.emit(h.of(starts, "ses_main"), h.child("ses_sub"), h.shellOf("sh_1", "ses_main")), h.emit(h.of(ends, "ses_main")),
		`{"tick":60000}`,
		h.emit(h.of(starts, "ses_main"), h.shellOf("sh_2", "ses_main"), h.shellOf("sh_s", "ses_sub"), h.of(ends, "ses_sub")),
		h.emit(h.of("session.step.started", "ses_main"), h.of(ends, "ses_main")))
	want := map[string]any{"sh_1": 1_000_000.0, "sh_s": 1_000_000.0, "sh_2": 1_060_000.0}
	if n := len(play.opened); n == 0 || !reflect.DeepEqual(play.opened[n-1], want) {
		t.Errorf("after its second turn the run dates its work %v, want last %v", play.opened, want)
	}
}
