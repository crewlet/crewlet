package executor

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// agyPiece is one `agent_response` line of the step at index.
func agyPiece(index int, state, text string) string {
	usage := ""
	if state == agyDone {
		usage = `,"usage":{"input_tokens":10,"output_tokens":2}`
	}
	return `{"event":"step_update","step_update":{"conversation_id":"c1","step_index":` + strconv.Itoa(index) +
		`,"state":"` + state + `","step_type":"agent_response","text_delta":` + strconv.Quote(text) + usage + `}}`
}

// AN ANTIGRAVITY ANSWER IS EVERY PIECE OF ITS STEP, whatever the model's pace:
// each release's recorded run spoke, ran a command and answered, each response
// sent in six chunks over a second. The answer is the last response's words
// alone, which the stream's `result` runs together with the first's, and the
// transcript has each response once, whole.
//
// Mutations, each red: read a step's last piece alone; take the answer from the
// `result` line; tell each piece as a response.
func TestAnAntigravityAnswerIsEveryPieceOfItsStep(t *testing.T) {
	t.Parallel()
	const said = "piece 00 of the answer. piece 01 of the answer. piece 02 of the answer. " +
		"piece 03 of the answer. piece 04 of the answer. piece 05 of the answer."
	for _, release := range []string{"1.5.30", "1.6.2"} {
		t.Run(release, func(t *testing.T) {
			t.Parallel()
			raw, err := os.ReadFile(filepath.Join("testdata", "agy", release, "pieces.stream.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			res := AntigravityCLI{}.Parse(raw)
			if !res.Success || res.Text != said || res.Turns != 2 || res.InputTokens != 1800 {
				t.Errorf("success %v, answer %q, turns %d, %d input; want the last response whole, 2 turns, 1800 (%s)",
					res.Success, res.Text, res.Turns, res.InputTokens, res.Error)
			}
			if n := strings.Count(res.Transcript, said); n != 2 || strings.Count(res.Transcript, "piece 00") != 2 {
				t.Errorf("the transcript has the two responses whole %d times: %q", n, res.Transcript)
			}
		})
	}
}

// A RESPONSE NOBODY FINISHED IS NO ANSWER: a run ended in the middle of one
// keeps its words in the transcript alone; one cut off and asked for again is
// the second alone; and one whose piece ran past the line bound is not told as
// the whole, nor does it take the next one's words with it.
//
// Mutations, each red: drop the words at the run's end; join the pieces of two
// steps; tell the rest of a response a piece of which was skipped, or count
// that piece as a request.
func TestAnAntigravityResponseNobodyFinishedIsNoAnswer(t *testing.T) {
	t.Parallel()
	const result = `{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":"x"}}`
	decode := func(lines ...string) *agyEvents {
		d := &agyEvents{}
		for _, l := range lines {
			d.Line([]byte(l))
		}
		return d
	}

	stopped := decode(agyPiece(1, agyActive, "Half an "), agyPiece(1, agyActive, "answer")).Result()
	if stopped.Success || stopped.Text != "" || !strings.Contains(stopped.Transcript, "Half an answer") {
		t.Errorf("a run ended in its answer: success %v, answer %q, transcript %q; want its words in the transcript alone",
			stopped.Success, stopped.Text, stopped.Transcript)
	}
	live := decode(agyPiece(1, agyActive, "Half an "), agyPiece(1, agyActive, "answer"))
	if got := live.Entries(false); len(got) != 0 {
		t.Errorf("a response still being written is told as %q", got)
	}
	if got := strings.Join(live.Entries(true), "\n"); !strings.Contains(got, "Half an answer") {
		t.Errorf("the live view ends on %q, want the words the run ended in", got)
	}

	for _, usage := range []string{"", `,"usage":{"input_tokens":5002,"output_tokens":0}`} {
		again := decode(agyPiece(1, agyActive, "Lost "), `{"event":"step_update","step_update":{"step_index":1,"state":"ERROR","step_type":"agent_response"`+usage+`}}`,
			agyPiece(2, agyActive, "The "), agyPiece(2, agyDone, "answer\n"), result).Result()
		if !again.Success || again.Text != "The answer" || strings.Contains(again.Transcript, "Lost") {
			t.Errorf("a response asked for again: success %v, answer %q, transcript %q; want the second alone",
				again.Success, again.Text, again.Transcript)
		}
	}

	d := decode(agyPiece(1, agyActive, "The "))
	long := agyPiece(1, agyActive, strings.Repeat("x", 4096))
	d.Skipped(LongLine{Size: 1 << 30, Bound: maxLineBytes, Head: []byte(long[:256]), Tail: []byte(long[len(long)-256:])})
	d.Line([]byte(agyPiece(1, agyDone, "end")))
	d.Line([]byte(result))
	if res := d.Result(); res.Text != "" || res.Success || res.Turns != 1 || res.InputTokens != 10 {
		t.Errorf("a response a piece of which was skipped: success %v, answer %q, turns %d, %d input; want none told "+
			"as the whole, and its one request charged once", res.Success, res.Text, res.Turns, res.InputTokens)
	}

	d = decode(agyPiece(1, agyActive, "Never closed "))
	d.Skipped(LongLine{Size: 1 << 30, Bound: maxLineBytes, Head: []byte(agyPiece(2, agyDone, "long"))})
	d.Line([]byte(agyPiece(3, agyDone, "The next")))
	d.Line([]byte(result))
	if res := d.Result(); !res.Success || res.Text != "The next" || res.Turns != 2 {
		t.Errorf("a response after one skipped: success %v, answer %q, turns %d; want its own words, 2 turns",
			res.Success, res.Text, res.Turns)
	}
}
