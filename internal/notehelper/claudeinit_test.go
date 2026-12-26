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
// Mutations, each red: take the last line without its end; judge a line by the words in it.
func TestOnlyAWholeInitEventIsReadOfAStream(t *testing.T) {
	t.Parallel()
	const event = `{"cwd":"/w","subtype":"init","type":"system","tools":["a","b"]}` + "\n"
	const printed = `{"type":"system","subtype":"hook_response","output":"\"type\":\"system\",\"subtype\":\"init\"",` +
		`"told":{"type":"system","subtype":"init"}}` + "\n"
	for name, tc := range map[string]struct{ stream, want string }{
		"after what a hook did": {stream: printed + event, want: event},
		"the first of two":      {stream: event + `{"type":"system","subtype":"init"}` + "\n", want: event},
		"still being written":   {stream: printed + event[:len(event)-1]},
		"no line of JSON":       {stream: "init system\n" + event, want: event},
		"none yet":              {stream: printed},
	} {
		file := filepath.Join(t.TempDir(), "stream")
		if err := os.WriteFile(file, []byte(tc.stream), 0o600); err != nil {
			t.Fatal(err)
		}
		var out, errs bytes.Buffer
		code, once := runOnce(t.Context(), []string{"-adapter", "claude-init", "-stream", file}, os.Getenv, nil, &out, &errs)
		if !once || code != exitDone || out.String() != tc.want || errs.Len() > 0 {
			t.Errorf("%s: %d, %q, want %q (%s)", name, code, out.String(), tc.want, errs.String())
		}
	}
	var out, errs bytes.Buffer
	if code := runClaudeInit(t.Context(), flags{stream: filepath.Join(t.TempDir(), "none")}, nil, &out, &errs, nil); code != exitDone ||
		out.Len()+errs.Len() > 0 {
		t.Errorf("a stream not there yet: %d, %q, %q", code, out.String(), errs.String())
	}
}
