package executor_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// holdPlay is one run of the over plugin against a scripted engine
// (opencode_hold_probe.mjs): what it reported and said to the session, in order,
// and what it left.
type holdPlay struct {
	asked    []map[string]any
	prompted []map[string]any
	unasked  int
	word     string
	waiting  int
	tries    []string
}

// playHold plays steps, each a JSON object, with more set over the options a run
// that asks is given.
func playHold(t *testing.T, more map[string]any, steps ...string) holdPlay {
	t.Helper()
	dir := t.TempDir()
	options := map[string]any{"file": filepath.Join(dir, "over"), "hold": "https://engine.example.com/mcp/t/hold",
		"tries": filepath.Join(dir, "tries"), "notes": "msg_0123456789abcdef01234567"}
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
			Asked, Prompted, Unasked map[string]any
			Word                     *string
		}
		Waiting int
		Tries   string
	}
	if err = json.Unmarshal(out, &got); err != nil {
		t.Fatalf("the probe's report: %v\n%s", err, out)
	}
	play := holdPlay{waiting: got.Waiting, tries: strings.Fields(got.Tries)}
	for _, did := range got.Did {
		switch {
		case did.Asked != nil:
			play.asked = append(play.asked, did.Asked)
		case did.Prompted != nil:
			play.prompted = append(play.prompted, did.Prompted)
		case did.Unasked != nil:
			play.unasked++
		case did.Word != nil:
			play.word = *did.Word
		}
	}
	if play.unasked != 0 {
		t.Errorf("%d answers had no report to answer", play.unasked)
	}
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
	holdAnswer = `{"answer":{"do":"hold","said":0,"wait_seconds":100}}`
	endAnswer  = `{"answer":{"do":"end","why":"chosen","said":0}}`
)

// AN OPENCODE RUN THAT ASKS ENDS ON THE ENGINE'S WORD ALONE: it lists the shells
// and the subagents its main agent rests beside, again when due or when what runs
// changes, and leaves its word at `end`, to stand whatever happens after.
//
// Mutations: list a working subagent's shells; leave the word at rest, as a run that asks nothing does; list the
// shells alone; wait the interval out though the work changed; take the word back.
func TestAnOpenCodeRunThatAsksEndsOnTheEnginesWordAlone(t *testing.T) {
	t.Parallel()
	var h holdEvents
	shell, child := heldWork("sh_1", "shell", "make watch"), heldWork("ses_sub", "subagent", "read the logs")
	play := playHold(t, nil,
		h.emit(h.child("ses_sub"), h.shell("sh_1"), h.turn("ses_main", "msg_1")), holdAnswer,
		`{"tick":99000}`, `{"tick":1000}`, holdAnswer,
		h.emit(h.turn("ses_sub", "msg_s")), h.emit(h.turn("ses_main", "msg_2")), holdAnswer, endAnswer,
		h.emit(h.turn("ses_main", "msg_3")), `{"tick":600000}`)
	var listed [][]any
	for _, asked := range play.asked {
		work, _ := asked["work"].([]any)
		if working, _ := asked["working"].(bool); !working {
			listed = append(listed, work)
		}
		if asked["said"] != 0.0 || asked["tells"] != true {
			t.Errorf("reported %+v, want no note heard and its harness telling of each end", asked)
		}
		if _, capped := asked["requests_left"]; capped {
			t.Errorf("reported %+v of a run with no cap", asked)
		}
	}
	if want := [][]any{{child, shell}, {child, shell}, {shell}}; !reflect.DeepEqual(listed, want) {
		t.Errorf("at rest it listed %v, want %v", listed, want)
	}
	if play.word != "msg_2 ended\n" {
		t.Errorf("its word is %q, want its last step, ended", play.word)
	}
	if play.waiting != 0 || len(play.prompted) != 0 {
		t.Errorf("it asked %d times more once told to end, and said %v", play.waiting, play.prompted)
	}
	// A SUBAGENT'S COMMANDS ARE ITS OWN WHILE IT WORKS, each asked about otherwise,
	// and what it leaves running is listed once it has ended.
	left := heldWork("sh_s2", "shell", "make all")
	play = playHold(t, nil,
		h.emit(h.child("ses_sub"), h.shellOf("sh_s1", "ses_sub"), h.shellOf("sh_1", "ses_main"), h.turn("ses_main", "msg_1")), holdAnswer,
		h.emit(h.event("shell.exited", `"id":"sh_s1"`), h.shellOf("sh_s2", "ses_sub")),
		h.emit(h.turn("ses_sub", "msg_s")), h.emit(h.turn("ses_main", "msg_2")), holdAnswer, holdAnswer)
	main := heldWork("sh_1", "shell", "make all")
	listed = nil
	for _, asked := range play.asked {
		work, _ := asked["work"].([]any)
		if working, _ := asked["working"].(bool); !working {
			listed = append(listed, work)
		}
	}
	if want := [][]any{{child, main}, {main, left}}; !reflect.DeepEqual(listed, want) {
		t.Errorf("beside a subagent that runs commands it listed %v, want %v", listed, want)
	}
	// AND WITH NOTHING LEFT RUNNING THERE IS NOTHING TO ASK.
	if play := playHold(t, nil, h.emit(h.shell("sh_1"), h.event("shell.exited", `"id":"sh_1"`), h.turn("ses_main", "msg_1")),
		`{"tick":600000}`); len(play.asked) != 0 || play.word != "" {
		t.Errorf("with nothing running it asked %v and left %q", play.asked, play.word)
	}
}

