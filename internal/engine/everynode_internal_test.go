package engine

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/codehost"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/worklet"
)

// Every data node builds Worklet, Doclet and Chatlet; the company's settings alone say which
// of them anybody meets, and in which the engine does anything.

// A NODE STARTED FOR A COMPANY WITH NONE OF THE THREE HOLDS THEM ALL, and answers a peer
// from each; its own people and agents meet none.
//
// Mutation: build a service only for a company that uses it, or hand out what the node holds.
func TestEveryDataNodeHoldsAllThree(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNodeOf(t, withoutOurs)
	for name, held := range map[string]bool{
		"Worklet": e.Tracker() != nil && e.TrackerWriter() != nil,
		"Doclet":  e.Pages() != nil && e.PagesStore() != nil && e.DocletSearcher() != nil,
		"Chatlet": e.Chat() != nil && e.ChatStore() != nil && e.ChatIndex() != nil,
	} {
		if !held {
			t.Errorf("the node holds no %s, so an apply that turns it on would have nothing to serve it with", name)
		}
	}
	b := e.estateBackend(e.core.Load(), e.native.Load())
	if served := (estate.Served{Tracker: b.Tracker != nil && b.Writer != nil, Pages: b.Pages != nil && b.PageWriter != nil,
		Chat: b.Chat != nil && b.ChatWriter != nil}); served != (estate.Served{Tracker: true, Pages: true, Chat: true}) {
		t.Errorf("the node answers a peer from %+v, want from all three", served)
	}
	if got := has(t, e); len(got) != 0 {
		t.Errorf("an agent of a company with none of the three works in %v", got)
	}
	if reads := OperatorNative(e); reads.Tracker || reads.Wiki || reads.Search || WorkSearcher(e) != nil {
		t.Errorf("the operator of a company with none of the three reads %+v", reads)
	}
	if _, ok := OperatorChat(e); ok {
		t.Error("the operator of a company with none of the three reads Chatlet")
	}
}

// THE ENGINE DOES NOTHING IN WORKLET FOR A COMPANY THAT LEFT IT: no repair, no reminder of
// its inbox, no word on an item's flow, no watch. Each would tell an agent of a task that it
// can't open, or take from what the company left. Back again, they go on.
//
// Mutation: have a duty ask whether the node holds Worklet.
func TestTheEngineIsSilentInATrackerThatTheCompanyLeft(t *testing.T) {
	t.Parallel()
	e := newSandboxNode(t, parseCompany(t, withOurs()))
	jobs := e.maintenanceJobs()
	flow := &flowDutyLoop{engine: e}
	for _, step := range []struct {
		company string
		on      bool
	}{{"", true}, {withoutOurs, false}, {withOurs(), true}} {
		if step.company != "" {
			applyOK(t, e, step.company)
		}
		var due, listed int
		for _, job := range jobs {
			if !strings.HasPrefix(job.Name, "tracker_") || slices.Contains([]string{"tracker_ops", "tracker_consumed"}, job.Name) {
				continue // Another log's too: every data node sweeps what each log keeps of itself.
			}
			listed++
			ok, err := job.Gate(t.Context())
			if err != nil {
				t.Fatalf("%s can't say whether it is due: %v", job.Name, err)
			}
			if ok {
				due++
			}
		}
		if listed < 9 {
			t.Fatalf("the sweep lists %d of Worklet's jobs", listed)
		}
		// Of an empty tracker, the two that ask nothing first: what was unblocked and
		// the inbox.
		if want := map[bool]int{true: 2}[step.on]; due != want {
			t.Errorf("on Worklet: %t, and %d of its jobs are due, want %d", step.on, due, want)
		}
		if on := flow.dutyHere() != nil; on != step.on {
			t.Errorf("on Worklet: %t, and the engine tells of its items' flow: %t", step.on, on)
		}
		if _, on := e.watchTickHere(time.Now, nil); on != step.on {
			t.Errorf("on Worklet: %t, and the engine runs its watches: %t", step.on, on)
		}
		_, on, err := e.settleChange(t.Context(), "https://code.example.com/gitlet/web/changes/1", worklet.ChangeSettlement{
			State: string(codehost.Merged), At: time.Now()})
		if err != nil || on != step.on {
			t.Errorf("on Worklet: %t, and a merge is recorded on the tasks that wait for it: %t (%v)", step.on, on, err)
		}
	}
}
