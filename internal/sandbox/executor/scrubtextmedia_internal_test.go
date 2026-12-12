package executor

import (
	"bytes"
	"io"
	"math"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// invalidUnits are units no JSON reader reads holding a payload, each as the
// archive a box packs: a Python harness's NaN, a missing comma, a value with
// more after it, a line torn after the payload's string, a data URI's
// payload, and a `.json` file holding a NaN.
func invalidUnits(t *testing.T, payload string) map[string][]byte {
	t.Helper()
	data := `"source":{"type":"base64","media_type":"image/png","data":"` + payload + `"}`
	return map[string][]byte{
		"a NaN":                       claudeArchive(t, `{"type":"user","cost":NaN,`+data+`}`),
		"a missing comma":             claudeArchive(t, `{"type":"user" `+data+`}`),
		"a value with more after it":  claudeArchive(t, claudeRead(payload, false)+" and more"),
		"a line torn after its value": claudeArchive(t, `{"type":"user",`+data+`,"more":"ab`),
		"a data URI beside a NaN": claudeArchive(t, `{"type":"user","cost":NaN,"url":"data:image/png;base64,`+
			payload+`"}`),
		"a .json file with a NaN": tarOf(t, map[string]string{
			"sessions/s.json": `{"id":"s","cost":NaN,"messages":[{` + data + `}]}`}),
	}
}

// A UNIT KEPT AS TEXT KEEPS ITS PAYLOADS APART: a line, or a `.json` file,
// that no JSON reader reads (a NaN, a missing comma, a value with more after
// it, a line torn after the payload's string) still has its payload lexed as
// a complete string token, kept in a gzip member of its own, and the session
// opened from the spliced body reads back byte for byte as the archive the
// take digested, which reads as a take keeping no media apart keeps it.
//
// Mutation: scrub a unit kept as text alone as any text ([scrubber.alone] as
// [scrubber.text]), place its payload a byte off, or measure it as it came
// rather than as written, and a case goes red.
func TestAUnitKeptAsTextKeepsItsPayloadsApart(t *testing.T) {
	t.Parallel()
	payload := mediaPayload(60, mediaMinBytes+8)
	for name, archive := range invalidUnits(t, payload) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			whole, body := mediaTake(t, archiveTar, archive, newScrubber(nil), executorkeep.SessionMaxBytes)
			if body[0] != sandbox.BodySpliced {
				t.Fatal("the payload of a unit kept as text is not kept apart")
			}
			members := gzipMembers(t, whole)
			if len(members) != 3 || mediaPlain(t, members[1]) != payload {
				t.Fatalf("the archive is %d members, want the text's, the payload's alone and the text's after",
					len(members))
			}
			if got, want := mediaPlain(t, whole), mediaPlain(t, inlineTake(t, archiveTar, archive,
				newScrubber(nil))); got != want {
				t.Errorf("the archive kept with its media apart reads %d bytes, and kept whole %d", len(got),
					len(want))
			}
			opened, _, _ := keptApart(t, body)
			if !bytes.Equal(opened, whole) {
				t.Errorf("the session opened is %d bytes, not the %d of the archive the take digested",
					len(opened), len(whole))
			}
		})
	}
}

// A PAYLOAD OF A UNIT KEPT AS TEXT IS KEPT FROM THE SHAPE RULES WHOLE: one
// spelling by chance what a rule reads, every rule base64 can spell, is kept
// apart as it came, as a string value's payload is
// (TestAPayloadIsKeptFromTheShapeRulesWhole): every marker the shape pass
// decided within it is left out of its text, which the open reads back.
//
// Mutation: write a marker decided within a payload's run, and its member is
// no longer the payload as it was read.
func TestAPayloadOfAUnitKeptAsTextIsKeptFromTheShapeRulesWhole(t *testing.T) {
	t.Parallel()
	seed := byte(70)
	for name, tc := range payloadShapes {
		seed++
		payload := shapedPayload(seed, mediaMinBytes+8, tc.url, tc.shape)
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if redact.Secrets(payload) == payload {
				t.Fatalf("the premise: the shape rules leave %q alone in a payload read alone", tc.shape)
			}
			archive := invalidUnits(t, payload)["a NaN"]
			whole, body := mediaTake(t, archiveTar, archive, newScrubber(nil), executorkeep.SessionMaxBytes)
			if members := gzipMembers(t, whole); body[0] != sandbox.BodySpliced || len(members) != 3 ||
				mediaPlain(t, members[1]) != payload {
				t.Fatal("the payload is not kept apart as it was read")
			}
			opened, _, _ := keptApart(t, body)
			if plain := mediaPlain(t, opened); !strings.Contains(plain, payload) ||
				strings.Contains(plain, redact.Marker) {
				t.Error("the session opened does not hold the payload as it was read")
			}
		})
	}
}

