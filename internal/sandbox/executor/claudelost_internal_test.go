package executor

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
)

// WHAT CLAUDE CODE'S LOG SAYS OF ITS REQUESTS IS READ BY THE FORM OF ITS LINES: one
// lost, one sent again, and a line on a failed request in no form this build knows,
// which is never taken for none. Every other line is passed over, a server's own words
// among them, and an empty log says nothing.
//
// Mutations, each red: match a form anywhere in its line; pass over a line of a form not
// known, or a log none of whose lines is one; say a refused request lost; take a log
// taken away for one with nothing in it; or read a log that was never on.
func TestClaudeCodesLogIsReadByItsForm(t *testing.T) {
	t.Parallel()
	const at = "2026-12-26T12:00:14.354Z "
	const quiet = at + "[WARN] auto mode disabled: model m does not support auto mode\n"
	heard, lost, unworded, unread := lostHeardMark, lostRequestMark, lostUnwordedMark, lostUnreadMark
	for name, tc := range map[string]struct {
		log  string
		want []string
	}{
		"nothing written":                {"", nil},
		"other warnings alone":           {quiet, nil},
		"a request lost":                 {quiet + at + "[ERROR] API error (attempt 1/11): undefined Connection error.\n", []string{heard, lost}},
		"a stream begun anew":            {at + "[WARN] Stream broken off by a cause of next year — retrying streaming (1/10)\n", []string{heard, lost}},
		"a request refused":              {at + "[ERROR] API error (attempt 1/11): 500 500 {\"message\":\"words\"}\n", []string{heard}},
		"refused in several lines":       {at + "[ERROR] \"API error (attempt 1/11): 502 502 <html>\\n" + at + "[ERROR] API error (attempt 1/11): undefined x\"\n", []string{heard}},
		"a stream refused":               {at + "[WARN] Mid-stream 529 before content — retrying streaming (1/3)\n", []string{heard}},
		"the last attempt":               {at + "[ERROR] API error (attempt 11/11): undefined Connection error.\n", []string{heard}},
		"one its run aborted":            {at + "[ERROR] API error (attempt 2/11): undefined Request was aborted.\n", []string{heard}},
		"a stream that completed":        {at + "[ERROR] Stream completed with message_start but no content blocks completed\n", nil},
		"a stream's end, said alone":     {at + "[ERROR] Stream ended cleanly mid-response (open_block=0) — treating as a dropped connection\n", nil},
		"an attempt worded anew":         {quiet + at + "[ERROR] API error (try 1 of 11): undefined Connection error.\n", []string{unworded}},
		"a stream's line worded anew":    {at + "[WARN] Stream broke off, asking again\n", []string{unworded}},
		"a stream's own error":           {at + "[WARN] Mid-stream server error after 3 events\n", []string{unworded}},
		"one known and one worded anew":  {at + "[ERROR] API error (attempt 1/11): undefined x\n" + at + "[WARN] Stream broke off, asking again\n", []string{heard, lost, unworded}},
		"lines in no form of a log's":    {"warn: something\nerror: something else\n", []string{unworded}},
		"such a line among a log's":      {"warn: something\n" + quiet, nil},
		"a form quoted within a message": {at + "[WARN] a hook said: API error (attempt 1/11): undefined x\n", nil},
		"gone":                           {"gone", []string{unread}},
		"never on":                       {"off", nil},
	} {
		p := Paths{Home: t.TempDir()}
		if err := os.MkdirAll(filepath.Dir(p.ClaudeDebugLog()), 0o700); err != nil {
			t.Fatal(err)
		}
		script := "dl=1\n" + claudeLostRead(p)
		switch tc.log {
		case "gone":
		case "off":
			script = claudeLostRead(p)
		default:
			if err := os.WriteFile(p.ClaudeDebugLog(), []byte(tc.log), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		out, err := exec.Command("sh", "-c", script).CombinedOutput() //nolint:gosec // the script under test
		got := strings.Fields(string(out))
		slices.Sort(got)
		slices.Sort(tc.want)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: the script says %q (%v), want %q", name, got, err, tc.want)
		}
	}
}

// A REQUEST THE STREAM SAYS WAS SENT AGAIN HAS A LINE IN THE LOG: with none there, the
// log is worded in a form this build doesn't know, and a run whose stream doesn't state
// every loss is marked as not read. A refused one's is enough.
//
// Mutation: ask the stream for a lost one alone, or drop the witness, and this goes red.
func TestClaudeCodesStreamIsItsLogsWitness(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		lines []string
		heard bool
		want  types.SpendGapWhy
	}{
		"none sent again":                 {nil, false, ""},
		"one refused, with its line":      {[]string{`500`}, true, ""},
		"one refused, with none":          {[]string{`500`}, false, types.SpendWhyLostUnread},
		"one lost, with none":             {[]string{`null`}, false, types.SpendWhyRequestLost},
		"one lost and one refused, heard": {[]string{`null`, `529`}, true, types.SpendWhyRequestLost},
	} {
		dec := (ClaudeCode{}).Events()
		lines := []string{`{"type":"assistant","message":{"id":"m1","role":"assistant","model":"m","content":[],"usage":{"input_tokens":5,"output_tokens":1}},"parent_tool_use_id":"toolu_1"}`}
		for _, status := range tc.lines {
			lines = append(lines, `{"type":"system","subtype":"api_retry","attempt":1,"max_retries":10,"error_status":`+status+`,"error":"unknown"}`)
		}
		for _, line := range lines {
			dec.Line([]byte(line))
		}
		signs := lostSignsOf(dec, recordMarks{lostHeard: tc.heard})
		if signs.stated {
			t.Fatalf("%s: the stream states every loss, so the case says nothing", name)
		}
		if got := lostOn(ClaudeCodeName, chargedOn("2.1.358"), true, signs); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}
