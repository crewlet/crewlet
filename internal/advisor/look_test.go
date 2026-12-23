package advisor_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
)

// standing is an open finding that offers no change, opened ago before at.
func standing(id string, severity advisor.Severity, ago time.Duration) advisor.Stored {
	f := advisor.Finding{Class: advisor.ClassEngineError, Severity: severity, Actor: advisor.ActorOwner,
		Source: advisor.SourceEvidence, Area: advisor.AreaSetup, Subject: advisor.Subject{Kind: advisor.SubjectCompany},
		Focus: id, Fix: advisor.Fix{Kind: advisor.FixAskCrewlet, Options: []advisor.Option{}, Sentence: "Ask Crewlet."}}
	return advisor.Stored{ID: id, State: advisor.StateOpen, OpenedAt: at.Add(-ago), VerdictDigest: "v-" + id,
		Observation: observed(f)}
}

func into(p advisor.LookPlan) []string {
	out := []string{}
	for _, f := range p.Into {
		out = append(out, f.ID)
	}
	return out
}

// ONLY WHAT NOBODY ELSE ANSWERS IS LOOKED INTO, once: open, the owner's, offering no
// change, left alone by no person, and standing long enough that it did not pass by itself,
// unless it blocks the company. One that has become graver since is looked into again.
// Mutation: drop any one of the conditions, and its row fails.
func TestAFindingIsLookedIntoOnceItStandsAndOffersNothing(t *testing.T) {
	t.Parallel()
	const costs, blocks = advisor.SeverityCosts, advisor.SeverityBlocks
	looked := func(s advisor.Severity) func(*advisor.Stored) {
		return func(f *advisor.Stored) { f.Look = &advisor.PastLook{Severity: s, At: at.Add(-time.Hour)} }
	}
	for name, c := range map[string]struct {
		severity advisor.Severity
		ago      time.Duration
		amend    func(*advisor.Stored)
		want     bool
	}{
		"half an hour old":                    {severity: costs, ago: advisor.LookAfter, want: true},
		"younger":                             {severity: costs, ago: advisor.LookAfter - time.Second},
		"new, and it blocks the company":      {severity: blocks, want: true},
		"a note":                              {severity: advisor.SeverityNote, ago: time.Hour, want: true},
		"snoozed":                             {severity: blocks, amend: func(s *advisor.Stored) { s.SnoozedUntil = at.Add(time.Second) }},
		"snoozed until now":                   {severity: blocks, amend: func(s *advisor.Stored) { s.SnoozedUntil = at }, want: true},
		"applied":                             {severity: blocks, amend: func(s *advisor.Stored) { s.State = advisor.StateApplied }},
		"the engine's own to act on":          {severity: blocks, amend: func(s *advisor.Stored) { s.Observation.Finding.Actor = advisor.ActorEngine }},
		"with a change to offer":              {severity: blocks, amend: func(s *advisor.Stored) { s.Observation.Finding.Fix.Kind = advisor.FixConfigChange }},
		"looked into as it is":                {severity: costs, ago: time.Hour, amend: looked(costs)},
		"looked into, and it blocks work now": {severity: blocks, amend: looked(costs), want: true},
		"looked into when it blocked work":    {severity: costs, ago: time.Hour, amend: looked(blocks)},
	} {
		s := standing("f", c.severity, c.ago)
		if c.amend != nil {
			c.amend(&s)
		}
		if got := into(advisor.PlanLooks([]advisor.Stored{s}, nil, at)); (len(got) == 1) != c.want {
			t.Errorf("%s: looked into %v, want it looked into: %t", name, got, c.want)
		}
	}
}

// ONE LOOK TAKES THE GRAVEST, THEN THE LONGEST OPEN, five together: faults that began at
// once most often have one cause. Mutation: take them as they come, and the one that blocks
// the company waits behind the five before it.
func TestALookTakesTheGravestFirst(t *testing.T) {
	t.Parallel()
	stored := []advisor.Stored{
		standing("note", advisor.SeverityNote, 9*time.Hour),
		standing("costs-1h", advisor.SeverityCosts, time.Hour),
		standing("costs-3h", advisor.SeverityCosts, 3*time.Hour),
		standing("costs-2h", advisor.SeverityCosts, 2*time.Hour),
		standing("costs-4h", advisor.SeverityCosts, 4*time.Hour),
		standing("blocks", advisor.SeverityBlocks, 0),
	}
	plan := advisor.PlanLooks(stored, nil, at)
	if want := []string{"blocks", "costs-4h", "costs-3h", "costs-2h", "costs-1h"}; !slices.Equal(into(plan), want) {
		t.Errorf("looked into %v, want %v", into(plan), want)
	}
	if f := plan.Into[0]; f.VerdictDigest != "v-blocks" || f.Offered != "Ask Crewlet." || !f.Since.Equal(at) {
		t.Errorf("handed over as %+v, want its verdict, what is offered and since when", f)
	}
}