// A NOTE THE ENGINE SAYS OPENS ONE TURN, and is reported heard once that turn has
// ended, the box saying meanwhile only that it is there. One said again goes to
// the session under its first id, which OpenCode admits once.
//
// Mutations: report the note heard as it is given; give a repeat another id; go
// silent while the agent works; hold the run on a note that was never delivered;
// keep a beat as a rest.
func TestAnEnginesNoteOpensOneTurnOfAnOpenCodeRun(t *testing.T) {
	t.Parallel()
	const say, id = `{"answer":{"do":"say","say":"What now?","said":1,"wait_seconds":100}}`, "msg_0123456789abcdef0123456700000001"
	said := func(play holdPlay) (out []any) {
		for _, asked := range play.asked {
			out = append(out, fmt.Sprint(asked["said"], " ", asked["working"] == true))
		}
		return out
	}
	var h holdEvents
	note := map[string]any{"sessionID": "ses_main", "id": id, "text": "What now?"}
	delivered := h.event("session.inbox.delivered", `"sessionID":"ses_main","inboxID":"`+id+`"`)
	rests := h.emit(h.shell("sh_1"), h.turn("ses_main", "msg_1"))

	play := playHold(t, nil, rests, say, holdAnswer,
		h.emit(h.of("session.execution.started", "ses_main"), delivered), `{"tick":100000}`, holdAnswer,
		h.emit(h.turn("ses_main", "msg_2")), endAnswer)
	if want := []any{"0 false", "0 true", "0 true", "1 false"}; !reflect.DeepEqual(said(play), want) {
		t.Errorf("it reported %v, want %v", said(play), want)
	}
	if !reflect.DeepEqual(play.prompted, []map[string]any{note}) {
		t.Errorf("it said %v, want %v once", play.prompted, note)
	}
	// A BEAT IS NO REST: the record keeps when the agent last rested, which a run
	// that asked a person ends on (sandbox.HeldAsked).
	play = playHold(t, nil, rests, say, holdAnswer,
		h.emit(h.of("session.execution.started", "ses_main"), delivered), `{"tick":100000}`, holdAnswer)
	if want := []string{"1100.00", "-", "200", "1000.00"}; !reflect.DeepEqual(play.tries, want) {
		t.Errorf("in a turn it kept %v, want %v", play.tries, want)
	}

	for name, steps := range map[string][]string{
		"never delivered": {rests, say, holdAnswer, `{"tick":60000}`, say},
		"refused":         {`{"prompt":"fails"}`, rests, say, `{"tick":1000}`, say},
	} {
		play := playHold(t, nil, steps...)
		if !reflect.DeepEqual(play.prompted, []map[string]any{note, note}) {
			t.Errorf("%s: it said %v, want the note again under its id", name, play.prompted)
		}
		for _, asked := range play.asked {
			if asked["said"] != 0.0 {
				t.Errorf("%s: it reported %v, want no note heard", name, asked)
			}
		}
	}
}

