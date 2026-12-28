package executor

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// codexMetered is codexMeter's reading of rollout packed as a Codex archive,
// written by release.
func codexMetered(t *testing.T, rollout []byte, release string) meterReading {
	t.Helper()
	read, err := Codex{}.meter(context.Background(), bytes.NewReader(codexArchive(t, rollout)), codexThread,
		release, new(passBudget))
	if err != nil {
		t.Fatalf("meter the archive: %v", err)
	}
	return read
}

// CODEX COUNTS A SESSION WHOSE TURNS ENDED AT ITS NEWEST LAST TOTAL, as it does
// before a turn, which a carried session's next request opens: the newest
// token_count's last_token_usage.total_tokens (after a compaction, Codex's
// own estimate of the replaced history), never the cumulative total
// (CODEX-MEASURE §16.4), and nothing beside it where that figure holds every
// item: the model's reply is the last, or none since the compaction is its own.
// The meter's figure is the newest request's input, and the next request is
// estimated at the count.
//
// Mutation: anchor on total_token_usage or the first token_count, take the
// compaction request's 60000 for the history after it, or add the note written
// after a compaction that kept nothing of the model's, and a figure goes wrong.
func TestCodexCountsASessionWhoseTurnsEndedAtItsNewestLastTotal(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		fixture       string
		count, figure int64
		restart       string
	}{
		{"rollout.jsonl", 1290, 1234, ""},
		{"compaction-note-before.jsonl", 6070, 60000, "ordinal-25"},
		{"compaction-note-after.jsonl", 6053, 60000, "ordinal-18"},
	} {
		raw := codexRolloutFixture(t)
		if c.fixture != "rollout.jsonl" {
			raw = codexFixture(t, c.fixture)
		}
		read := codexMetered(t, raw, "0.171.0")
		n, ok := read.count.Bound()
		restart, known := read.count.Restarted()
		if !ok || n != c.count || read.tokens != c.figure || read.next.Tokens != c.count || !known ||
			restart != c.restart {
			t.Errorf("%s: count %d (%v) at %q (%v), figure %d, next %d; want %d at %q, figure %d",
				c.fixture, n, ok, restart, known, read.tokens, read.next.Tokens, c.count, c.restart, c.figure)
		}
	}
}

// codexCounted is a rollout's line of kind holding payload.
func codexCounted(kind, payload string) string {
	return `{"timestamp":"2026-12-22T01:00:00.000Z","ordinal":90,"type":"` + kind + `","payload":` + payload + "}\n"
}

// codexStated is a token_count's line stating total, keys the rest of its info.
func codexStated(total int, keys string) string {
	return codexCounted("event_msg", fmt.Sprintf(`{"type":"token_count","info":{"last_token_usage":{"total_tokens":%d}%s}}`,
		total, keys))
}

