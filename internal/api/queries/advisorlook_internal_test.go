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
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/nodelog"
	"github.com/crewlet/crewlet/internal/selfprofile"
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
// the last, and how what each is about stands now: the servers, the tool servers, the models.
// Each is one it may ask itself.
// Mutations: read from the last one's opening; ask for a read off its list; read the servers
// for a tool server's finding.
func TestALookStartsFromTheErrorsAndWhatChangedBefore(t *testing.T) {
	t.Parallel()
	alarm := func(kind advisor.SubjectKind) advisor.Lookable {
		f := lookable(advisor.ClassEngineAlarm, lookedAt)
		f.Subject.Kind = kind
		return f
	}
	waste := lookable(advisor.ClassWakeReasonWaste, lookedAt.Add(-3*time.Hour))
	names := func(findings ...advisor.Lookable) (out []string) {
		for _, r := range firstLookReads(findings) {
			out = append(out, r.Name)
			if !slices.ContainsFunc(lookReads, func(q modelpass.Question) bool { return q.Name == r.Name }) {
				t.Errorf("it starts from %s, which it may not ask", r.Name)
			}
		}
		return out
	}
	always := []string{"engine_errors", "changes"}
	for _, tc := range []struct {
		of   []advisor.Lookable
		want []string
	}{
		{[]advisor.Lookable{waste}, nil},
		{[]advisor.Lookable{alarm(advisor.SubjectAlarm), waste}, []string{"fleet"}},
		{[]advisor.Lookable{lookable(advisor.ClassEngineError, lookedAt)}, []string{"fleet"}},
		{[]advisor.Lookable{alarm(advisor.SubjectNode)}, []string{"fleet"}},
		{[]advisor.Lookable{alarm(advisor.SubjectToolServer)}, []string{"mcp_servers_status"}},
		{[]advisor.Lookable{alarm(advisor.SubjectModel)}, []string{"llm_entries"}},
		{[]advisor.Lookable{alarm(advisor.SubjectModel), alarm(advisor.SubjectToolServer), alarm(advisor.SubjectAlarm)},
			[]string{"fleet", "mcp_servers_status", "llm_entries"}},
	} {
		if got := names(tc.of...); !slices.Equal(got, slices.Concat(always, tc.want)) {
			t.Errorf("one into %+v starts from %v, want %v and %v", tc.of, got, always, tc.want)
		}
	}
	first := firstLookReads([]advisor.Lookable{alarm(advisor.SubjectAlarm), waste})
	if p := first[1].Params; p["since"] != "2030-01-08T09:00:00Z" || p["until"] != "2030-01-09T12:00:00Z" {
		t.Errorf("reads what changed over %v, want from a day before the first opened to the last", p)
	}
}

