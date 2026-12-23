package queries

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisor/modelpass"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
)

// lookedAt is when the findings of these cases opened.
var lookedAt = time.Date(2030, 1, 9, 12, 0, 0, 0, time.UTC)

// lookable is a finding of class handed to a look, opened at.
func lookable(class advisor.Class, at time.Time) advisor.Lookable {
	return advisor.Lookable{Explainable: advisor.Explainable{ID: string(class), Class: class}, Since: at}
}

// A LOOK STARTS FROM WHAT THE ENGINE KNOWS ITSELF TO KEEP FAILING AT AND WHAT CHANGED BEFORE:
// the errors, everything that changed from a day before the first of its findings opened to
// the last, and the servers where one is about those. Each is one it may ask itself.
// Mutations: read from the last one's opening; ask for a read off its list.
func TestALookStartsFromTheErrorsAndWhatChangedBefore(t *testing.T) {
	t.Parallel()
	first := firstLookReads([]advisor.Lookable{lookable(advisor.ClassEngineAlarm, lookedAt),
		lookable(advisor.ClassWakeReasonWaste, lookedAt.Add(-3*time.Hour))})
	names := []string{}
	for _, r := range first {
		names = append(names, r.Name)
		if !slices.ContainsFunc(lookReads, func(q modelpass.Question) bool { return q.Name == r.Name }) {
			t.Errorf("it starts from %s, which it may not ask", r.Name)
		}
	}
	if !slices.Equal(names, []string{"engine_errors", "changes", "fleet"}) {
		t.Fatalf("starts from %v, want the errors, what changed and the servers", names)
	}
	if p := first[1].Params; p["since"] != "2030-01-08T09:00:00Z" || p["until"] != "2030-01-09T12:00:00Z" {
		t.Errorf("reads what changed over %v, want from a day before the first opened to the last", p)
	}
	if got := firstLookReads([]advisor.Lookable{lookable(advisor.ClassWakeReasonWaste, lookedAt)}); len(got) != 2 {
		t.Errorf("one that is not about the servers starts from %+v, want the errors and what changed", got)
	}
}

// A LOOK MAY ASK WHAT THE INVESTIGATION MAY AND HOW THE ENGINE IS, each question one the
// engine answers and none that names who signs in, what they hold or what they say. Mutation:
// add a session's or a conversation's question, or one nobody registers.
func TestALookAsksNothingOfAnybodysIdentityOrConversations(t *testing.T) {
	t.Parallel()
	for _, q := range advisorReads {
		if !slices.ContainsFunc(lookReads, func(l modelpass.Question) bool { return l.Name == q.Name }) {
			t.Errorf("the investigation may ask %s and a look may not", q.Name)
		}
	}
	for i, q := range lookReads {
		for _, private := range []string{"iam", "session", "credential", "secret", "token_", "chat", "conversation", "turn_",
			"transcript", "event"} {
			if strings.Contains(q.Name, private) {
				t.Errorf("a look may ask %s", q.Name)
			}
		}
		if q.About == "" || q.Words == "" || q.Params == "" {
			t.Errorf("%s says too little of itself: %+v", q.Name, q)
		}
		if slices.ContainsFunc(lookReads[:i], func(l modelpass.Question) bool { return l.Name == q.Name }) {
			t.Errorf("%s is listed twice", q.Name)
		}
	}
}

// A LOOK SPENDS A PART OF WHAT AN INVESTIGATION MAY, and never too little to answer.
// Mutation: give it the whole.
func TestALookSpendsAPartOfAnInvestigation(t *testing.T) {
	t.Parallel()
	if got := advisorLookBounds(nil); got != (modelpass.DeepBounds{Tokens: 500_000, Minutes: 10, Rounds: 40}) {
		t.Errorf("by default %+v, want a quarter of its tokens and half its minutes", got)
	}
	least := &config.Company{Advisor: config.Advisor{Deep: config.AdvisorDeep{Ceiling: config.MinAdvisorDeepTokens, Minutes: 1}}}
	if got := advisorLookBounds(least); got.Tokens != config.MinAdvisorDeepTokens || got.Minutes != 5 {
		t.Errorf("under the least an investigation may be given: %+v", got)
	}
}

