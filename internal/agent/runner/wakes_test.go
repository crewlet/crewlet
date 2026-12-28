package runner_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/provenance"
)

// wakesAgainHeader is prompts' header of the wakes a session is told again
// (prompts.WakesReadAgain).
const wakesAgainHeader = "## Messages about this work that the session above may not show"

// A CONTINUATION IS TOLD AGAIN EVERY WAKE ITS SESSION MAY LACK, AND A FRESH
// BRIEF EVERY WAKE THE TURN READ. A wake its job read is the turn's, its
// delivery worked, so no session of the turn may lose it: a continued session
// is told one read past its capture's cursor, and one its job was served and
// never shown reading, as messages it may already show, and never one its
// capture holds; a fresh session is told every one read, and never one only
// served, which runs as a turn of its own.
//
// Mutation: tell a continuation only the wakes read past its cursor
// (served-wake-untold), or tell a fresh brief a served one, and this goes red.
func TestAContinuationIsToldEveryWakeItsSessionMayLack(t *testing.T) {
	t.Parallel()
	entries := []phase.Entry{{Key: "default", Provider: &scriptedProvider{}}}
	launched, req := launch(t, entries, buildOpts{}, 1, "", nil)
	parked, _ := launched.Suspended()
	parked.State.ActiveTools = req.Surface.Active()
	wake := func(id, text string, place int, read bool) runner.HeldWake {
		return runner.HeldWake{Wake: steer.Wake{ID: id, By: "bob", Conversation: "chat:C1",
			Label: provenance.Label{Source: provenance.SourceChatThread}, Text: text}, Place: place, Read: read}
	}
	held := wake("held", "the message its session read at its first batch", 1, true)
	past := wake("past", "the message its job read after the session was saved", 3, true)
	served := wake("served", "the message its job was served and never shown reading", 2, false)
	basis := keptBasis
	basis.NoteCursor = 1
	relauncher := &probingLauncher{basis: basis}
	resume := &runner.Resume{State: parked.State, Wakes: []runner.HeldWake{held, past, served},
		Asked: &runner.Asked{Question: "which branch?", Answer: "use main", By: "founder",
			SessionID: "s-1", BoxKept: true},
		Bridged: []runner.BridgedCall{numbered("jira_create", map[string]any{"summary": "the job's issue"}, 1, 1)}}
	collector, _ := buildWith(t, entries, buildOpts{calls: turnctx.NewCallLog(), launcher: relauncher,
		steer: steer.New(), resume: resume})
	if _, _, err := collector.Resume(t.Context(), nil); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	again := relauncher.last(t)
	if again.Session == nil {
		t.Fatal("the relaunch continues no kept session")
	}
	brief := again.Session.Brief
	header := strings.Index(brief, wakesAgainHeader)
	if header < 0 || !strings.Contains(brief[header:], "is ONE message, sent once: act on it once.") {
		t.Fatalf("the wakes its session may lack are not headed, each said to be one message:\n%s", brief)
	}
	for _, w := range []runner.HeldWake{past, served} {
		if i := strings.Index(brief, w.Text); i < header || strings.Count(brief, w.Text) != 1 {
			t.Errorf("the session is not told %q once, under the header:\n%s", w.ID, brief)
		}
	}
	if strings.Contains(brief, held.Text) {
		t.Errorf("the session is told the wake its capture holds:\n%s", brief)
	}
	for _, w := range []runner.HeldWake{held, past} {
		if !strings.Contains(again.Brief, w.Text) {
			t.Errorf("the fresh brief does not tell the wake %q the turn read", w.ID)
		}
	}
	if strings.Contains(again.Brief, served.Text) || strings.Contains(again.Brief, wakesAgainHeader) {
		t.Errorf("the fresh brief tells the served wake, or tells wakes as ones it may already show:\n%s",
			again.Brief)
	}
}

