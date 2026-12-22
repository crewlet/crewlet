package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/incarnation"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// EVERY RECORD THAT DATES A NOTE DATES IT BETWEEN THE STEP BEFORE IT AND THE REPLY
// THAT READ IT, off a recorded session of each harness: past the last call of that
// step, so an answer the step posted never counts for the note, and no later than
// the reply, so the reply's own answer does.
//
// Mutations: date a Hermes note by its row, stamped as it is stored after the
// reply; a Kimi one by its line, or a Muse one by its hook's end, which other calls
// of the batch may follow; a Copilot one by the usage record's line, written once
// the reply is in.
func TestARecordDatesANoteBetweenItsStepAndTheReplyThatReadIt(t *testing.T) {
	t.Parallel()
	at := func(stamp string) time.Time {
		t.Helper()
		out, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	one := func(held []heldNote, err error) (time.Time, error) {
		if err != nil || len(held) != 1 {
			t.Errorf("held %v (%v), want one note", held, err)
			return time.Time{}, err
		}
		return held[0].seen, nil
	}
	ctx := t.Context()
	for name, tc := range map[string]struct {
		read              func() (time.Time, error)
		step, seen, reply time.Time
	}{
		QwenCodeName: {func() (time.Time, error) {
			return one(qwenNotesHeld(ctx, bytes.NewReader(recordedQwenChat(t, "chat-note.jsonl")),
				qwenTakes("MARK-R6-START drained note MARK-R6-END"), nil, 0, qwenTestBound, nil))
		}, at("2026-11-22T16:44:06.493Z"), at("2026-11-22T16:44:09.583Z"), at("2026-11-22T16:44:09.664Z")},
		CodexName: {func() (time.Time, error) {
			return one(codexNotesHeld(ctx, bytes.NewReader(codexFixture(t, "steered/note-in-a-tool.rollout.jsonl")),
				[]ServedTake{{InboxID: "one", Digest: ItemDigest("NOTE-ONE please also check X")}}, 0, nil))
		}, at("2026-12-17T05:26:48.99Z"), at("2026-12-17T05:26:57.096Z"), at("2026-12-17T05:26:57.156Z")},
		CopilotName: {func() (time.Time, error) {
			return one(copilotNotesHeld(ctx, bytes.NewReader(copilotFixture(t, "steered.events.jsonl")),
				served("msg_inbox1"), nil))
		}, at("2026-12-19T22:12:39.006Z"), at("2026-12-19T22:12:43.114Z"), at("2026-12-19T22:12:43.132Z")},
		KimiName: {func() (time.Time, error) {
			return one(kimiNotesHeld(ctx, bytes.NewReader(kimiFixture(t, "2.7.2", "steered.wire.jsonl")),
				kimiServed(kimiSteeredInbox), nil))
		}, time.UnixMilli(1795325835271), time.UnixMilli(1795325840336), time.UnixMilli(1795325840350)},
		HermesName: {func() (time.Time, error) {
			return one(hermesNotesHeld(ctx, bytes.NewReader(hermesNoteRows(t, func(int64, map[string]any) {})),
				[]ServedTake{{InboxID: "n-1", Digest: ItemDigest(hermesSteeredNote)}}, 0, nil))
		}, time.UnixMicro(1795392105783230), time.UnixMicro(1795392116365741), time.UnixMicro(1795392116365742)},
		PiName: {func() (time.Time, error) {
			return one(piNotesHeld(ctx, bytes.NewReader(piFixture(t, "steered.session.jsonl")),
				[]ServedTake{{InboxID: "inbox-steer-1"}}, nil))
		}, at("2026-11-22T08:45:43.855Z"), at("2026-11-22T08:45:45.939Z"), at("2026-11-22T08:45:45.963Z")},
		MuseName: {func() (time.Time, error) {
			held, err := museHeld(ctx, bytes.NewReader(bytes.Join(museLines(t, "hooks.session.jsonl"), nil)),
				museHooksDigest, map[string]bool{museToken("1"): true}, nil)
			return held[museToken("1")], err
		}, time.UnixMicro(1795340353035821), time.UnixMicro(1795340358669056), time.UnixMicro(1795340358685082)},
	} {
		got, err := tc.read()
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		// TO THE MICROSECOND, which a time written in seconds keeps.
		if !got.Round(time.Microsecond).Equal(tc.seen) {
			t.Errorf("%s: the note was seen at %s, want %s", name, got, tc.seen)
		}
		if !tc.step.Before(tc.seen) || tc.reply.Before(tc.seen) { //fixedwait:stated a recording's own instants
			t.Errorf("%s: %s is not between the step's last call %s and the reply %s", name, tc.seen, tc.step, tc.reply)
		}
	}
}

// recordedQwenChat is a 0.28.4 chat file of testdata.
func recordedQwenChat(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "qwen", "0.28.4", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// A NOTE WHOSE REQUEST THE RECORD DOES NOT DATE IS HELD ALL THE SAME, AT NO TIME: a
// time guessed would count an answer of the step in flight.
//
// Mutation: fall back on the note's own line.
func TestANoteItsRecordDoesNotDateIsHeldAtNoTime(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	kimi := `{"type":"context.append_message","time":1795325840311,"message":{"role":"user","content":[],"id":"` +
		KimiNoteID("one") + `"}}` + "\n" + `{"type":"usage.record","time":1795325840352,"usageScope":"turn"}` + "\n"
	held, err := kimiNotesHeld(ctx, strings.NewReader(kimi), kimiServed("one"), nil)
	if err != nil || len(held) != 1 || !held[0].seen.IsZero() {
		t.Errorf("a Kimi note no step began after = %v (%v), want it held at no time", held, err)
	}
	// ITS BLOCK LANDED WITH THE REPLY UNDER WAY: no response opened after it.
	muse := museNoteRun("c1", museToken("1")) + "\n" + museEventLine(`{"kind":"model_completed"}`) + "\n"
	seen, err := museHeld(ctx, strings.NewReader(muse), museHooksDigest, map[string]bool{museToken("1"): true}, nil)
	if at, ok := seen[museToken("1")]; err != nil || !ok || !at.IsZero() {
		t.Errorf("a Muse take no response opened after = %v (%v), want it held at no time", seen, err)
	}
}

// A GROK TAKE COUNTS THE CALLS THE BRIDGE SURELY LOGGED SINCE IT, its record holding
// no time: one answered, whichever of the run's servers it went to, the seat's own
// beside `crewlet`; not one refused, which an opening that ended logs nowhere, one
// Grok Build failed itself, one of a server that is not the run's or its own tool,
// one with no answer yet, nor one of the reply before.
//
// Mutations: count every call, or a refused one, marked or in words alone, and one the bridge never logged
// moves the instant back into the step before; count `crewlet`'s alone, and an
// answer posted through a server of the seat's never counts; count the reply the
// take's hook followed.
func TestAGrokTakeCountsTheCallsTheBridgeSurelyLoggedSinceIt(t *testing.T) {
	t.Parallel()
	line := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw) + "\n"
	}
	text := func(s string) []any { return []any{map[string]any{"text": map[string]any{"text": s}}} }
	call := func(id, tool string) string {
		return line(map[string]any{"assistant": map[string]any{"content": []any{map[string]any{
			"toolCall": map[string]any{"toolCallId": id, "toolName": tool, "argsJson": "{}"}}}}})
	}
	result := func(id, says string) string {
		return line(map[string]any{"tool": map[string]any{"toolCallId": id, "content": text(says)}})
	}
	unmarked := func(id string) string {
		return result(id, "This run has ended; this call was not run. End your turn now.")
	}
	refused := func(id string) string {
		return line(map[string]any{"tool": map[string]any{"toolCallId": id, "isError": true,
			"content": text("no such channel")}})
	}
	token := claudeTakeToken(grokNotesTake)
	note := line(map[string]any{"user": map[string]any{"content": text("## A note from ada\n\nstop")},
		"hook": "PostToolUse", "take": token})
	before := call("c0", "crewlet_ab12cd__post") + result("c0", "posted") + note
	for name, tc := range map[string]struct {
		record string
		want   int
	}{
		"no call since": {before + line(map[string]any{"assistant": map[string]any{"content": text("done")}}), 0},
		"one answered":  {before + call("c1", "crewlet_ab12cd__post") + result("c1", "posted"), 1},
		"one refused, then made again": {before + call("c1", "crewlet_ab12cd__post") + refused("c1") +
			call("c2", "crewlet_ab12cd__post") + result("c2", "posted"), 1},
		"one refused with no mark, then one made": {before + call("c1", "crewlet_ab12cd__post") + unmarked("c1") +
			call("c2", "crewlet_ab12cd__post") + result("c2", "posted"), 1},
		"one of a server of the seat's own": {before + call("c1", "issue_tracker_ab12cd__comment") +
			result("c1", "commented"), 1},
		"one it failed itself, one answered": {before + call("c1", "crewlet_ab12cd__slow") +
			result("c1", "Error: MCP error -32001: Request timed out") + call("c2", "crewlet_ab12cd__post") +
			result("c2", "posted"), 1},
		"one unanswered": {before + call("c1", "crewlet_ab12cd__post"), 0},
		"its own tool, and other servers'": {before + call("c1", "Shell") + result("c1", "exit: 0") +
			call("c2", "github__issue") + result("c2", "ok") + call("c3", "crewlet_docs_1__read") + result("c3", "ok") +
			call("c4", "crewlet_ffffff__post") + result("c4", "ok"), 0},
	} {
		held, err := grokHeld(t.Context(), strings.NewReader(tc.record), "ab12cd", nil)
		if err != nil || !maps.Equal(held, map[string]int{token: tc.want}) {
			t.Errorf("%s: held %v (%v), want the take with %d calls since", name, held, err, tc.want)
		}
	}
	var receipts sandbox.TakeReceipts
	receipts.Saw("one", incarnation.Instant{Clock: nodeClock})
	if receipts.Seen != nil {
		t.Errorf("a take of no known time is dated %v", receipts.Seen)
	}
}