// lookLog is an advisor log holding one finding, looked into or not, and the looks begun.
type lookLog struct {
	noticeLog
	row   advisordomain.FindingRow
	looks []advisordomain.RunRow
	err   error
}

func (l lookLog) Finding(context.Context, string, statelog.Freshness) (advisordomain.FindingRow, []advisordomain.HistoryRow, error) {
	return l.row, nil, nil
}

func (lookLog) Episodes(context.Context, string, statelog.Freshness) ([]advisordomain.FindingRow, error) {
	return nil, nil
}

func (l lookLog) Looks(context.Context, statelog.Freshness) ([]advisordomain.RunRow, error) {
	return l.looks, l.err
}

// askRow is an open finding whose fix is to ask, with look.
func askRow(t *testing.T, look *advisordomain.Look) advisordomain.FindingRow {
	t.Helper()
	body, err := json.Marshal(advisor.Observation{Finding: advisor.Finding{Class: advisor.ClassEngineError,
		Severity: advisor.SeverityCosts, Actor: advisor.ActorOwner, Title: "A server keeps failing",
		Subject: advisor.Subject{Kind: advisor.SubjectCompany},
		Fix: advisor.Fix{Kind: advisor.FixAskCrewlet, Options: []advisor.Option{}, Prompt: "Why does it keep failing?",
			Sentence: "Ask Crewlet to find out."}}})
	if err != nil {
		t.Fatal(err)
	}
	row := advisordomain.FindingRow{ID: "f-1", Class: string(advisor.ClassEngineError), State: advisordomain.StateOpen,
		OpenedAt: lookedAt, Body: body, Look: look}
	if look != nil {
		row.LookedAt = lookedAt.Add(time.Hour)
	}
	return row
}

// asAdministrator is ctx asking with an administrator's reads.
func asAdministrator(ctx context.Context) context.Context {
	return iam.WithPrincipal(ctx, advisorPrincipal())
}

// detailOf is the finding l holds as the page reads it.
func detailOf(t *testing.T, l lookLog) AdvisorFindingDetail {
	t.Helper()
	now := func() time.Time { return lookedAt.Add(2 * time.Hour) }
	got, err := Sources{Advisor: l, Now: now, FleetTime: fleettime.New(now, nil)}.advisorFinding(
		asAdministrator(t.Context()), FromMap(map[string]any{"id": "f-1"}))
	if err != nil {
		t.Fatal(err)
	}
	detail, ok := got.(AdvisorFindingDetail)
	if !ok {
		t.Fatalf("answered a %T", got)
	}
	return detail
}

