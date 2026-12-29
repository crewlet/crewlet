package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// hookRoute is the hold route a Stop hook's ask reads from its file.
const hookRoute = "https://engine.example.com/mcp/tok/hold"

// hookEnv is a hook's environment: nothing the ask reads, the hold route
// included, which is a file's ([readHoldRoute]).
func hookEnv(string) string { return "" }

// stopRig is a Stop hook's ask on e, in a bubble: each beat it would start and
// each beat it would end, kept.
type stopRig struct {
	mu      sync.Mutex
	beats   []int
	stopped int
}

func (r *stopRig) ask(e *bubbleEngine) stopAsk {
	return stopAsk{
		holder: func(c holdConfig, w io.Writer) (*holder, error) {
			h, err := newHolder(c, w)
			if err != nil {
				return nil, err
			}
			h.to.client = &http.Client{Transport: e}
			h.clock = func() string { return strconv.FormatInt(time.Now().Unix(), 10) }
			return h, nil
		},
		beat: func(_ context.Context, _ flags, said int) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.beats = append(r.beats, said)
			return nil
		},
		stopBeat: func(string) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.stopped++
		},
		due: noteDue, take: take, endWait: hookEndWait,
	}
}

// hookFlags is a Stop hook's flags asking at the hold route, its files in dir.
func hookFlags(t *testing.T, dir string) flags {
	t.Helper()
	f := flags{config: filepath.Join(dir, "take.json"), holdFile: filepath.Join(dir, "hold-url"),
		tries: filepath.Join(dir, "hold-tries"), say: filepath.Join(dir, "hold-said"),
		beat: filepath.Join(dir, "hold-beat"), ended: filepath.Join(dir, "hold-ended"), hookSeconds: 3600}
	write(t, f.holdFile, hookRoute+"\n")
	return f
}

// grokBox is a box home holding the recorded Grok Build Stop's records
// (testdata/grok/2.0.15/hold-*: its sub-agent's transcript, its shell's
// terminal file naming a process that runs), and the flags of its Stop hook.
type grokBox struct {
	f                    flags
	stop, sub, terminal  string
	subID, shellID, home string
}

const (
	grokSession = "57aea275-f653-4003-9951-8d16257e375e"
	grokSub     = "686f134d-4518-474a-a2ff-5428b5c5c2b4"
	grokShellID = "856582"
)