// A GROK SESSION'S CALLS ARE COUNTED UNDER ITS OWN NONCE as its record is read for a
// run: those of the servers this session was given, not of another session's, which
// took more here, so a count of the wrong session's differs.
//
// Mutations: read the record under no nonce, or another session's; drop the count
// from the receipts.
func TestAGrokReadCountsTheCallsOfItsOwnSessionsServers(t *testing.T) {
	t.Parallel()
	const session = "11111111-2222-4333-8444-00000000a003"
	token := claudeTakeToken(grokNotesTake)
	record := `{"user":{"content":[{"text":{"text":"## A note from ada"}}]},"hook":"PostToolUse","take":"` + token + `"}` + "\n"
	another := "crewlet_" + sessionNonce("another")
	for i, server := range []string{"crewlet_" + sessionNonce(session), another, another} {
		record += fmt.Sprintf(`{"assistant":{"content":[{"toolCall":{"toolCallId":"c%d","toolName":"%s__post"}}]}}`+"\n"+
			`{"tool":{"toolCallId":"c%d","content":[{"text":{"text":"posted"}}]}}`+"\n", i, server, i)
	}
	box := sandbox.NewFakeSandbox("b")
	box.Put(PathsFor(box).GrokRecord()+".read", record)
	got := NewGrok().ReadMainThread(t.Context(), box, sandbox.MainThreadAsk{Session: session,
		Takes: []sandbox.AskedTake{{Take: grokNotesTake}}}).Receipts
	if !slices.Equal(got.Held, []string{grokNotesTake}) || !maps.Equal(got.CallsSince, map[string]int{grokNotesTake: 1}) {
		t.Errorf("receipts %+v, want the take held with the one call its own session's server took", got)
	}
}