// CODEX'S COUNT IS NEVER BELOW WHAT ITS FIGURE LEAVES OUT: before a turn it adds
// its own estimate of the items after the newest one its model wrote (a turn
// that failed left its brief, a call its answer) and, where its figure does not
// say it holds them, of the reasoning of the turns before the last. So the count
// holds each at no less, each item at its bytes over four, from its newest
// compaction on, whose kept items are the session's first; and nothing its
// figure holds is counted twice.
//
// Mutation: leave out the tail, a kept item after the summary, another agent's
// message or the older reasoning; count the last turn's reasoning, one the
// figure holds or one a compaction dropped; or miss a kind the model writes, and
// its row goes red.
func TestACodexCountHoldsWhatItsFigureLeavesOut(t *testing.T) {
	t.Parallel()
	message := func(role, text string) string {
		return `{"type":"message","role":"` + role + `","content":[{"type":"input_text","text":"` + text + `"}]}`
	}
	tokens := func(item string) int64 { return int64(len(item)+3) / 4 }
	brief, agent := message("user", strings.Repeat("b", 4001)), `{"type":"agent_message","author":"/root/a",`+
		`"recipient":"/root","content":[{"type":"input_text","text":"`+strings.Repeat("m", 2002)+`"}]}`
	call := `{"type":"function_call","name":"exec_command","arguments":"` + strings.Repeat("c", 500) + `","call_id":"c1"}`
	answer := `{"type":"function_call_output","call_id":"c1","output":"` + strings.Repeat("o", 803) + `"}`
	parts := `{"type":"function_call_output","call_id":"c1","output":[{"type":"input_text","text":"` +
		strings.Repeat("p", 905) + `"},{"type":"encrypted_content","encrypted_content":"` + strings.Repeat("e", 90) + `"}]}`
	reasoning := func(n int) string {
		return `{"type":"reasoning","summary":[],"encrypted_content":"` + strings.Repeat("r", n) + `"}`
	}
	// 4000 characters of base64 hold 3000 bytes, 2350 without the envelope.
	const thought = 588
	item := func(items ...string) string {
		var b strings.Builder
		for _, i := range items {
			b.WriteString(codexCounted("response_item", i))
		}
		return b.String()
	}
	reply, summary := message("assistant", "done"), `{"type":"compaction","encrypted_content":"`+strings.Repeat("s", 400)+`"}`
	compacted := func(kept ...string) string {
		return codexCounted("compacted", `{"message":"","window_id":"w1","replacement_history":[`+
			strings.Join(kept, ",")+`]}`)
	}
	const unsaid, held, left = "", `,"last_usage_includes_reasoning":true`, `,"last_usage_includes_reasoning":false`
	for _, c := range []struct {
		name, lines string
		want        int64
	}{
		{"a turn that failed", item(brief), 1290 + tokens(brief)},
		{"two that did", item(brief, answer), 1290 + tokens(brief) + tokens(answer)},
		{"one the provider refused with a figure of its own", item(brief) + codexStated(2000, left), 2000 + tokens(brief)},
		{"one that its model answered", item(brief, reply), 1290},
		{"a call's answer", item(call, answer), 1290 + tokens(answer)},
		{"a call's answer in parts", item(call, parts), 1290 + tokens(parts)},
		{"another agent's message", codexCounted("inter_agent_communication", agent), 1290 + tokens(agent)},

		{"reasoning of the turn before the last", item(reasoning(4000), reply) + codexStated(5000, left) +
			item(message("user", "go on"), reply) + codexStated(6000, left), 6000 + thought},
		{"reasoning a figure says nothing of", item(reasoning(4000), reply, message("user", "go on"), reply) +
			codexStated(6000, unsaid), 6000 + thought},
		{"reasoning a figure holds", item(reasoning(4000), reply, message("user", "go on"), reply) +
			codexStated(6000, held), 6000},
		{"reasoning of the last turn", item(message("user", "go on"), reasoning(4000), reply) +
			codexStated(6000, left), 6000},
		{"reasoning before a turn that failed", item(reasoning(4000), reply) + codexStated(5000, left) + item(brief),
			5000 + thought + tokens(brief)},
		{"reasoning before another agent's message", item(reasoning(4000), reply) + codexStated(5000, left) +
			codexCounted("inter_agent_communication", agent), 5000 + thought + tokens(agent)},
		{"reasoning no longer than its envelope", item(reasoning(864), reply, message("user", "go on"), reply) +
			codexStated(6000, left), 6000},
		{"reasoning with nothing encrypted", item(`{"type":"reasoning","summary":[{"type":"summary_text","text":"`+
			strings.Repeat("t", 4000)+`"}],"encrypted_content":null}`, reply, message("user", "go on"), reply) +
			codexStated(6000, left), 6000},

		{"items a compaction kept before its summary", compacted(brief, summary) + codexStated(3000, held), 3000},
		{"one it kept after", compacted(brief, summary, agent) + codexStated(3000, held), 3000 + tokens(agent)},
		{"a turn that failed after it", compacted(brief, summary) + codexStated(3000, held) + item(brief),
			3000 + tokens(brief)},
		{"one after a summary a person's message carries", compacted(brief, message("user", "the summary")) +
			codexStated(3000, held) + item(brief), 3000},
		{"reasoning a compaction dropped", item(reasoning(4000), reply) + compacted(brief, summary) +
			codexStated(3000, held) + item(reply) + codexStated(4000, left) + item(message("user", "go on")),
			4000 + tokens(message("user", "go on"))},
	} {
		read := codexMetered(t, append(codexRolloutFixture(t), c.lines...), codexCarryRelease)
		if n, ok := read.count.Bound(); !ok || n != c.want || read.next.Tokens != c.want {
			t.Errorf("%s: the count reads %+v, the next request %d; want %d", c.name, read.count, read.next.Tokens, c.want)
		}
	}
	for _, kind := range []string{"reasoning", "function_call", "custom_tool_call", "local_shell_call",
		"tool_search_call", "web_search_call", "image_generation_call", "compaction", "compaction_summary",
		"context_compaction"} {
		read := codexMetered(t, append(codexRolloutFixture(t), item(brief, `{"type":"`+kind+`"}`)...), codexCarryRelease)
		if n, ok := read.count.Bound(); !ok || n != 1290 {
			t.Errorf("a turn that failed after its model's %s: the count reads %+v, want 1290", kind, read.count)
		}
	}
}