func newGrokBox(t *testing.T) grokBox {
	t.Helper()
	home, dir := t.TempDir(), t.TempDir()
	read := func(name string) string {
		raw, err := os.ReadFile(filepath.Join("testdata", "grok", "2.0.15", name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(string(raw), "@HOME@", home)
	}
	project := filepath.Join(home, ".grok", "agent-host", "projects", "box-home")
	b := grokBox{f: hookFlags(t, dir), stop: read("hold-stop.json"), home: home, subID: grokSub, shellID: grokShellID,
		sub:      filepath.Join(project, "agent-transcripts", grokSession, "subagents", grokSub+".jsonl"),
		terminal: filepath.Join(project, "terminals", grokShellID+".txt")}
	b.f.threadFile, b.f.out = filepath.Join(dir, "thread"), filepath.Join(dir, "said")
	write(t, b.f.threadFile, grokSession+"\n")
	write(t, b.f.config, "{}")
	write(t, b.sub, read("hold-subagent.jsonl"))
	write(t, b.terminal, strings.ReplaceAll(read("hold-terminal.txt"), "@PID@", strconv.Itoa(os.Getpid())))
	return b
}

// write writes text at path, its directory made.
func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// input is b's Stop as its hook reads it.
func (b grokBox) input(t *testing.T) (in grokHookInput) {
	t.Helper()
	if err := json.Unmarshal([]byte(b.stop), &in); err != nil {
		t.Fatal(err)
	}
	return in
}

// fire runs one firing of b's Stop hook on stop, and is its stdout.
func (b grokBox) fire(ctx context.Context, ask stopAsk, stop string) string {
	var out bytes.Buffer
	grokHook(ctx, b.f, strings.NewReader(stop), &out, io.Discard, hookEnv, ask)
	return out.String()
}

// grokBoth is the recorded Stop's two pieces of work as reported.
var grokBoth = []heldWork{{ID: grokSub, Kind: "subagent", Name: "SUBTASKMARK-1 run the steps, then answer"},
	{ID: grokShellID, Kind: "shell", Name: "long sleep"}}

// A RUN WHOSE AGENT RESTS IN ITS STOP HOOK IS ASKED FROM THE HOOK: the hook
// reports what the Stop lists, its sub-agent and its shell by Grok's own ids,
// holds while the engine holds, reports again as the engine asked, hands the
// engine's note back as Grok's block and starts the turn's beat; the next Stop
// ends that beat first, reports the note heard, and an `end` marks the run for
// its script, the hook answering nothing.
//
// Mutations: a hook that hands nothing back on `say`; the note's number not kept;
// tells reported false; the end not marked.
func TestAHookHeldRunIsAskedHeldAskedAgainAndEnded(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newGrokBox(t)
		e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"hold","wait_seconds":120}`),
			told(`{"do":"say","say":"Wait for them, or end?","said":1,"wait_seconds":7200}`)}}
		rig := &stopRig{}
		start := time.Now()
		out := b.fire(t.Context(), rig.ask(e), b.stop)
		if want := `{"decision":"block","reason":"Wait for them, or end?"}`; out != want {
			t.Fatalf("the hook answered %q, want Grok's block %q", out, want)
		}
		if got := e.since(start); !reflect.DeepEqual(got, at(0, 120)) {
			t.Errorf("the hook reported at %v, want at rest and once the engine's wait was over", got)
		}
		for _, try := range e.all() {
			if want := (holdReport{Work: grokBoth, Tells: true}); !reflect.DeepEqual(try.report, want) {
				t.Errorf("the hook reported %+v, want both pieces by Grok's ids, said 0, at rest, by a harness that tells "+
					"its agent itself, and nothing else", try.report)
			}
		}
		if readSaid(b.f.say) != 1 || !reflect.DeepEqual(rig.beats, []int{0}) || rig.stopped != 1 {
			t.Errorf("said %d, beats %v, beats ended %d: want the note's number kept, one beat started on "+
				"the last note heard (0), and the rest's beat ended", readSaid(b.f.say), rig.beats, rig.stopped)
		}
		e2 := &bubbleEngine{answers: []engineAnswer{told(`{"do":"end","why":"chosen"}`)}}
		if out := b.fire(t.Context(), rig.ask(e2), b.stop); out != "" {
			t.Errorf("told to end, the hook answered %q, want nothing", out)
		}
		if got := e2.all()[0].report.Said; got != 1 {
			t.Errorf("the next Stop reported said %d, want 1, the note heard", got)
		}
		if raw, _ := os.ReadFile(b.f.ended); string(raw) != "-\nchosen\n" {
			t.Errorf("the end marked %q, want no stdout's size and the engine's why, chosen", raw)
		}
		if len(rig.beats) != 1 || rig.stopped != 2 {
			t.Errorf("beats %v, ended %d: an end starts no beat, and each Stop ends the last", rig.beats, rig.stopped)
		}
	})
}

// ONLY A RUN'S FIRST END MARKS IT, WITH THE HARNESS'S STDOUT SIZE THEN: the
// script reads the ended run's report past that size, so a later end, of a
// run the harness started of its own, keeps the mark; a size that cannot be
// read is `-`, never a size the script would read past.
//
// Mutations: a later end rewrites the mark (the anchor moved to the later
// run); the size left out, or 0 for an unread one.
func TestOnlyARunsFirstEndMarksItWithItsStdoutSize(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := flags{ended: filepath.Join(dir, "hold-ended"), report: filepath.Join(dir, "result.json")}
	write(t, f.report, "{\"payload_type\":\"run.lifecycle.started\"}\n")
	if err := markEnded(f, "chosen"); err != nil {
		t.Fatal(err)
	}
	write(t, f.report, "{\"payload_type\":\"run.lifecycle.started\"}\n{\"payload_type\":\"run.terminal.completed\"}\n")
	if err := markEnded(f, "again"); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(f.ended); string(raw) != "41\nchosen\n" {
		t.Errorf("two ends marked %q, want the first's: the stdout's 41 bytes then, and its why", raw)
	}
	unread := flags{ended: filepath.Join(dir, "unread-ended"), report: filepath.Join(dir, "none")}
	if err := markEnded(unread, "chosen"); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(unread.ended); string(raw) != "-\nchosen\n" {
		t.Errorf("an end beside no stdout marked %q, want no size", raw)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".hold-ended-*")); len(left) != 0 {
		t.Errorf("the marks left %v behind", left)
	}
}

// A RUN'S END IS MARKED WHERE ITS DIRECTORY TAKES NO HARD LINK: the mark is
// then created only where none stands and written whole in one write, so the
// first end still marks and a later end keeps it, and no file is left beside;
// so for each refusal link(2) gives, an older kernel's FUSE ENOSYS among them.
// A link that failed otherwise, its file removed by the next job's clear,
// marks nothing: that directory is the next job's.
//
// Mutations: no fallback, so the end goes unmarked; a fallback that writes
// over a standing mark; a fallback on any failure; any refusal left out.
func TestARunsEndIsMarkedWhereItsDirectoryTakesNoLink(t *testing.T) {
	t.Parallel()
	for _, refused := range []syscall.Errno{syscall.EPERM, syscall.ENOTSUP, syscall.EOPNOTSUPP, syscall.EMLINK,
		syscall.ENOSYS} {
		t.Run(refused.Error(), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			f := flags{ended: filepath.Join(dir, "hold-ended"), report: filepath.Join(dir, "result.json")}
			write(t, f.report, "{}\n")
			noLink := func(string, string) error { return &os.LinkError{Op: "link", Err: refused} }
			if err := markEndedBy(f, "chosen", noLink); err != nil {
				t.Fatal(err)
			}
			write(t, f.report, "{}\n{}\n")
			if err := markEndedBy(f, "again", noLink); err != nil {
				t.Fatal(err)
			}
			if raw, _ := os.ReadFile(f.ended); string(raw) != "3\nchosen\n" {
				t.Errorf("two ends with no link marked %q, want the first's: the stdout's 3 bytes then, and its why", raw)
			}
			if left, _ := filepath.Glob(filepath.Join(dir, ".hold-ended-*")); len(left) != 0 {
				t.Errorf("the marks left %v behind", left)
			}
		})
	}

	dir := t.TempDir()
	cleared := flags{ended: filepath.Join(dir, "hold-ended"), report: filepath.Join(dir, "result.json")}
	write(t, cleared.report, "{}\n")
	gone := func(string, string) error { return &os.LinkError{Op: "link", Err: syscall.ENOENT} }
	if err := markEndedBy(cleared, "chosen", gone); err == nil {
		t.Error("an end whose file went before its link marked without an error")
	}
	if _, err := os.Stat(cleared.ended); !os.IsNotExist(err) {
		t.Errorf("an end whose file went before its link left a mark: %v", err)
	}
}

// GROK'S EXIT ASKS NOTHING: the Stop 2.0.15 fires as it exits (`shutdown`) is
// followed by no request, so a note it took or was told would reach nobody.
//
// Mutation: ask at every Stop.
func TestGrokShutdownAsksNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newGrokBox(t)
		e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"end","why":"chosen"}`)}}
		rig := &stopRig{}
		stop := strings.Replace(b.stop, `"reason":"end_turn"`, `"reason":"shutdown"`, 1)
		if out := b.fire(t.Context(), rig.ask(e), stop); out != "" || len(e.all()) != 0 || rig.stopped != 0 {
			t.Errorf("a shutdown Stop answered %q after %d reports, ending %d beats; want nothing at all", out,
				len(e.all()), rig.stopped)
		}
	})
}