// clockBox is a box whose clock stands off from the node's, its date knowing no
// nanoseconds where coarse.
type clockBox struct {
	sandbox.Sandbox
	off    time.Duration
	coarse bool
	fails  error
	asked  *int
	// there and back are the asking's way there and its answer's back: neither may
	// make a note earlier.
	there, back func()
}

func (b clockBox) Exec(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
	*b.asked++
	if cmd != boxNow {
		return sandbox.ExecResult{ExitCode: 127, Stderr: "no such command"}, nil
	}
	if b.there != nil {
		b.there()
	}
	at := time.Now().Add(b.off)
	if b.back != nil {
		b.back()
	}
	if b.coarse {
		return sandbox.ExecResult{Stdout: fmt.Sprintf("%d N\n", at.Unix())}, b.fails
	}
	return sandbox.ExecResult{Stdout: fmt.Sprintf("%d %09d\n", at.Unix(), at.Nanosecond())}, b.fails
}

// nodeClock is the incarnation the cases' node names its clock by.
const nodeClock = "node-a:boot-1"

// datedRecord is a harness whose session record holds one note, seen at seen on its
// box's clock.
type datedRecord struct{ seen time.Time }

func (r datedRecord) notesHeld(context.Context, sandbox.Sandbox, Session, []ServedTake, *summaryRead) ([]heldNote, error) {
	return []heldNote{{inbox: "one", seen: r.seen}}, nil
}

func (datedRecord) recordSummary(sandbox.MainThreadAsk) bool { return false }