// A MARKER DECIDED BEFORE A RUN REDACTS IT WHOLE: a password's key before a
// payload names it a password's value, and a value the engine put in the box
// taken out across its opening quote takes its text with it; each is kept as
// a take keeping no media apart keeps it, or as the value's marker alone,
// and neither is kept apart: what the take keeps matches what redaction alone
// would.
//
// Mutation: undo a marker whose match began before the run, or keep a run
// whose opening quote a value straddles, and the payload is kept.
func TestAMarkerDecidedBeforeARunRedactsItWhole(t *testing.T) {
	t.Parallel()
	payload := mediaPayload(80, mediaMinBytes+8)
	password := claudeArchive(t, `{"type":"user","cost":NaN,"password":"`+payload+`"}`)
	whole, body := mediaTake(t, archiveTar, password, newScrubber(nil), executorkeep.SessionMaxBytes)
	if body[0] != sandbox.BodyWhole || strings.Contains(mediaPlain(t, whole), payload[:64]) ||
		mediaPlain(t, whole) != mediaPlain(t, inlineTake(t, archiveTar, password, newScrubber(nil))) {
		t.Error("a password's value is kept apart, or otherwise than a take keeping no media apart keeps it")
	}
	value := `":"` + payload[:16]
	line := `{"type":"user","cost":NaN,"data":"` + payload + `"}`
	archive := claudeArchive(t, line)
	whole, body = mediaTake(t, archiveTar, archive, newScrubber([]string{value}), executorkeep.SessionMaxBytes)
	want := `{"type":"user","cost":NaN,"data` + scrubMarker + `"}`
	if plain := mediaPlain(t, whole); body[0] != sandbox.BodyWhole || !strings.Contains(plain, want+"\n") ||
		strings.Contains(plain, payload[16:80]) {
		t.Errorf("a run whose opening quote a value straddles is not its marker alone: %.200q", plain)
	}
}

// A RUN PAST ITS MEBIBYTE ENDS AS THE VALUE PASS WROTE IT (the residual,
// stated once in ADR-0073's amendment): after a run passes 1 MiB, a match
// crossing its end, or a torn tail, leaves the run as the value pass wrote it.
// A shape the run spells stays, its part in the run kept and its marker
// written after it; a value the engine put in the box is still taken out; and
// everything past the run is shaped. Pinned to the byte, so a take that keeps
// more, or redacts the run, goes red.
//
// Mutation: undo a marker crossing the run's end whole (write the run's text
// to the marker's end), shape a torn run, or leave the value in it, and a case
// goes red.
func TestARunPastItsMebibyteEndsAsTheValuePassWroteIt(t *testing.T) {
	t.Parallel()
	const planted = "PlantedTokenValue0123456789abcde"
	run := shapedPayload(90, mediaMinBytes+8, false, awsKeyID("AKIA"))
	if !strings.ContainsAny(run, "+/") || redact.Secrets(run) == run {
		t.Fatal("the premise: the run is standard base64 spelling an AWS key id")
	}
	valued := run[:len(run)/4] + planted + run[len(run)/4:]
	kept := run[:len(run)/4] + scrubMarker + run[len(run)/4:]
	key := "s" + "k-" + strings.Repeat("Ab3d", 6)
	token := "gh" + "p_" + strings.Repeat("Ab3", 13)
	after := " and " + token + `"}`
	head := `{"type":"user","cost":NaN,"data":"`
	for name, tc := range map[string]struct{ line, want string }{
		"a match crossing its break": {
			line: head + valued + key + after,
			want: head + kept + "sk" + redact.Secrets(key+after),
		},
		"a torn tail": {
			line: head + valued,
			want: head + kept,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			archive := claudeArchive(t, tc.line)
			whole, body := mediaTake(t, archiveTar, archive, newScrubber([]string{planted}),
				executorkeep.SessionMaxBytes)
			if body[0] != sandbox.BodyWhole {
				t.Error("a run that is no payload is kept apart")
			}
			if plain := mediaPlain(t, whole); !strings.Contains(plain, "\n"+tc.want+"\n") {
				t.Errorf("the run is not kept as the value pass wrote it, then shaped: %.120q",
					plain[max(0, strings.Index(plain, "\n"+head)+len(head)+len(kept)-40):])
			}
		})
	}
}