// WHAT THE ENGINE ANSWERS DECIDES THE TRY'S RECORD: only its own 502 turns a try
// away, a 500 never; a Retry-After is waited out; every try is at rest.
//
// Mutations: count a 500 as turned away; ignore the engine's header; ignore
// Retry-After.
func TestAHooksTriesAreKeptAsTheEngineAnswered(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		first  engineAnswer
		second time.Duration
		away   bool
	}{
		{"the engine's own 502", engineAnswer{status: 502, engine: true}, time.Second, true},
		{"a proxy's 502", engineAnswer{status: 502}, time.Second, false},
		{"a 500", engineAnswer{status: 500, engine: true}, time.Second, false},
		{"a 400 asking 7 s", engineAnswer{status: 400, engine: true, after: 7}, 7 * time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				b := newGrokBox(t)
				e := &bubbleEngine{answers: []engineAnswer{tc.first, told(`{"do":"end","why":"chosen"}`)}}
				start := time.Now()
				b.fire(t.Context(), (&stopRig{}).ask(e), b.stop)
				if got := e.since(start); !reflect.DeepEqual(got, []time.Duration{0, tc.second}) {
					t.Errorf("tried at %v, want 0 and %v", got, tc.second)
				}
				raw, _ := os.ReadFile(b.f.tries)
				fields := strings.Fields(string(raw))
				first, last := strconv.FormatInt(start.Unix(), 10), strconv.FormatInt(start.Add(tc.second).Unix(), 10)
				away := "-"
				if tc.away {
					away = first
				}
				if want := []string{last, away, "200", last, "0"}; !reflect.DeepEqual(fields, want) {
					t.Errorf("the record reads %q, want %q", fields, want)
				}
			})
		})
	}
}