// A FINDING SAYS WHAT ITS LOOK FOUND, AND ITS PRESSES START FROM IT: a question to Ask Crewlet
// names the look and never repeats its words, which a person would send as their own, and
// what reads as a bug in Crewlet is drafted as an issue first. Mutations: put the cause in
// the question; leave the bug's press as the question alone.
func TestAFindingsPressesStartFromItsLook(t *testing.T) {
	t.Parallel()
	plain := detailOf(t, lookLog{row: askRow(t, nil)})
	if plain.Look != nil || plain.Actions.Primary == nil || *plain.Actions.Primary.Question != "Why does it keep failing?" {
		t.Fatalf("one nobody looked into: %+v, look %+v", plain.Actions.Primary, plain.Look)
	}
	look := advisordomain.Look{Run: "run-1", Outcome: advisordomain.LookSetting, Cause: "The bucket is in another region.",
		Advice: "Set backup.bucket.region to its own.", Read: []string{"the engine's errors"}}
	got := detailOf(t, lookLog{row: askRow(t, &look)})
	if got.Look == nil || got.Look.Outcome != advisor.LookSetting || got.Look.Cause != look.Cause ||
		got.Look.Advice != look.Advice || !slices.Equal(got.Look.Read, look.Read) || !got.Look.At.Equal(lookedAt.Add(time.Hour)) {
		t.Fatalf("look = %+v, want it as it was kept", got.Look)
	}
	asked := got.Actions.Primary
	if asked == nil || asked.Kind != ActionAsk || !strings.HasPrefix(*asked.Question, "Why does it keep failing? ") ||
		!strings.Contains(*asked.Question, "The Advisor looked into this finding already") {
		t.Fatalf("its press is %+v, want the question told of the look", asked)
	}
	for _, words := range []string{look.Cause, look.Advice} {
		if strings.Contains(*asked.Question, words) {
			t.Errorf("the question holds the look's own words: %s", *asked.Question)
		}
	}
	look.Outcome, look.Advice = advisordomain.LookBug, ""
	bug := detailOf(t, lookLog{row: askRow(t, &look)}).Actions
	if bug.Primary == nil || bug.Primary.Kind != ActionFix || len(bug.Secondary) != 1 || bug.Secondary[0].Kind != ActionAsk {
		t.Errorf("a bug's presses are %+v and %+v, want the drafted issue and then the question", bug.Primary, bug.Secondary)
	}
	look.Outcome, look.Cause = advisordomain.LookUnclear, ""
	if got := detailOf(t, lookLog{row: askRow(t, &look)}); *got.Actions.Primary.Question != "Why does it keep failing?" ||
		got.Look == nil {
		t.Errorf("a look that found nothing changed the question to %q", *got.Actions.Primary.Question)
	}
}

// A FINDING SAYS IT IS BEING LOOKED INTO while a look begun for it has neither answered it nor
// ended, and for no longer than a run can go on: one whose holder stopped would say so for
// good. Mutations: forget the bound; go by the run's end alone.
func TestAFindingSaysItIsBeingLookedInto(t *testing.T) {
	t.Parallel()
	now := lookedAt.Add(2 * time.Hour)
	begun := func(ago time.Duration, status advisordomain.RunStatus, findings ...string) advisordomain.RunRow {
		return advisordomain.RunRow{ID: "run-1", Kind: advisordomain.RunKindLook, RequestedAt: now.Add(-ago), Status: status,
			Findings: findings}
	}
	answered := advisordomain.Look{Run: "run-1", Outcome: advisordomain.LookUnclear}
	before := advisordomain.Look{Run: "run-0", Outcome: advisordomain.LookUnclear}
	for name, c := range map[string]struct {
		run  advisordomain.RunRow
		look *advisordomain.Look
		want bool
	}{
		"one begun for it":                 {run: begun(time.Minute, "", "f-0", "f-1"), want: true},
		"one begun for others":             {run: begun(time.Minute, "", "f-0")},
		"one that ended":                   {run: begun(time.Minute, advisordomain.RunFailed, "f-1")},
		"one that answered it and goes on": {run: begun(time.Minute, "", "f-1"), look: &answered},
		"one after an earlier look":        {run: begun(time.Minute, "", "f-1"), look: &before, want: true},
		"one nobody ended":                 {run: begun(48*time.Hour, "", "f-1")},
	} {
		if got := detailOf(t, lookLog{row: askRow(t, c.look), looks: []advisordomain.RunRow{c.run}}).Looking; got != c.want {
			t.Errorf("%s: looking %t, want %t", name, got, c.want)
		}
	}
	_, err := Sources{Advisor: lookLog{row: askRow(t, nil), err: errors.New("the log is behind")}, Now: func() time.Time { return now },
		FleetTime: fleettime.New(func() time.Time { return now }, nil)}.advisorFinding(asAdministrator(t.Context()),
		FromMap(map[string]any{"id": "f-1"}))
	if !errors.Is(err, ErrUnavailable) {
		t.Errorf("with its looks unread it answered %v, want that this node could not read it", err)
	}
}
