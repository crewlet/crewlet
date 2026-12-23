package executor

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A CONTINUED CODEX RUN'S WAIT FOR ITS HELPER'S JOIN ENDS ON ITS OWN: the helper
// is started with the thread's id already written, and the script goes on once
// it has joined or ended, which the run's guard then judges; an end asked of the
// run while it waits ends it before Codex starts.
//
// Mutation: write the thread after the helper starts, wait for the mark alone,
// or take no end while waiting, and a row fails or never ends.
func TestAContinuedCodexRunsWaitForItsHelpersJoinEndsOnItsOwn(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		helper, asked string
		code          int
		out           string
	}{
		"joined":    {helper: `: > "$mark"; until [ -e "$0.stop" ]; do sleep 0.05; done`, out: "past\n"},
		"ended":     {helper: `exit 1`, out: "past\n"},
		"end asked": {helper: `until [ -e "$0.stop" ]; do sleep 0.05; done`, asked: "1", code: 143},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := codexBox(t, nil)
			helper := shellword.Quote(p.CodexNoteHelper())
			writeHostProgram(t, p.CodexNoteHelper(), []byte("#!/bin/sh\ncase \" $* \" in *' -joined '*) ;; *) exit 1;; esac\n"+
				"cp "+shellword.Quote(p.CodexThread())+" \"$0.thread\"\nmark=\nwhile [ $# -gt 0 ]; do [ \"$1\" != -joined ] || mark=$2; shift; done\n"+
				c.helper+"\n"), 0o700)
			script := goneFunction + "k=yes sid=" + codexThread + " apid= endasked=" + c.asked + "\nend() { :; }\nendbefore() { : > " +
				helper + ".stop; exit 143; }\n" + codexStartHelper(sandbox.RunRequest{Limits: sandbox.Limits{MaxTurns: 1}},
				Session{ID: codexThread, Continues: true}.by(codexCarryRelease), p) + "echo past\n: > " + helper + ".stop\nwait\n"
			out, stderr, code := codexShell(t, p.Home, script)
			if out != c.out || code != c.code {
				t.Fatalf("the script printed %q and exited %d (%s), want %q and %d", out, code, stderr, c.out, c.code)
			}
			raw, err := os.ReadFile(p.CodexNoteHelper() + ".thread")
			if c.asked != "" && errors.Is(err, os.ErrNotExist) {
				return // ended before the helper had read it
			}
			if err != nil || strings.TrimSpace(string(raw)) != codexThread {
				t.Errorf("the helper started on the thread %q (%v), want the one continued", raw, err)
			}
		})
	}
}