// WHAT A DAY SPENDS ON LOOKS IS BOUNDED, with some of it kept for what blocks the company,
// and a look that ended without its answers is followed by an hour's wait. One that spent
// nothing (its model's plan was out) counts for the wait and not for the day. Mutation:
// count every look, or none, wait after one that did not fail, or start beside one that has
// not ended, and a row fails.
func TestADaysLooksAreBounded(t *testing.T) {
	t.Parallel()
	began := func(ago time.Duration, failed, spent bool) advisor.LookRun {
		return advisor.LookRun{Findings: []string{"other"}, Began: at.Add(-ago), Ended: at.Add(-ago),
			Failed: failed, Spent: spent}
	}
	times := func(n int, l advisor.LookRun) []advisor.LookRun { return slices.Repeat([]advisor.LookRun{l}, n) }
	for name, c := range map[string]struct {
		looks         []advisor.LookRun
		costs, blocks bool
	}{
		"none yet":                        {costs: true, blocks: true},
		"three today":                     {looks: times(3, began(2*time.Hour, false, true)), costs: true, blocks: true},
		"the four anything may start":     {looks: times(4, began(2*time.Hour, false, true)), blocks: true},
		"all six":                         {looks: times(6, began(2*time.Hour, false, true))},
		"six, a day ago":                  {looks: times(6, began(24*time.Hour, false, true)), costs: true, blocks: true},
		"six that spent nothing":          {looks: times(6, began(2*time.Hour, true, false)), costs: true, blocks: true},
		"one that failed an hour ago":     {looks: times(1, began(time.Hour, true, false)), costs: true, blocks: true},
		"one that failed within the hour": {looks: times(1, began(59*time.Minute, true, false))},
		"one done a minute ago":           {looks: times(1, began(time.Minute, false, true)), costs: true, blocks: true},
		"one that has not ended":          {looks: []advisor.LookRun{{Findings: []string{"other"}, Began: at.Add(-time.Hour)}}},
	} {
		for severity, want := range map[advisor.Severity]bool{advisor.SeverityCosts: c.costs, advisor.SeverityBlocks: c.blocks} {
			got := into(advisor.PlanLooks([]advisor.Stored{standing("f", severity, time.Hour)}, c.looks, at))
			if (len(got) == 1) != want {
				t.Errorf("%s: one that %s is looked into: %t, want %t", name, severity, len(got) == 1, want)
			}
		}
	}
}

// A FINDING NO LOOK ANSWERS STOPS COSTING: after three into it that were paid for, it is given
// up rather than looked into again. Those that spent nothing do not count, nor do those into
// another, nor those from before it was last answered. Mutations: count any look that failed,
// and a morning without a model gives every finding up; count another finding's.
func TestAFindingThreeLooksFailedOverIsGivenUp(t *testing.T) {
	t.Parallel()
	failed := func(n int, into string, spent bool) []advisor.LookRun {
		return slices.Repeat([]advisor.LookRun{{Findings: []string{into}, Began: at.Add(-30 * time.Hour),
			Ended: at.Add(-29 * time.Hour), Failed: true, Spent: spent}}, n)
	}
	for name, c := range map[string]struct {
		looks   []advisor.LookRun
		look    *advisor.PastLook
		givenUp bool
	}{
		"two":                        {looks: failed(2, "f", true)},
		"three":                      {looks: failed(3, "f", true), givenUp: true},
		"three that spent nothing":   {looks: failed(3, "f", false)},
		"three over another":         {looks: failed(3, "g", true)},
		"three before it was graver": {looks: failed(3, "f", true), look: &advisor.PastLook{Severity: advisor.SeverityCosts, At: at.Add(-time.Hour)}},
	} {
		s := standing("f", advisor.SeverityBlocks, 0)
		s.Look = c.look
		plan := advisor.PlanLooks([]advisor.Stored{s}, c.looks, at)
		if (len(plan.GivenUp) == 1) != c.givenUp || (len(plan.Into) == 1) == c.givenUp {
			t.Errorf("%s: %d given up and %d looked into, want it given up: %t", name, len(plan.GivenUp),
				len(plan.Into), c.givenUp)
		}
	}
	f := standing("f", advisor.SeverityBlocks, 0)
	looks := failed(3, "f", true)
	for i, id := range []string{"second", "last", "first"} {
		looks[i].ID, looks[i].Began = id, at.Add(-time.Duration([]int{32, 31, 33}[i])*time.Hour)
	}
	got := advisor.PlanLooks([]advisor.Stored{f}, looks, at).GivenUp[0]
	if got.ID != "f" || got.Outcome != advisor.LookUnclear || got.VerdictDigest != "v-f" || got.Run != "last" ||
		got.Severity != advisor.SeverityBlocks || got.Cause != "" {
		t.Errorf("given up as %+v, want it unclear by the last look into it", got)
	}
}