// A TURN'S BEAT NEVER SAYS THE AGENT RESTED: the record's last try moves on with
// each beat, and its RESTED stays the Stop's, so a run that asked a person is
// judged on a try made at rest alone; the note the Stop handed is kept in the
// record as given from its block on, so a run ended before its next report is
// never resumed with it; the beat removes the file naming it once it has made
// its last try.
//
// Mutations: a beat that reports at rest; a beat that leaves its file; a note
// handed but not recorded given.
func TestATurnsBeatNeverSaysTheAgentRested(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newGrokBox(t)
		e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"say","say":"Still at it?","said":1}`)}}
		start := time.Now()
		b.fire(t.Context(), (&stopRig{}).ask(e), b.stop)
		rested := strconv.FormatInt(start.Unix(), 10)
		if raw, _ := os.ReadFile(b.f.tries); len(strings.Fields(string(raw))) != 5 || strings.Fields(string(raw))[4] != "1" {
			t.Errorf("the record reads %q once the Stop handed note 1, want it given", raw)
		}
		mark := procMark(4242, "0a1b")
		write(t, b.f.beat, string(mark))
		beat := &bubbleEngine{answers: []engineAnswer{told(`{"do":"hold","wait_seconds":7200}`)}}
		h := (&stopRig{}).ask(beat).holder
		hb, err := h(holdConfig{route: hookRoute, tries: b.f.tries, said: 1, name: "hook-beat"}, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		ended := make(chan struct{})
		go func() { beatTurn(ctx, hb, 1, b.f.beat, mark, strings.NewReader("")); close(ended) }()
		time.Sleep(650 * time.Second)
		cancel()
		<-ended
		if got := beat.since(start); !reflect.DeepEqual(got, at(0, 300, 600)) {
			t.Errorf("the beat reported at %v, want every five minutes", got)
		}
		for _, try := range beat.all() {
			if !try.report.Working || try.report.Said != 1 {
				t.Errorf("a beat reported %+v, want working, the last note heard 1", try.report)
			}
		}
		raw, _ := os.ReadFile(b.f.tries)
		fields := strings.Fields(string(raw))
		if want := strconv.FormatInt(start.Add(600*time.Second).Unix(), 10); len(fields) != 5 || fields[0] != want ||
			fields[3] != rested || fields[4] != "1" {
			t.Errorf("the record reads %q, want its last try at %s and its rest still the Stop's %s", fields, want, rested)
		}
		if _, err := os.Stat(b.f.beat); !os.IsNotExist(err) {
			t.Errorf("the beat left the file naming it: %v", err)
		}
	})
}

// A TURN'S BEAT GOES ON ONLY WHILE ITS FILE NAMES IT: it waits for its stdin's
// end, which its starter closes once -beat names it ([startBeat]), so a mark
// not yet written is never taken for one gone. Once the next job's clear
// removed the mark or that job's beat wrote its own, a try under way keeps
// nothing in that job's record (its note given would take that job's answer
// for one already given), and the beat tries no more, says why and stops,
// leaving the next job's mark.
//
// Mutations: a beat that goes on before its stdin ends; one that checks no
// mark; a record written whoever's run it is.
func TestATurnsBeatGoesOnOnlyWhileItsFileNamesIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newGrokBox(t)
		const nextTries = "5.00 - 200 5.00 0\n"
		write(t, b.f.tries, "100.00 - 200 100.00 1\n")
		mark, next := procMark(4242, "0a1b"), procMark(4343, "2c3d")
		// The engine forgets the run after the first try, so a beat that goes on
		// ends at its second.
		e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"hold","wait_seconds":60}`),
			{status: http.StatusNotFound, engine: true}}}
		var warned bytes.Buffer
		hb, err := (&stopRig{}).ask(e).holder(holdConfig{route: hookRoute, tries: b.f.tries, said: 1,
			name: "hook-beat"}, &warned)
		if err != nil {
			t.Fatal(err)
		}
		hb.to.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			// The next job's clear and its own beat, under the first try; the
			// client's goroutine, so no Fatal.
			for path, text := range map[string]string{b.f.beat: string(next), b.f.tries: nextTries} {
				if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
					t.Error(err)
				}
			}
			return e.RoundTrip(r)
		})}
		stdin, marked := io.Pipe()
		ended := make(chan struct{})
		go func() { beatTurn(t.Context(), hb, 1, b.f.beat, mark, stdin); close(ended) }()
		synctest.Wait()
		select {
		case <-ended:
			t.Fatal("the beat stopped before its starter marked it")
		default:
		}
		write(t, b.f.beat, string(mark))
		_ = marked.Close()
		<-ended
		if got := len(e.all()); got != 1 {
			t.Errorf("the beat tried %d times, want 1: none once the next job took -beat", got)
		}
		if raw, err := os.ReadFile(b.f.tries); err != nil || string(raw) != nextTries {
			t.Errorf("the next job's record reads %q (%v), want %q: the beat kept its try there", raw, err, nextTries)
		}
		if raw, err := os.ReadFile(b.f.beat); err != nil || string(raw) != string(next) {
			t.Errorf("the next job's beat's mark reads %q (%v), want it standing", raw, err)
		}
		if !strings.Contains(warned.String(), errBeatOutlived.Error()) {
			t.Errorf("the beat said %q, want why it stopped: %v", warned.String(), errBeatOutlived)
		}
	})
}