// A SHAPE MARKER AT A RUN'S START IS KEPT AS MEDIA IN CLEAR: a well-formed
// run of a mebibyte spelling at its start what a token's rule reads (an `sk-`
// key's) is kept apart as it came, where the plain path redacts it: in either
// way under a key no rule names, and in a unit kept as text under an AWS
// secret's key too, whose rule takes no value at the `-`; the JSON way
// redacts the value under that key as a credential's. ADR-0073's residual
// names the case; this holds it as it stands, so a change is decided, not
// drifted into.
//
// Mutation: apply the shape rules within a payload, and a run is not kept.
func TestAShapeMarkerAtARunsStartIsKeptAsMediaInClear(t *testing.T) {
	t.Parallel()
	url := strings.NewReplacer("+", "-", "/", "_").Replace(mediaPayload(90, mediaMinBytes+8))
	run := "s" + "k-" + url[3:]
	for _, tc := range []struct {
		name, key, nan string
		kept           bool
	}{
		{"the JSON way, a key no rule names", "d", "", true},
		{"the text way, a key no rule names", "d", `"cost":NaN,`, true},
		{"the JSON way, an AWS secret's key", "SecretAccessKey", "", false},
		{"the text way, an AWS secret's key", "SecretAccessKey", `"cost":NaN,`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			unit := `"` + tc.key + `":"` + run + `"`
			if !strings.Contains(redact.Secrets(unit), redact.Marker) {
				t.Fatal("the premise: the plain path redacts the run")
			}
			line := `{"type":"user",` + tc.nan + unit + `}`
			whole, _ := mediaTake(t, archiveTar, claudeArchive(t, line), newScrubber(nil), executorkeep.SessionMaxBytes)
			members := gzipMembers(t, whole)
			switch kept := len(members) == 3 && mediaPlain(t, members[1]) == run; {
			case kept != tc.kept:
				t.Errorf("the run kept apart as it came is %v, want %v (%d members)", kept, tc.kept, len(members))
			case !kept && (len(members) != 1 || strings.Contains(mediaPlain(t, members[0]), run[:64])):
				t.Errorf("the run under the key is not redacted whole (%d members)", len(members))
			}
		})
	}
}

// A TOKEN'S HOLD REFUSES A PIECE THAT WOULD CARRY IT PAST ITS FIGURE, never
// holding it: [textTokenHeldBytes] is what the room counts, so a caller
// handing more fails the scrub rather than outgrowing it. The lexer itself
// never hands such a piece ([mediaTextScrub.feed]).
//
// Mutation: drop the refusal, and the piece is held past the figure.
func TestATokensHoldRefusesAPiecePastItsFigure(t *testing.T) {
	t.Parallel()
	m := newScrubber(nil).finding(&mediaPlan{on: true, allowance: math.MaxInt64}).mediaText(io.Discard)
	m.holding = true
	if err := m.feed(bytes.Repeat([]byte("A"), textTokenHeldBytes-1)); err != nil {
		t.Fatalf("the premise: a piece one byte short of the figure was refused: %v", err)
	}
	if err := m.feed([]byte("AB")); err == nil {
		t.Errorf("a piece of 2 bytes beside %d held was taken, past the %d a token may hold",
			textTokenHeldBytes-1, textTokenHeldBytes)
	}
	if len(m.held) != textTokenHeldBytes-1 || cap(m.held) > textTokenHeldBytes {
		t.Errorf("the refused piece left %d bytes held in %d of room, want %d within %d", len(m.held),
			cap(m.held), textTokenHeldBytes-1, textTokenHeldBytes)
	}
	if err := m.feed([]byte("A")); err != nil {
		t.Errorf("a piece that fills the hold to its figure exactly was refused: %v", err)
	}
}