// NOBODY IS NAMED TO THE ADVISOR'S MODEL: not who signed a model or a tool server in, not the
// account it is signed in to, not a sign-in under way with its code, nor what an agent's held
// call would send, nor who a server's programs run as. What it is told of each beside those is whole, and the answer it was cut
// from is as it was, since a page may be reading it.
//
// Mutations: hand an answer over as it is; leave out one of the fields; cut the answer itself.
func TestTheAdvisorsModelIsToldOfNobody(t *testing.T) {
	t.Parallel()
	said := func(s string) *string { return &s }
	const name, account, code = "jane", "jane@example.com", "WXYZ-1234"
	servers := MCPStatusAnswer{Servers: []MCPServerRow{{Name: "linear", OAuth: &MCPOAuthView{ConnectedBy: said(name),
		Status: MCPOAuthRefreshFailed}}}, Approvals: []MCPApproval{{Args: map[string]any{"to": account}, AnsweredBy: name}}}
	models := ModelEntriesAnswer{Entries: []ModelEntry{{Key: "claude", DeviceSignIn: &ModelDevice{Code: code},
		SignIn: ModelSignIn{StoredBy: said(name), HostLogins: []ModelHostLogin{{Node: "data-0", State: "refused",
			Account: said(account)}}}}}}
	check := ModelCheck{Entry: "claude", By: name, Failure: "no answer"}
	programs := NodePrograms{Node: "data-0", Programs: machine.Programs{Programs: []machine.Program{
		{Name: "postgres", Of: machine.OfOther, User: name}, {Name: "claude", Of: machine.OfBox, Agent: "dana"}}}}
	for _, tc := range []struct {
		answer any
		// keeps is what the model needs of it.
		keeps []string
	}{
		{servers, []string{"linear", string(MCPOAuthRefreshFailed)}},
		{models, []string{"claude", "data-0", "refused"}},
		{check, []string{"claude", "no answer"}},
		{programs, []string{"data-0", "postgres", "dana"}},
	} {
		whole, err := json.Marshal(tc.answer)
		if err != nil {
			t.Fatal(err)
		}
		reads := advisorAsks{ask: func(context.Context, string, Params) (any, error) { return tc.answer, nil }}
		got, err := reads.Answer(t.Context(), "any", nil)
		if err != nil {
			t.Fatal(err)
		}
		handed, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		for _, private := range []string{name, account, code} {
			if strings.Contains(string(handed), private) {
				t.Errorf("%T names %q to the model: %s", tc.answer, private, handed)
			}
		}
		for _, kept := range tc.keeps {
			if !strings.Contains(string(handed), kept) {
				t.Errorf("%T lost %q: %s", tc.answer, kept, handed)
			}
		}
		if after, err := json.Marshal(tc.answer); err != nil || string(after) != string(whole) {
			t.Errorf("handing %T over changed it to %s (%v)", tc.answer, after, err)
		}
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
	row     advisordomain.FindingRow
	before  []advisordomain.FindingRow
	history []advisordomain.HistoryRow
	looks   []advisordomain.RunRow
	err     error
}

func (l lookLog) Finding(context.Context, string, statelog.Freshness) (advisordomain.FindingRow, []advisordomain.HistoryRow, error) {
	return l.row, l.history, nil
}

func (l lookLog) Episodes(context.Context, string, statelog.Freshness) ([]advisordomain.FindingRow, error) {
	return l.before, nil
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
	return iam.WithPrincipal(ctx, AdvisorPrincipal())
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

// askedLogs is every node's log, which keeps what was asked of it.
type askedLogs struct{ of []nodelog.Query }

func (l *askedLogs) NodePrograms(context.Context, string) (machine.Programs, error) {
	return machine.Programs{}, nil
}

func (l *askedLogs) NodeProfile(context.Context, string) (selfprofile.Profile, error) {
	return selfprofile.Profile{}, nil
}

func (l *askedLogs) NodeLog(_ context.Context, _ string, q nodelog.Query) (nodelog.Answer, error) {
	l.of = append(l.of, q)
	return nodelog.Answer{}, nil
}

// NOR DOES A SERVER'S LOG NAME ANYBODY TO IT: its question is for each line's sentences alone, so the
// node that logged them leaves out the rest, which says who did something. A person who asks the same
// is told all of it.
//
// Mutations: ask for the whole of a line, whoever reads it; keep it from a person; give it to whoever isn't known.
func TestTheAdvisorAsksForTheSentencesOfALog(t *testing.T) {
	t.Parallel()
	logs := &askedLogs{}
	s := Sources{NodeLooks: logs}
	params := map[string]any{"node": "data-0", "q": "disk"}
	asks := advisorAsks{ask: func(ctx context.Context, _ string, p Params) (any, error) { return s.nodeLog(ctx, p) }}
	if _, err := asks.Answer(t.Context(), "node_log", params); err != nil {
		t.Fatal(err)
	}
	person := iam.WithPrincipal(t.Context(), iam.Principal{Kind: iam.KindPerson, Grants: []iam.Grant{iam.GrantAdmin}})
	if _, err := s.nodeLog(person, FromMap(params)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.nodeLog(t.Context(), FromMap(params)); err != nil {
		t.Fatal(err)
	}
	if want := []nodelog.Query{{Words: "disk", Sentences: true}, {Words: "disk"}, {Words: "disk", Sentences: true}}; !slices.Equal(logs.of, want) {
		t.Errorf("the Advisor, a person and then nobody known asked %+v, want %+v", logs.of, want)
	}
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
		got.Look.Advice != look.Advice || !slices.Equal(got.Look.Read, look.Read) || !got.Look.At.Equal(lookedAt.Add(time.Hour)) ||
		got.Look.Run != look.Run {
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

// A FINDING SAYS WHAT THE ADVISOR DID BY ITSELF AND WHAT BECAME OF EACH REQUEST: one with no
// answer is under way while a look is, and once none is nobody knows whether it was done; a
// refused one says why. Mutations: say every one was done; say one is still under way after
// its look ended; leave out the refusal's name.
func TestAFindingSaysWhatTheAdvisorDidByItself(t *testing.T) {
	t.Parallel()
	under := []advisordomain.RunRow{{ID: "run-1", Kind: advisordomain.RunKindLook, RequestedAt: lookedAt.Add(119 * time.Minute),
		Findings: []string{"f-1"}}}
	did := advisordomain.Act{Episode: "f-1", Run: "run-1", N: 1, Did: "Tested MCP server linear", Method: "POST",
		Path: "/mcp-servers/linear/check"}
	for name, c := range map[string]struct {
		status  int
		code    string
		looks   []advisordomain.RunRow
		want    AdvisorActResult
		refusal string
	}{
		"no answer yet":              {looks: under, want: AdvisorActSent},
		"no answer, and no look":     {want: AdvisorActUnanswered},
		"no answer ever":             {code: advisor.ActUnanswered, looks: under, want: AdvisorActUnanswered},
		"never sent":                 {code: advisor.ActNotSent, want: AdvisorActNotSent},
		"done":                       {status: 202, want: AdvisorActTaken},
		"refused":                    {status: 409, code: "conflict", want: AdvisorActRefused, refusal: "conflict"},
		"refused with nothing named": {status: 502, want: AdvisorActRefused},
	} {
		act := did
		act.Status, act.Code = c.status, c.code
		got := detailOf(t, lookLog{row: askRow(t, nil), looks: c.looks, history: []advisordomain.HistoryRow{
			{At: lookedAt, Event: advisordomain.EventOpened, ByKind: iam.ActorSystem, ByName: "engine"},
			{At: lookedAt, Event: advisordomain.EventActed, ByKind: iam.ActorSystem, ByName: "advisor", Act: &act}}}).History
		if len(got) != 2 || got[0].Act != nil || got[1].Act == nil {
			t.Fatalf("%s: the history is %+v, want what it did on its own line alone", name, got)
		}
		var refusal string
		if a := got[1].Act; a.Refusal != nil {
			refusal = *a.Refusal
		}
		if a := got[1].Act; a.Run != did.Run || a.Did != did.Did || a.Method != did.Method || a.Path != did.Path ||
			a.Result != c.want || refusal != c.refusal {
			t.Errorf("%s: %+v (refusal %q), want it %s and %q", name, a, refusal, c.want, c.refusal)
		}
	}
}

// A CHANGE THAT DID NOT CLEAR A FINDING IS SAID WHILE IT IS OPEN, and no longer once a newer one
// is applied: the time it is said with is then the newer one's, which nobody has judged yet.
// Mutation: say it in every state.
func TestAChangeThatDidNotHelpIsSaidWhileItsFindingIsOpen(t *testing.T) {
	t.Parallel()
	for state, want := range map[advisordomain.State]bool{advisordomain.StateOpen: true, advisordomain.StateApplied: false,
		advisordomain.StateResolved: false} {
		row := askRow(t, nil)
		row.State, row.AppliedFix, row.IneffectiveFix, row.AppliedAt = state, "4b1c", "3f2a", lookedAt
		got := detailOf(t, lookLog{row: row}).Ineffective
		if (got != nil) != want {
			t.Errorf("%s: it answered %+v, want something said: %t", state, got, want)
		}
		if got != nil && (got.FixDigest != "3f2a" || !got.AppliedAt.Equal(lookedAt)) {
			t.Errorf("%s: it answered %+v, want the fix that did not help and when it was applied", state, got)
		}
	}
}

// WHOSE DOING ENDED A FINDING IS SAID: the Advisor's own, while it is checked and once it is
// found gone, and a person's change is never put down to it, nor one of its own that did not
// help to them. Mutations: call every applied one the Advisor's; go on saying so of a finding
// that came back.
func TestAFindingSaysWhoseDoingEndedIt(t *testing.T) {
	t.Parallel()
	const person = "3f2a"
	for name, c := range map[string]struct {
		row          advisordomain.FindingRow
		alone, again bool
	}{
		"the Advisor's, being checked": {row: advisordomain.FindingRow{State: advisordomain.StateApplied, AppliedFix: advisordomain.FixByLook}, alone: true},
		"the Advisor's, found gone": {row: advisordomain.FindingRow{State: advisordomain.StateResolved, AppliedFix: advisordomain.FixByLook,
			CloseReason: advisordomain.ReasonFixedByThis}, alone: true},
		"the Advisor's, that came back": {row: advisordomain.FindingRow{State: advisordomain.StateOpen, AppliedFix: advisordomain.FixByLook,
			IneffectiveFix: advisordomain.FixByLook}, again: true},
		"a person's, being checked": {row: advisordomain.FindingRow{State: advisordomain.StateApplied, AppliedFix: person}},
		"a person's, after its own": {row: advisordomain.FindingRow{State: advisordomain.StateApplied, AppliedFix: person,
			IneffectiveFix: advisordomain.FixByLook}},
		"the Advisor's again, after it came back": {row: advisordomain.FindingRow{State: advisordomain.StateApplied,
			AppliedFix: advisordomain.FixByLook, IneffectiveFix: advisordomain.FixByLook}, alone: true},
		"a person's, that did not help": {row: advisordomain.FindingRow{State: advisordomain.StateOpen, AppliedFix: person,
			IneffectiveFix: person}},
		"dismissed since": {row: advisordomain.FindingRow{State: advisordomain.StateDismissed, AppliedFix: advisordomain.FixByLook,
			CloseReason: advisordomain.ReasonDismissedKnown}},
	} {
		row, before := askRow(t, nil), c.row
		row.State, row.AppliedFix, row.IneffectiveFix, row.CloseReason = c.row.State, c.row.AppliedFix, c.row.IneffectiveFix, c.row.CloseReason
		before.ID = "f-0"
		got := detailOf(t, lookLog{row: row, before: []advisordomain.FindingRow{before}})
		if got.Alone != c.alone || (got.Ineffective != nil && got.Ineffective.Alone) != c.again {
			t.Errorf("%s: alone %t, what did not help %+v; want %t and its own: %t", name, got.Alone, got.Ineffective, c.alone, c.again)
		}
		if len(got.Episodes) != 1 || got.Episodes[0].Alone != c.alone {
			t.Errorf("%s, as an earlier episode: %+v, want alone %t", name, got.Episodes, c.alone)
		}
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

// THE DASHBOARD SAYS "THE ADVISOR" where a test or a retry was its own doing: the audit, the
// event list and a tool server's page read the login the engine records it under. A login
// renamed on one side alone would print a name no reader has seen.
func TestTheDashboardKnowsTheAdvisorsLogin(t *testing.T) {
	t.Parallel()
	login, err := clientsource.Scalar(clientsource.Tree(t), "ADVISOR_LOGIN")
	if err != nil {
		t.Fatal(err)
	}
	if by := iam.ActorFor(AdvisorPrincipal()); login != by.Name || login != by.OperatorID {
		t.Errorf("the dashboard reads the Advisor as %q and the engine records %q through %q: change ADVISOR_LOGIN in "+
			"contract/identity.ts", login, by.Name, by.OperatorID)
	}
}