// AN ENGINE THAT NEVER ANSWERS LEAVES THE RUN TO ITS DEFAULT RULES: the ask
// gives up before the harness's limit on the hook, and the hook answers
// nothing, as one with nothing to hand over does: no note's number kept, no
// beat, no end.
//
// Mutations: ask past the hook's limit; hand something over on no answer.
func TestNoAnswerLeavesTheFinishToTheDefault(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newGrokBox(t)
		b.f.hookSeconds = 120
		e := &bubbleEngine{answers: []engineAnswer{{unreached: true}}}
		rig := &stopRig{}
		start := time.Now()
		out := b.fire(t.Context(), rig.ask(e), b.stop)
		if took := time.Since(start); took != 120*time.Second-hookHoldMargin {
			t.Errorf("the ask gave up after %v, want %v, its margin before the hook's limit", took,
				120*time.Second-hookHoldMargin)
		}
		if _, err := os.Stat(b.f.ended); out != "" || len(rig.beats) != 0 || readSaid(b.f.say) != 0 ||
			!os.IsNotExist(err) {
			t.Errorf("unanswered, the hook answered %q, beat %v, said %d: want nothing handed over",
				out, rig.beats, readSaid(b.f.say))
		}
	})
}

// EACH PIECE OF WORK KEEPS ITS ID FROM ONE LOOK TO THE NEXT, as the harness's
// record grows: what ended is dropped, or marked untold where its agent has yet to
// hear of it, what runs is listed under the same id, from each harness's own
// source, recorded and cut in two.
//
// Mutations: a Muse sub-agent's result not read; an agy command's end not read;
// a Grok shell's status not read.
func TestWorkKeepsItsIDAcrossLooks(t *testing.T) {
	t.Parallel()
	museLoop := heldWork{ID: "01a287a5-6e7b-7960-a73d-51a1976857cc", Kind: "shell",
		Name: "while :; do date +%s >> $HOME/beat; sleep 1; done"}
	museSub := heldWork{ID: "01a287a5-6d43-70c3-b677-3b57b2ba19a8", Kind: "subagent",
		Name: "SUBTASKMARK-1 run the steps, then answer"}
	agy := func(n string, command string) heldWork {
		return heldWork{ID: "d44c3fee-e20f-4880-95a7-df51d2f7a3e6/task-" + n, Kind: "shell", Name: command}
	}
	beat := "while :; do date +%s >> $HOME/beat; sleep 1; done"
	for _, tc := range []struct {
		name         string
		look         func(t *testing.T) (hookLook, func())
		first, after []heldWork
	}{
		{name: "grok", look: func(t *testing.T) (hookLook, func()) {
			b := newGrokBox(t)
			return newGrokWatch(b.input(t), b.f).look, func() {
				raw, _ := os.ReadFile(b.terminal)
				write(t, b.terminal, strings.Replace(string(raw), "status: running", "status: completed", 1))
			}
		}, first: grokBoth, after: []heldWork{grokBoth[0], {ID: grokShellID, Kind: "shell", Name: grokBoth[1].Name, untold: true}}},
		{name: "muse", look: func(t *testing.T) (hookLook, func()) {
			dir := t.TempDir()
			main := filepath.Join(dir, "session.jsonl")
			lines := strings.SplitAfter(readFixture(t, "muse/1.4.25/hold-session.jsonl"), "\n")
			write(t, main, strings.Join(lines[:8], ""))
			write(t, filepath.Join(dir, "subagent", "01a287a5-6d6d-7c10-a994-a2c41d0d9802", "session.jsonl"),
				readFixture(t, "muse/1.4.25/hold-child.jsonl"))
			pointer := filepath.Join(dir, "count-record")
			write(t, pointer, main+"\n0\n")
			return newMuseWatch(pointer).look, func() {
				write(t, main, strings.Join(lines, "")+`{"payload":{"kind":"subagent_control","record":`+
					`{"kind":"result_ready","subagent_id":"01a287a5-6d43-70c3-b677-3b57b2ba19a8"}}}`+"\n")
			}
		}, first: []heldWork{museSub, museLoop}, after: []heldWork{museLoop}},
		{name: "agy", look: func(t *testing.T) (hookLook, func()) {
			transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
			lines := strings.SplitAfter(readFixture(t, "agy/1.5.30/hold-transcript.jsonl"), "\n")
			write(t, transcript, strings.Join(lines[:7], ""))
			return newAgyWatch(transcript, false, "").look, func() { write(t, transcript, strings.Join(lines[:8], "")) }
		}, first: []heldWork{agy("2", beat), agy("3", "sleep 2; echo SHORT"),
			agy("4", `trap '' TERM; echo "quoted"; while :; do date +%s >> $HOME/beat; sleep 1; done`)},
			after: []heldWork{agy("2", beat),
				agy("4", `trap '' TERM; echo "quoted"; while :; do date +%s >> $HOME/beat; sleep 1; done`)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			look, grow := tc.look(t)
			first, err := look(t.Context())
			if err != nil || !reflect.DeepEqual(first, tc.first) {
				t.Fatalf("the first look is %+v (%v), want %+v", first, err, tc.first)
			}
			grow()
			after, err := look(t.Context())
			if err != nil || !reflect.DeepEqual(after, tc.after) {
				t.Errorf("the next look is %+v (%v), want %+v", after, err, tc.after)
			}
		})
	}
}