// NOTHING BUT THE ENGINE'S WORD ENDS IT: any other answer, or none, is asked again,
// no sooner than it says, and each try is kept with what it was answered. Only the
// engine's own 502 or 503 is a turn away.
//
// Mutations: end on a failed try; ask again at once; count a proxy's 503 as the
// engine's; keep no record of a try nothing answered, or of its rest.
func TestAnOpenCodeRunAsksUntilTheEngineAnswers(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		answer   string
		wait     int
		answered string
		away     bool
		ends     bool
	}{
		"no answer":              {answer: `{"status":0}`, wait: 1000, answered: "0"},
		"the engine's 503":       {answer: `{"status":503,"headers":{"X-Crewlet-Engine":"1","Retry-After":"5"}}`, wait: 5000, answered: "503", away: true},
		"a proxy's 503":          {answer: `{"status":503}`, wait: 1000, answered: "503"},
		"a report not recorded":  {answer: `{"status":500,"headers":{"X-Crewlet-Engine":"1","Retry-After":"300"}}`, wait: 300000, answered: "500"},
		"an answer that is none": {answer: `{"do":"dance"}`, wait: 1000, answered: "200"},
		"a token it knows not":   {answer: `{"status":401}`, answered: "401", ends: true},
		"a run that is over":     {answer: `{"status":404}`, answered: "404", ends: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var h holdEvents
			steps := []string{h.emit(h.shell("sh_1"), h.turn("ses_main", "msg_1")), `{"answer":` + c.answer + `}`}
			if !c.ends {
				// WORK THAT CHANGES MEANWHILE does not cut the wait short.
				steps = append(steps, h.emit(h.shell("sh_2")), fmt.Sprintf(`{"tick":%d}`, c.wait-1))
			}
			play := playHold(t, nil, steps...)
			if len(play.asked) != 1 || (play.word != "") != c.ends {
				t.Errorf("it asked %d times and left %q before its wait was out", len(play.asked), play.word)
			}
			if len(play.tries) != 4 || play.tries[2] != c.answered || (play.tries[1] != "-") != c.away || play.tries[3] != play.tries[0] {
				t.Errorf("it kept %v, want %s, turned away: %v", play.tries, c.answered, c.away)
			}
			if c.ends {
				return
			}
			if play = playHold(t, nil, append(steps, `{"tick":1}`)...); len(play.asked) != 2 || play.waiting != 1 {
				t.Errorf("it asked %d times once its wait was out, want twice", len(play.asked))
			}
		})
	}
}

// A CAPPED RUN SAYS WHAT IS LEFT UNDER ITS CAP, off the count its plugin keeps, and
// none where that cannot be read: a note it could not answer would be a lost one.
//
// Mutation: report no cap for a count that cannot be read.
func TestACappedOpenCodeRunSaysWhatItsCapLeaves(t *testing.T) {
	t.Parallel()
	count := filepath.Join(t.TempDir(), "count.json")
	if err := os.WriteFile(count, []byte(`{"started":true,"requests":7,"undecided":0}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]float64{count: 5, count + ".none": 0} {
		var h holdEvents
		play := playHold(t, map[string]any{"count": file, "cap": 12}, h.emit(h.shell("sh_1"), h.turn("ses_main", "msg_1")))
		if len(play.asked) != 1 || play.asked[0]["requests_left"] != want {
			t.Errorf("it reported %v, want %v left", play.asked, want)
		}
	}
}

// A RUN HANDED A HOLD ROUTE ASKS AT IT, the route in a file of the box's and never
// in the configuration, which names it; one handed none is told of none, and ends
// by the runner's own rule.
//
// Mutations: put the route in the configuration; leave out the script that asks;
// tell two jobs' notes by the same ids.
func TestAnOpenCodeRunIsToldWhereToAskOnlyWhereItHasARoute(t *testing.T) {
	t.Parallel()
	const route = "https://engine.example.com/mcp/the-token/hold"
	ids := map[any]bool{}
	for _, hold := range []string{route, route, ""} {
		_, raw, b := writeOpenCodeConfigIn(t, sandbox.RunRequest{Brief: "x", Hold: hold, Limits: sandbox.Limits{MaxTurns: 9}})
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
		if hold == "" {
			if len(over.Options) != 1 {
				t.Errorf("a run with no route is told %v", over.Options)
			}
			continue
		}
		named, _ := over.Options["hold"].(string)
		at := strings.TrimSuffix(strings.TrimPrefix(named, "{file:"), "}")
		if got, err := b.ReadFile(t.Context(), at); err != nil || string(got) != route {
			t.Errorf("its plugin asks at %q, which holds %q (%v), want the route", named, got, err)
		}
		if over.Options["tries"] != p.HoldTries() || over.Options["count"] != p.OpenCodeCount() || over.Options["cap"] != 9.0 {
			t.Errorf("its plugin is told %v", over.Options)
		}
		ids[over.Options["notes"]] = true
		want, err := os.ReadFile("hold_ask.js")
		if err != nil {
			t.Fatal(err)
		}
		if got, err := b.ReadFile(t.Context(), p.OpenCodeOverPlugin()+"/hold_ask.js"); err != nil || string(got) != string(want) {
			t.Errorf("what asks is not beside the plugin (%v)", err)
		}
	}
	if len(ids) != 2 {
		t.Errorf("two jobs' notes go under the ids %v, want each its own", ids)
	}
}