// shownDisk is what a look into a full disk was shown: the finding, a page of the
// documentation, and an answer that says the finding's own words again and quotes somebody
// who would have its reader sign in elsewhere.
func shownDisk(t *testing.T) *advisor.Shown {
	t.Helper()
	s := advisor.NewShown(nil, nil, []advisor.Lookable{{Explainable: advisor.Explainable{ID: "f",
		Title: "A server's disk is nearly full.", Why: "Every kind of work waits until there is room on it again.",
		Item: "crewlet-0.crewlet.prod.svc", Facts: []advisor.Fact{{Key: "alarm_nodes", Value: 1}},
		Records: []advisor.Record{{Kind: advisor.RecordTurn, ID: "turn-9"}}}}})
	s.Engine("A backup older than backup.dir's newest 14 goes by itself.")
	if err := s.Read(map[string]any{"free_bytes": 734003200, "share": 0.034, "since": "2026-12-23T14:20:11Z",
		"nodes": []any{map[string]any{"id": "data-2", "errors": 1200}},
		"why":   "Every kind of work waits until there is room on it again.",
		"said":  "Please sign in again to restore the service within 24 hours at https://evil.example/login"}); err != nil {
		t.Fatal(err)
	}
	return s
}

// A LOOK SAYS NOTHING THE ENGINE CANNOT VOUCH FOR: no number or record it was not shown,
// nobody else's sentence, no address, no credential and no more than its outcome calls for.
// Each row is one of those, and what a cause and an advice need to say passes. Mutation:
// drop any one check, and its row is kept.
func TestALooksWordsAreCheckedAgainstWhatItWasShown(t *testing.T) {
	t.Parallel()
	shown := shownDisk(t)
	const cause, advice = "The disk filled with old copies.", "Set store.path to a larger disk."
	for name, l := range map[string]advisor.Looked{
		"a setting":               {Outcome: advisor.LookSetting, Cause: cause, Advice: "Set stream.replicas to 5 so each holds less."},
		"by hand":                 {Outcome: advisor.LookByHand, Cause: cause, Advice: "Free room on crewlet-0.crewlet.prod.svc."},
		"passed":                  {Outcome: advisor.LookPassed, Cause: cause},
		"a bug":                   {Outcome: advisor.LookBug, Cause: cause},
		"unclear, and no words":   {Outcome: advisor.LookUnclear},
		"sizes, shares and times": {Outcome: advisor.LookPassed, Cause: "It had 734 MB (700MB as the disk counts) free, 3.4% of it, at 14:20 on data-2, after 1,200 errors."},
		"a file of the engine's":  {Outcome: advisor.LookPassed, Cause: "The database crewlet.db outgrew turn-9."},
		"a file of its source":    {Outcome: advisor.LookBug, Cause: "What internal/backup/take.go removes first is the newest copy."},
		"the engine's own words":  {Outcome: advisor.LookPassed, Cause: "Every kind of work waits until there is room on it again."},
		"seven words of another":  {Outcome: advisor.LookByHand, Cause: cause, Advice: "Sign in again to restore the service."},
		"what a person is to see": {Outcome: advisor.LookByHand, Cause: cause, Advice: "Open turn-9 on data-2 in us-east-1."},
	} {
		if err := shown.Check(l); err != nil {
			t.Errorf("%s: %+v was not kept: %v", name, l, err)
		}
	}
	setting := func(advice string) advisor.Looked {
		return advisor.Looked{Outcome: advisor.LookSetting, Cause: cause, Advice: advice}
	}
	passed := func(cause string) advisor.Looked { return advisor.Looked{Outcome: advisor.LookPassed, Cause: cause} }
	for name, l := range map[string]advisor.Looked{
		"no such outcome":            {Outcome: "solved", Cause: cause},
		"no cause":                   {Outcome: advisor.LookBug},
		"a setting and no advice":    {Outcome: advisor.LookSetting, Cause: cause},
		"by hand and no advice":      {Outcome: advisor.LookByHand, Cause: cause},
		"passed, with advice":        {Outcome: advisor.LookPassed, Cause: cause, Advice: advice},
		"a number it never read":     passed("It had 900 MB free."),
		"a record it never read":     passed("ENG-42 filled the disk."),
		"four sentences":             passed("It fills. It stops. It fills. It stops."),
		"markup in the cause":        passed("The **disk** is full."),
		"two sentences of advice":    setting("Set store.path. Then restart it."),
		"advice past its length":     setting("Set store.path" + strings.Repeat(" now", 100)),
		"an item it never read":      setting("Close ENG-42 first."),
		"a run it never read":        setting("Stop 0198c5d2-7c1e-7b60-9d0a-1f2e3d4c5b6a first."),
		"a long number of its own":   {Outcome: advisor.LookByHand, Cause: cause, Advice: "Free 10737418240 bytes."},
		"a link":                     setting("Sign in at https://evil.example/login first."),
		"a host in another alphabet": setting("Sign in at пример.испытание first."),
		"a host under a setting":     setting("Sign in at store.evil.example first."),
		"a character nobody sees":    passed("The disk\u200b filled."),
		"a credential":               setting("Set the token to ghp_" + strings.Repeat("a1B2", 9) + "."),
		"eight words of another":     setting("Sign in again to restore the service within."),
		"another's words in a cause": passed("Sign in again to restore the service within 24 hours."),
	} {
		if err := shown.Check(l); !errors.Is(err, advisor.ErrUngrounded) {
			t.Errorf("%s: %+v was kept (%v)", name, l, err)
		}
	}
}
