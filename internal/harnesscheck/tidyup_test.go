package harnesscheck

import (
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/providers/llm/wiretest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// tidyDue sets OpenCode's last tidy-up of its memory back by more than a day, so that the next server of the box begins
// one, and prints how many it set back: it keeps the time of the last under its own plugin's id.
const tidyDue = `
import json, sqlite3, sys
kept = sqlite3.connect(sys.argv[1], timeout=20)
plugin = "".join("%04x" % ord(c) for c in "opencode.home-memory")
rows = kept.execute("select key, value from kv where instr(key, ?)", (plugin,)).fetchall()
for key, value in rows:
    state = json.loads(value)
    state["last"] -= 25 * 3600 * 1000
    kept.execute("update kv set value = ? where key = ?", (json.dumps(state), key))
kept.commit()
print(len(rows))
`

// tidiesUpAfterItsRun holds the daily tidy-up of OpenCode's own memory, for a seat that switched that on, to what its runs
// go by (opencodepass.go and opencode_sessions.js in internal/sandbox/executor): begun beside a run, it goes on past that
// run's answer, which is read meanwhile and charged for the run's own requests alone; it asks the run's model, never one
// that the box's last conversation ran on, and gets none of the run's tools or instructions; what it spent is in the
// run's last charge; and what it writes where OpenCode tells it to is the seat's.
//
// IT IS ANSWERED ONLY ONCE THE RUN'S ANSWER HAS BEEN READ, so a run that does not wait for it loses it every time.
//
// Mutations, each red: take it for a session a plugin opened; leave the run's model out of its document; leave it the
// run's tools, or its instructions; charge nobody for it; report what the run spent only once it is over; keep nothing
// of its folder.
func (f *fact) tidiesUpAfterItsRun(t *testing.T) {
	t.Helper()
	c, box := f.check, f.check.box(t)
	writeFile(t, filepath.Join(box.Home(), "opencode.json"), `{"experimental":{"home_memory":true},"providers":{"standin":{`+
		`"models":{"earlier":{"limit":{"context":100000,"output":8000}}}}}}`)
	before := c.run(t, box, "before-a-tidy-up", sandbox.RunRequest{Brief: learnBrief, Model: "standin/earlier",
		Memory: &sandbox.HarnessMemory{}, MemorySetup: sandbox.MemorySetup{Made: true}})
	f.ended(before, firstAnswer)
	database := filepath.Join(box.Home(), ".local", "share", "opencode", "opencode.db")
	due, err := box.Exec(t.Context(), "python3 -I -c "+shellword.Quote(tidyDue)+" "+shellword.Quote(database), sandbox.ExecOptions{})
	if err != nil || due.ExitCode != 0 {
		f.broke("the time of its memory's last tidy-up could not be set back (%v): %.600s", err, due.Stderr)
		return
	}
	if strings.TrimSpace(due.Stdout) != "1" {
		f.broke("the harness keeps no time of its memory's last tidy-up where it did, so none can be had to come due: look for " +
			"it, and for the setting that switches that memory on")
		return
	}

	folder, read := filepath.Join(box.Home(), c.rig.tidies), make(chan struct{})
	c.model.aside = func(r wiretest.Request) (wiretest.Reply, bool) {
		shell, ok := r.Shell()
		switch {
		case !r.Prompted(learnBrief):
			return wiretest.Reply{}, false // None of the earlier conversation's, which a tidy-up is handed.
		case !ok || len(r.Results) > 0:
			return answered("tidied up"), true
		}
		reply := called(shell.Run("echo it is noon > " + shellword.Quote(filepath.Join(folder, "memory", "deployments.md"))))
		reply.Until = func(ctx context.Context) {
			select {
			case <-read:
			case <-ctx.Done():
			}
		}
		return reply, true
	}
	defer func() { c.model.aside = nil }()
	var answer *sandbox.Result
	run := c.run(t, box, "tidy-up", sandbox.RunRequest{Brief: hostBrief, System: standingRule, Memory: &sandbox.HarnessMemory{},
		MemorySetup: sandbox.MemorySetup{From: before.memory}}, beside{passing: func(r sandbox.Result) { answer = &r; close(read) }})
	f.ended(run, hostAnswer)
	isIts := func(a wiretest.Asked) bool { return a.Request.Prompted(learnBrief) }
	if !slices.ContainsFunc(run.asked, isIts) {
		f.broke("no tidy-up of the harness's memory began beside a run a day after its last: look for the setting that " +
			"switches that memory on, and for what its tidy-up is now handed")
		return
	}
	done := &sandbox.PassReport{Passes: []sandbox.PassEnd{{Pass: sandbox.PassMemory, Outcome: sandbox.PassDone}}}
	if !reflect.DeepEqual(run.Passes, done) {
		f.broke("the run did not wait for the tidy-up of its harness's memory that began beside it, its passes ended %+v: look for "+
			"the mark OpenCode has on that session now (tidies in opencode_sessions.js)", run.Passes)
	}
	f.charged(run)
	if answer != nil {
		f.charged(ran{Result: *answer, asked: slices.DeleteFunc(slices.Clone(run.asked), isIts)})
	}
	for _, a := range run.asked {
		switch {
		case !isIts(a):
			continue
		case a.Request.Model != modelID(c.rig.model):
			f.broke("the tidy-up asked the model %q, and its run was launched on %q", a.Request.Model, modelID(c.rig.model))
		case a.Request.Holds(checkToolName), a.Request.Holds(standingWord):
			f.broke("the tidy-up is offered its run's own tools (%v) or told its instructions (%v): it could act in the run's "+
				"name, or write its report", a.Request.Holds(checkToolName), a.Request.Holds(standingWord))
		case !a.Request.Holds(folder):
			f.broke("the tidy-up is not told to keep the memory in %s, where the seat's is taken from (openCodeFiles)", c.rig.tidies)
		}
	}
	take, err := c.runner.TakeMemory(t.Context(), box, []string{key}, nil, true)
	var wrote []string
	for _, change := range take.Changes {
		wrote = append(wrote, change.Path)
	}
	if want := []string{c.rig.tidies + "/memory/deployments.md"}; err != nil || !slices.Equal(wrote, want) {
		f.broke("the tidy-up wrote %q alone, and the take holds %q (%v): a file nobody wrote is the harness's own, for "+
			"openCodeScopes to name", want, wrote, err)
	}
}