// A NOTE IS SEEN WHEN IT WAS ON THE NODE'S CLOCK, WHEREVER ITS BOX'S STANDS: a record's
// times are its box's, and one hours behind or ahead must neither place a note in the
// step before the request that carried it, where that step's answer would count and
// the message be lost, nor past the answer to it. Off by the wait for the box's own
// answer at most, and LATER ALONE; a second more where its date knows whole seconds.
//
// Mutations: name no clock on it; hand the record's time on as it stands; read the node's clock before the
// box's answer; ask a box for its clock where no note is dated.
func TestANoteIsSeenOnTheNodesClockWhereverItsBoxsStands(t *testing.T) {
	t.Parallel()
	const answer = 200 * time.Millisecond
	for name, tc := range map[string]struct {
		off    time.Duration
		coarse bool
		most   time.Duration
	}{
		"one clock":                {0, false, answer},
		"a box three hours behind": {-3 * time.Hour, false, answer},
		"a box ten seconds behind": {-10 * time.Second, false, answer},
		"a box ahead":              {time.Hour, false, answer},
		"a box of whole seconds":   {-10 * time.Second, true, answer + time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				time.Sleep(700 * time.Millisecond) // into a second, which whole seconds cut
				seen := time.Now()
				asked := 0
				box := clockBox{off: tc.off, coarse: tc.coarse, asked: &asked,
					there: func() { time.Sleep(answer) }, back: func() { time.Sleep(answer) }}
				time.Sleep(4 * time.Second)
				got, _ := recordReceipts(t.Context(), datedRecord{seen.Add(tc.off)}, box,
					sandbox.MainThreadAsk{Clock: nodeClock, Takes: []sandbox.AskedTake{{Take: "one"}}}, nil)
				at, dated := got.Seen["one"]
				if late := at.At.Sub(seen); !dated || late < 0 || late > tc.most || at.Clock != nodeClock {
					t.Errorf("a note seen at %s is dated %s, want it no earlier and at most %s later", seen, at, tc.most)
				}
				if _, _ = recordReceipts(t.Context(), datedRecord{}, box,
					sandbox.MainThreadAsk{Clock: nodeClock, Takes: []sandbox.AskedTake{{Take: "one"}}}, nil); asked != 1 {
					t.Errorf("the box was asked its clock %d times, want once, for the note its record dates", asked)
				}
			})
		})
	}
}

// A BOX WHOSE CLOCK CANNOT BE READ DATES NO NOTE, and its record still holds it: read
// all the same, with nothing of its round counted as its answer.
//
// Mutation: fall back on the record's own time.
func TestABoxWithNoReadableClockHoldsANoteAtNoTime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		asked := 0
		box := clockBox{fails: errors.New("the box is gone"), asked: &asked}
		got, _ := recordReceipts(t.Context(), datedRecord{time.Now()}, box,
			sandbox.MainThreadAsk{Clock: nodeClock, Takes: []sandbox.AskedTake{{Take: "one"}}}, nil)
		if !slices.Equal(got.Held, []string{"one"}) || got.Seen != nil || asked != 1 {
			t.Errorf("receipts %+v after %d reads of the clock, want the note held at no time", got, asked)
		}
	})
	for printed, want := range map[string]time.Time{"1795325840 336000000\n": time.UnixMilli(1795325840336),
		"1795325840 N\n": time.Unix(1795325840, 0), "1795325840 %N\n": time.Unix(1795325840, 0),
		"1795325840\n": time.Unix(1795325840, 0), "1795325840 33\n": time.Unix(1795325840, 0)} {
		if at, err := boxInstant(printed); err != nil || !at.Equal(want) {
			t.Errorf("a clock printing %q reads %s (%v), want %s", printed, at, err, want)
		}
	}
	for _, printed := range []string{"", "date: not found", "%s %N"} {
		if at, err := boxInstant(printed); err == nil {
			t.Errorf("a clock printing %q reads %s, want an error", printed, at)
		}
	}
}

// A MUSE NOTE IS SEEN ON THE NODE'S CLOCK TOO, its record read by a reader of its own.
//
// Mutation: hand its record's time on as it stands.
func TestAMuseNoteIsSeenOnTheNodesClock(t *testing.T) {
	t.Parallel()
	const session, take = "0b5e0000-0000-4000-8000-0000000000f7", "00000000-0000-4000-8000-000000000001"
	box := sandbox.NewFakeSandbox("b")
	p := PathsFor(box)
	path := p.MuseSessions() + "/2026/11/22/" + session + "/session.jsonl"
	box.Put(path, string(museFixture(t, "hooks.session.jsonl")))
	box.Put(p.MuseNotesInstall(), museInstallAnswer(museHooksDigest))
	// FIVE SECONDS after the recorded request, by the box.
	clock := time.UnixMicro(1795340358669056).Add(5 * time.Second)
	box.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
		if cmd == boxNow {
			return sandbox.ExecResult{Stdout: fmt.Sprintf("%d %09d\n", clock.Unix(), clock.Nanosecond())}, nil
		}
		return sandbox.ExecResult{Stdout: path + "\n"}, nil
	}
	synctest.Test(t, func(t *testing.T) {
		got := (Muse{}).readMainThread(t.Context(), box, p, sandbox.MainThreadAsk{Session: session, Clock: nodeClock,
			Takes: []sandbox.AskedTake{{Take: take}}}).Receipts
		if want := time.Now().Add(-5 * time.Second); !got.Seen[take].At.Equal(want) || got.Seen[take].Clock != nodeClock {
			t.Errorf("the note was seen at %s, want %s", got.Seen[take], want)
		}
	})
}