// readFixture is the notehelper's testdata file name.
func readFixture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// A COMMAND'S CREDENTIAL NEVER LEAVES THE BOX IN A NAME: what a piece of work is
// called is a hold report's name ([holdName]), redacted whole before it is cut
// to its bound, so neither the whole credential nor half of one reaches the
// engine, which keeps the first line.
//
// Mutation: name work by its command as written.
func TestACommandsCredentialNeverLeavesInAName(t *testing.T) {
	t.Parallel()
	token := "ghp_" + strings.Repeat("A1b2C3d4E5", 4)[:36]
	command := `curl -H "Authorization: token ` + token + `" https://api.example.com/repos` + "\nsleep 100000" +
		strings.Repeat(" x", holdNameBytes)
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	step, _ := json.Marshal(map[string]any{"step_index": 2, "source": "MODEL", "status": "RUNNING",
		"content": "Tool is running as a background task with task id: c0ffee00-0000-4000-8000-000000000001/task-2\n" +
			"Task Description: " + command + "\nTask logs are available at: file:///box/task-2.log"})
	write(t, transcript, string(step)+"\n")
	work, err := newAgyWatch(transcript, false, "").look(t.Context())
	if err != nil || len(work) != 1 {
		t.Fatalf("the look is %+v (%v), want the one command", work, err)
	}
	if name := work[0].Name; strings.Contains(name, token) || strings.Contains(name, token[:20]) ||
		!strings.HasPrefix(name, "curl -H") || len(name) > holdNameBytes {
		t.Errorf("the command is named %q, want it within %d bytes, the credential redacted", name, holdNameBytes)
	}
}