// A CODEX COUNT SAYS IT IS NO BOUND WHERE ITS TAIL HOLDS AN IMAGE OR AUDIO,
// which Codex counts by pixels or length, a small one above its bytes; one the
// model has answered since is in its figure.
//
// Mutation: read a kind, or one of the two lists a medium is in, as text, or
// keep the mark past the model's reply, and a row goes red.
func TestACodexCountIsNoBoundWhereItsTailHoldsAMedium(t *testing.T) {
	t.Parallel()
	const pixel = `"data:image/png;base64,iVBORw0KGgo="`
	output := func(part string) string {
		return `{"type":"function_call_output","call_id":"c1","output":[{"type":"input_text","text":"seen"},` + part + `]}`
	}
	image, file := `{"type":"input_image","image_url":`+pixel+`}`, `{"type":"input_image","file_id":"file-1"}`
	person := `{"type":"message","role":"user","content":[` + image + `]}`
	reply := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}`
	summary := `{"type":"compaction","encrypted_content":"s"}`
	kept := func(items string) string {
		return codexCounted("compacted", `{"window_id":"w1","replacement_history":[`+items+`]}`) + codexStated(3000, "")
	}
	for _, c := range []struct {
		name, lines string
		mark        sandbox.CountMark
	}{
		{"an image a tool answered with", codexCounted("response_item", output(image)), sandbox.CountMedia},
		{"one it names by its file", codexCounted("response_item", output(file)), sandbox.CountMedia},
		{"audio", codexCounted("response_item", output(`{"type":"input_audio","audio_url":"data:audio/wav;base64,UklG"}`)),
			sandbox.CountMedia},
		{"a person's image", codexCounted("response_item", person), sandbox.CountMedia},
		{"one a compaction kept after its summary", kept(summary + "," + person), sandbox.CountMedia},
		{"one it kept before", kept(person + "," + summary), ""},
		{"one the model answered", codexCounted("response_item", person) + codexCounted("response_item", reply), ""},
		{"words that name one", codexCounted("response_item", output(`{"type":"input_text","text":"input_image"}`)), ""},
	} {
		read := codexMetered(t, append(codexRolloutFixture(t), c.lines...), codexCarryRelease)
		if read.count == nil || read.count.Mark != c.mark || (read.next.Tokens == 0) != (c.mark != "") {
			t.Errorf("%s: the count reads %+v, next %d; want marked %q", c.name, read.count, read.next.Tokens, c.mark)
		}
	}
}

// A CODEX COUNT IS ANCHORED ON THE HASH OF THE MODEL ITS NEWEST TURN RAN ON,
// the word by which Codex takes a session's history for one another model may
// carry on ([codexPointOf]): the newest turn's, none where that turn's model
// has none, whatever an earlier one ran on, never one a compaction's own line
// holds, and none a record may not carry. The box's read names it as the
// archive's does.
//
// Mutation: keep the first turn's, or an earlier one's past a turn with none,
// read any line's, take one past its bound, or leave it out of the box's
// reading, and a case goes red.
func TestACodexCountIsAnchoredOnItsNewestTurnsHash(t *testing.T) {
	t.Parallel()
	turn := func(hash string) string {
		return `{"timestamp":"2026-12-21T21:05:16.120Z","ordinal":90,"type":"turn_context","payload":{"model":"gpt-6-sol"` +
			hash + `,"effort":"low"}}` + "\n"
	}
	named := func(hash string) string { return turn(`,"comp_hash":"` + hash + `"`) }
	held := strings.Repeat("h", sandbox.MaxCountAnchorBytes)
	for name, c := range map[string]struct{ lines, want string }{
		"one turn":                              {named("3000"), "3000"},
		"a later turn on another":               {named("3000") + named("2911"), "2911"},
		"a later turn on a model without one":   {named("3000") + turn(""), ""},
		"a later turn that names none":          {named("3000") + turn(`,"comp_hash":null`), ""},
		"one at its bound":                      {named(held), held},
		"one past its bound":                    {named("3000") + named(held+"h"), ""},
		"one a record would escape":             {named("3000") + named("<3000>"), ""},
		"a compaction that holds its own after": {named("3000") + `{"type":"compacted","payload":{"window_id":"w","comp_hash":"2911"}}` + "\n", "3000"},
		"another line that names one":           {named("3000") + `{"type":"world_state","payload":{"comp_hash":"2911"}}` + "\n", "3000"},
	} {
		archive := codexArchive(t, append(codexRolloutFixture(t), c.lines...))
		read, err := codexMeter(t.Context(), bytes.NewReader(archive), "0.171.0", nil)
		if err != nil || read.anchor != c.want {
			t.Errorf("%s: the archive's count is anchored on %q (%v), want %q", name, read.anchor, err, c.want)
		}
		box := sandbox.NewFakeSandbox("box-codex")
		box.Put(PathsFor(box).SessionCapture(), string(archive))
		got := New(Codex{}).ReadMainThread(t.Context(), box, sandbox.MainThreadAsk{Session: codexThread,
			Release: "0.171.0", Count: true})
		if got.Anchor != c.want {
			t.Errorf("%s: the box's count is anchored on %q, want %q", name, got.Anchor, c.want)
		}
	}
}

// A CODEX COUNT IS MARKED WHERE THE ROLLOUT CANNOT STATE IT: a compaction
// after the newest figure (its history's figure not yet written), a session
// with no figure at all (the system prompt and tools are in no rollout), a
// release whose rule was not read, and an archive holding no one rollout;
// a marked count estimates no next request.
//
// Mutation: count across a compaction, count an unanchored session from its
// bytes alone, or read another release by this one's rule, and a row below
// reads a bound.
func TestACodexCountIsMarkedWhereTheRolloutCannotStateIt(t *testing.T) {
	t.Parallel()
	lines := strings.SplitAfter(string(codexFixture(t, "compaction-note-before.jsonl")), "\n")
	upToCompacted := ""
	for _, l := range lines {
		upToCompacted += l
		if strings.Contains(l, `"type":"compacted"`) {
			break
		}
	}
	for _, c := range []struct {
		name, rollout, release string
		mark                   sandbox.CountMark
	}{
		{"compacted after the figure", upToCompacted, "0.171.0", sandbox.CountCompacted},
		{"no figure", strings.Join(lines[:8], ""), "0.171.0", sandbox.CountUnanchored},
		{"a release below the floor", string(codexRolloutFixture(t)), "0.170.0", sandbox.CountRelease},
		{"a newer one's, with no figure", strings.Join(lines[:8], ""), "0.999.0", sandbox.CountUnanchored},
	} {
		read := codexMetered(t, []byte(c.rollout), c.release)
		if read.count == nil || read.count.Mark != c.mark || read.next.Tokens != 0 {
			t.Errorf("%s: the count reads %+v, next %d; want marked %s", c.name, read.count, read.next.Tokens, c.mark)
		}
	}
	// Said of the release alone: there is no box to read here.
	unread := Codex{}.readMainThread(t.Context(), nil, Paths{}, sandbox.MainThreadAsk{Release: "0.170.0", Count: true})
	if unread.Count == nil || unread.Count.Mark != sandbox.CountRelease {
		t.Errorf("the main thread of a release below the floor counts %+v, want marked %s", unread.Count, sandbox.CountRelease)
	}
	read, err := codexMeter(context.Background(), strings.NewReader("not gzip"), "0.171.0", nil)
	if err == nil || read.count == nil || read.count.Mark != sandbox.CountUnread || read.count.Restart != nil {
		t.Errorf("an archive that is no gzip reads %+v (%v), want unread", read.count, err)
	}
	var none bytes.Buffer
	zw := gzip.NewWriter(&none)
	if err := tar.NewWriter(zw).Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := codexMeter(context.Background(), &none, "0.171.0", nil); !errors.Is(err, errCodexArchive) {
		t.Errorf("an archive with no rollout reads with %v, want errCodexArchive", err)
	}
}