// A RESTARTED WAKE IS TOLD AGAIN ONCE, as a restarted note is: the first launch
// after its job tells it and names its item, and the session of that launch
// holds it, where one of the launch before still lacks it.
//
// Mutation: read no launch in toldWakes, or leave the item out of the request,
// and a case goes red.
func TestARestartedWakeIsToldAgainOnce(t *testing.T) {
	t.Parallel()
	const words = "the message its session held before it restarted"
	wake := func(item string, since int64) runner.HeldWake {
		return runner.HeldWake{Wake: steer.Wake{ID: "w-1", By: "bob", Conversation: "chat:C1",
			Label: provenance.Label{Source: provenance.SourceChatThread}, Text: words}, Place: 1, Read: true,
			Restarted: true, Item: item, ToldSince: since}
	}
	for name, tc := range map[string]struct {
		wake   runner.HeldWake
		launch int64
		told   bool
		names  []string
	}{
		"told by no launch yet":                  {wake("item-1", 0), 1, true, []string{"item-1"}},
		"the session of the launch that told it": {wake("", 2), 2, false, nil},
		"the session of the launch before":       {wake("", 2), 1, true, nil},
	} {
		basis := keptBasis
		basis.LaunchSeq = tc.launch
		req := answeredRelaunch(t, basis, nil, func(r *runner.Resume) { r.Wakes = []runner.HeldWake{tc.wake} })
		if brief := continuedBrief(t, req, true); strings.Contains(brief, words) != tc.told {
			t.Errorf("%s: the wake is told again: %v, want %v:\n%s", name, !tc.told, tc.told, brief)
		}
		if !slices.Equal(req.ToldAgain, tc.names) || len(req.Wakes) != 0 {
			t.Errorf("%s: the launch says it tells %v again and reads %v, want %v and none", name, req.ToldAgain,
				req.Wakes, tc.names)
		}
	}
}

// A MEET'S MESSAGE NO STEP READ IS TOLD BY EVERY BRIEF OF THE NEXT LAUNCH, once in each,
// and its item named for the launch to record read: one nothing handed the job plainly,
// one its harness was served as a message the session may already show.
//
// Mutation: leave either out of a brief, tell the first under the header, or name no item,
// and this goes red.
func TestEveryBriefTellsAMeetsMessageNoStepRead(t *testing.T) {
	t.Parallel()
	entries := []phase.Entry{{Key: "default", Provider: &scriptedProvider{}}}
	launched, req := launch(t, entries, buildOpts{}, 1, "", nil)
	parked, _ := launched.Suspended()
	parked.State.ActiveTools = req.Surface.Active()
	wake := func(id, text, item string, unserved bool) runner.HeldWake {
		return runner.HeldWake{Wake: steer.Wake{ID: id, Name: "ops", Meet: "6f1c1a52", Seq: 1,
			Relation: steer.RelationColleague, Label: provenance.Label{Source: provenance.SourceMeetMessage}, Text: text},
			Item: item, Unserved: unserved}
	}
	unread := wake("unread", "a message nothing handed the job", "item-1", true)
	beside := wake("beside", "another of the same item", "item-1", true)
	served := wake("served", "a message its harness was served", "item-2", false)
	relauncher := &probingLauncher{basis: keptBasis}
	collector, _ := buildWith(t, entries, buildOpts{calls: turnctx.NewCallLog(), launcher: relauncher, steer: steer.New(),
		resume: &runner.Resume{State: parked.State, Wakes: []runner.HeldWake{unread, beside, served},
			Asked: &runner.Asked{Question: "which branch?", Answer: "use main", By: "founder", SessionID: "s-1",
				BoxKept: true}}})
	if _, _, err := collector.Resume(t.Context(), nil); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	again := relauncher.last(t)
	if again.Session == nil || again.Continue == nil {
		t.Fatal("the relaunch continues no session")
	}
	if want := []string{"item-1", "item-2"}; !slices.Equal(again.Wakes, want) {
		t.Errorf("the launch is to record %v read, want %v", again.Wakes, want)
	}
	for name, brief := range map[string]string{"fresh": again.Brief, "kept": again.Session.Brief,
		"in place": again.Continue.Brief} {
		for _, w := range []runner.HeldWake{unread, beside, served} {
			if strings.Count(brief, w.Text) != 1 {
				t.Errorf("the %s brief tells %q %d times, want once", name, w.ID, strings.Count(brief, w.Text))
			}
		}
		if name == "fresh" {
			continue
		}
		header := strings.Index(brief, wakesAgainHeader)
		if header < 0 || !strings.Contains(brief[header:], "\nThe message below was handed") ||
			strings.Index(brief, unread.Text) < strings.Index(brief, served.Text) {
			t.Errorf("the %s brief does not tell the served message alone as one it may show:\n%s", name, brief)
		}
	}
}