// A NOTE TOO LONG FOR THE HARNESS'S STDOUT IS CUT TO FIT, never dropped, and
// says it was cut, so the agent knows it has a part: Muse Code reads nothing of
// a hook past 16,384 bytes. A note that fits is whole, with no such word.
//
// Mutations: write the block whole whatever its size; cut it unsaid.
func TestANoteIsCutToTheHarnesssCeiling(t *testing.T) {
	t.Parallel()
	said := fmt.Sprintf(noteCut, museAnswerBytes)
	for name, c := range map[string]struct {
		note string
		cut  bool
	}{
		"too long": {note: strings.Repeat("é", 20000), cut: true},
		"fitting":  {note: strings.Repeat("é", 5000)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			if !writeBlock(&out, "block", c.note, museAnswerBytes) {
				t.Fatal("nothing was written")
			}
			var block map[string]string
			if err := json.Unmarshal(out.Bytes(), &block); err != nil || out.Len() > museAnswerBytes ||
				block["decision"] != "block" || len(block["reason"]) < museAnswerBytes/2 {
				t.Errorf("the block is %d bytes (%v), reason %d bytes: want a whole block within %d", out.Len(), err,
					len(block["reason"]), museAnswerBytes)
			}
			reason := block["reason"]
			if got := strings.HasSuffix(reason, said); got != c.cut || (!c.cut && reason != c.note) ||
				!strings.HasPrefix(c.note, strings.TrimSuffix(reason, said)) {
				t.Errorf("the note reads as cut %v (%d bytes), want %v, the rest the note's own start", got,
					len(reason), c.cut)
			}
		})
	}
}

// A RUN HELD FOR A SUB-AGENT IS REPORTED AS THE LAST STEP UNDER ITS CAP IS SPENT, since
// the engine waits for none past it: once, and at none of the steps before it, since each
// report is written to the run's record. A shell asks no model anything, so beside one
// alone no step is counted, unless its end wakes a sub-agent.
//
// Mutations, each red: say it never, or at each step; count beside a shell alone; leave
// out one that wakes a sub-agent; take a count that cannot be read for none left.
func TestARunHeldForASubAgentIsReportedAsItsLastStepIsSpent(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		work  []heldWork
		tells bool
	}{
		"a sub-agent":                {work: []heldWork{sub}, tells: true},
		"a sub-agent beside a shell": {work: []heldWork{shell, sub}, tells: true},
		"a shell that wakes one":     {work: []heldWork{{ID: "b1", Kind: "shell", Name: "make", Wakes: true}}, tells: true},
		"a shell":                    {work: []heldWork{shell}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var mu sync.Mutex
				count, reads := func() (*int, error) { return new(3), nil }, 0
				left := func(context.Context) (*int, error) {
					mu.Lock()
					defer mu.Unlock()
					reads++
					return count()
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				src := newHoldSource()
				_, _, changed, _ := src.now()
				go watchHook(ctx, func(context.Context) ([]heldWork, error) { return c.work, nil }, 2, left, src, defaultPacing)
				for _, stage := range []struct {
					name  string
					count func() (*int, error)
					says  bool
					want  *holdReport
				}{
					{"at first", func() (*int, error) { return new(3), nil }, true, &holdReport{Work: c.work, Said: 2}},
					{"with one left", func() (*int, error) { return new(1), nil }, false, &holdReport{Work: c.work, Said: 2}},
					{"with no count", func() (*int, error) { return nil, errors.New("half a line") }, false,
						&holdReport{Work: c.work, Said: 2}},
					{"with none left", func() (*int, error) { return new(0), nil }, c.tells, &holdReport{Work: c.work, Said: 2,
						StepsLeft: map[bool]*int{true: new(0)}[c.tells]}},
				} {
					mu.Lock()
					count = stage.count
					mu.Unlock()
					time.Sleep(10 * time.Second)
					said := false
					select {
					case <-changed:
						said = true
					default:
					}
					var got *holdReport
					got, _, changed, _ = src.now()
					if said != stage.says || !reflect.DeepEqual(got, stage.want) {
						t.Errorf("%s: a report to make %v, %+v; want %v, %+v", stage.name, said, got, stage.says, stage.want)
					}
				}
				mu.Lock()
				defer mu.Unlock()
				if (reads != 0) != c.tells {
					t.Errorf("its steps were counted %d times, want any: %v", reads, c.tells)
				}
			})
		})
	}
}
