package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// ONLY A WHOLE LINE THAT IS THE EVENT IS HANDED OVER: the script judges a run by it, and
// half of one lists fewer tools than the run has. What a hook printed stands inside a line
// of another type, and a stream not there yet holds none.
//
// A stream that has an answer or a result before any has none to come, and that is said,
// or the run's script would read it whole, again and again, for as long as the run works.
//
// Mutations, each red: take the last line without its end; judge a line by the words in it;
// say of no stream that none will come.
func TestOnlyAWholeInitEventIsReadOfAStream(t *testing.T) {
	t.Parallel()
	const event = `{"cwd":"/w","subtype":"init","type":"system","tools":["a","b"]}` + "\n"
	const printed = `{"type":"system","subtype":"hook_response","output":"\"type\":\"system\",\"subtype\":\"init\"",` +
		`"told":{"type":"system","subtype":"init"}}` + "\n"
	for name, tc := range map[string]struct {
		stream, want string
		past         bool
	}{
		"after what a hook did": {stream: printed + event, want: event},
		"the first of two":      {stream: event + `{"type":"system","subtype":"init"}` + "\n", want: event},
		"still being written":   {stream: printed + event[:len(event)-1]},
		"no line of JSON":       {stream: "init system\n" + event, want: event},
		"none yet":              {stream: printed},
		"an answer after it":    {stream: event + `{"type":"assistant"}` + "\n", want: event},
		"an answer without it":  {stream: printed + `{"type":"assistant","message":{}}` + "\n", past: true},
		"a result without it":   {stream: `{"subtype":"success","type":"result"}` + "\n", past: true},
		"one too late":          {stream: `{"type":"result"}` + "\n" + event, past: true},
	} {
		exit := exitDone
		if tc.past {
			exit = exitNothing
		}
		file := filepath.Join(t.TempDir(), "stream")
		if err := os.WriteFile(file, []byte(tc.stream), 0o600); err != nil {
			t.Fatal(err)
		}
		var out, errs bytes.Buffer
		code, once := runOnce(t.Context(), []string{"-adapter", "claude-init", "-stream", file}, os.Getenv, nil, &out, &errs)
		if !once || code != exit || out.String() != tc.want || errs.Len() > 0 {
			t.Errorf("%s: %d, %q, want %d, %q (%s)", name, code, out.String(), exit, tc.want, errs.String())
		}
	}
	var out, errs bytes.Buffer
	if code := runClaudeInit(t.Context(), flags{stream: filepath.Join(t.TempDir(), "none")}, nil, &out, &errs, nil); code != exitDone ||
		out.Len()+errs.Len() > 0 {
		t.Errorf("a stream not there yet: %d, %q, %q", code, out.String(), errs.String())
	}
}
