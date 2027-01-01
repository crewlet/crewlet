package engine_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/gitlet/cache"
	"github.com/crewlet/crewlet/internal/gitlet/gitlettest"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc/gittest"
	"github.com/crewlet/crewlet/internal/gitlet/host"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A DAMAGED COPY STANDS ON ITS NODE'S ALARM UNTIL ONE ASKING HAS IT REPAIRED,
// through the running engine: a check that finds a pack gone bad raises
// code_copy_damaged, naming the repository and why; [engine.Engine.RepairCode]
// has the node repair it over the fleet's own broker, naming no repository; and
// the alarm's reading is empty once the copy is whole, with a second asking
// answered that none is damaged.
//
// The damage is to the README's blob, which nothing on the node reads by itself:
// whatever met it would have the copy repaired before anybody asks. An indexed
// web has every blob of its tip read, so this one is searched by grep.
//
// Mutation: fill nothing from the host in codeReading, and the alarm never
// fires; register no answerer beside the host (buildGitletHost), and the asking
// names the node as silent.
func TestADamagedCopyIsRepairedAtOneAskingOfTheEngine(t *testing.T) {
	t.Parallel()
	b := gitletNodeBootstrap(t, nil)
	engine.KeepsStandInsForTest(b)
	e, err := newGitletNode(t, b, strings.Replace(gitCompany, "owner: {seat: founder}\n",
		"owner: {seat: founder}\n      search: grep\n", 1))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	engine.LiveForTest(t, e, "data", "gitlet")
	url := serveWeb(t, b, e)
	founder := gitlettest.PersonWithToken(t, opsToken)
	dir := founder.Clone(url)
	founder.Commit(dir, map[string]string{"README.md": "# web\n"}, "first")
	if pushed := founder.Push(t.Context(), dir, url, "HEAD:refs/heads/main"); !pushed.OK("refs/heads/main") {
		t.Fatalf("the founder's push did not land:\n%s", pushed)
	}
	firing := func() (statelog.Reading, []statelog.Alarm) {
		r := engine.CodeReadingForTest(t.Context(), e)
		return r, slices.DeleteFunc(statelog.Evaluate(r), func(a statelog.Alarm) bool {
			return a.Kind != statelog.KindCodeCopyDamaged
		})
	}
	if r, alarms := firing(); len(alarms) != 0 {
		t.Fatalf("premise: a sound copy raises nothing, and it raised %+v off %d damaged", alarms, r.CodeCopiesDamaged)
	}
	if got, err := e.RepairCode(t.Context()); err != nil || got.Copies != 0 || !got.Coverage.Complete {
		t.Errorf("with nothing damaged the asking came to %+v (%v), want none and every node answered", got, err)
	}

	copies, err := filepath.Glob(filepath.Join(b.Gitlet.CacheDirFor(b.Store.Path), "repos", "*.git"))
	if err != nil || len(copies) != 1 {
		t.Fatalf("the node's copies of web are %v (%v), want one", copies, err)
	}
	gittest.Damage(t, copies[0], gittest.EntryBytes,
		strings.TrimSpace(founder.Git().Run(t, dir, "rev-parse", "HEAD:README.md")))
	h, _ := e.GitletHost()
	checked, err := h.StartVerify(t.Context(), "web", false, statelog.Position{})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := h.AwaitVerification(t.Context(), "web", checked.ID); !ok || v.State != host.VerifyDone || len(v.Report.Problems) == 0 {
		t.Fatalf("the check of the damaged copy ended %+v, want its problem", v)
	}
	r, alarms := firing()
	if len(alarms) != 1 || !strings.Contains(alarms[0].Detail, "web ("+cache.UnrepairedChecked.Said()+")") {
		t.Fatalf("a copy a check found damaged raises %+v off %+v, want %s naming it and why", alarms,
			r.CodeCopiesDamagedSaid, statelog.KindCodeCopyDamaged)
	}

	self := h.Status(host.StatusAsk{}).Node
	got, err := e.RepairCode(t.Context())
	if want := []engine.CodeCopy{{Repository: "web", Node: self, Why: cache.UnrepairedChecked}}; err != nil || got.Copies != 1 ||
		!slices.Equal(got.Named, want) || !got.Coverage.Complete {
		t.Fatalf("the asking came to %+v (%v), want %+v begun and every node answered", got, err, want)
	}
	deadline := time.Now().Add(time.Minute)
	for r, alarms = firing(); len(alarms) > 0; r, alarms = firing() {
		if time.Now().After(deadline) { //fixedwait:measure a poll's own deadline, whose firing only fails the case
			t.Fatalf("a minute after its repair was asked the copy still stands damaged: %s", r.CodeCopiesDamagedSaid)
		}
		time.Sleep(20 * time.Millisecond) //fixedwait:liveness
	}
	if fresh := founder.Clone(url); fresh == "" {
		t.Error("the repaired copy serves no clone")
	}
	if got, err := e.RepairCode(t.Context()); err != nil || got.Copies != 0 || !got.Coverage.Complete {
		t.Errorf("once it is whole another asking came to %+v (%v), want none damaged", got, err)
	}
}
