package advisor_test

import (
	"go/build"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/codehost"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

// kindOf names owner a person, ghost no seat, and every other handle an agent.
func kindOf(handle string) advisor.SeatKind {
	switch handle {
	case "owner":
		return advisor.SeatPerson
	case "ghost":
		return advisor.SeatUnknown
	}
	return advisor.SeatAgent
}

func named(handle string, told, woken int) worklet.NamedWithoutAsk {
	return worklet.NamedWithoutAsk{Handle: handle, Told: told, Woken: woken,
		Comments: []string{"c-1"}, WokenComments: []string{"c-1"}}
}

// requested is a seat agents' words asked something of n times without an ask,
// each also a mention of it.
func requested(handle string, n int) worklet.NamedWithoutAsk {
	return worklet.NamedWithoutAsk{Handle: handle, Told: n, Asked: n, Requested: n,
		Comments: []string{"c-1"}, RequestedComments: []string{"c-1"}}
}

// EACH DETECTOR FIRES AT ITS THRESHOLD AND IS SILENT ONE BELOW IT, so a
// threshold moved by accident is a red case rather than a quieter screen.
func TestEachDetectorFiresAtItsThresholdAndNotBelow(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		work worklet.WorkPatterns
		want []advisor.Class
	}{
		"5 wakes in 500 agent comments": {worklet.WorkPatterns{AgentComments: 500,
			Named: []worklet.NamedWithoutAsk{named("pm", 3, 3), named("qa", 2, 2)}},
			[]advisor.Class{advisor.ClassAgentMentionsWithoutAsk}},
		"4 wakes": {worklet.WorkPatterns{AgentComments: 10,
			Named: []worklet.NamedWithoutAsk{named("pm", 4, 4)}}, nil},
		"5 wakes in 501 agent comments": {worklet.WorkPatterns{AgentComments: 501,
			Named: []worklet.NamedWithoutAsk{named("pm", 5, 5)}}, nil},
		"5 references that woke nobody": {worklet.WorkPatterns{AgentComments: 5,
			Named: []worklet.NamedWithoutAsk{named("pm", 5, 0)}}, nil},
		"5 hand-offs that said they ask": {worklet.WorkPatterns{AgentComments: 5,
			Named: []worklet.NamedWithoutAsk{{Handle: "pm", Told: 5, Asked: 5}}}, nil},
		"a removed seat named 5 times": {worklet.WorkPatterns{AgentComments: 5,
			Named: []worklet.NamedWithoutAsk{named("ghost", 5, 5)}}, nil},
		"a person asked 5 times without an ask": {worklet.WorkPatterns{AgentComments: 5,
			Named: []worklet.NamedWithoutAsk{requested("owner", 5)}},
			[]advisor.Class{advisor.ClassPersonRequestsWithoutAsk}},
		"a person asked 4 times without an ask": {worklet.WorkPatterns{AgentComments: 4,
			Named: []worklet.NamedWithoutAsk{requested("owner", 4)}}, nil},
		// AN INFORMING MENTION IS NO REQUEST, however often, by the comment
		// tool's own rule (worklet.RequestedWithoutAsk).
		"a person named 9 times in words that ask nothing": {worklet.WorkPatterns{AgentComments: 9,
			Named: []worklet.NamedWithoutAsk{named("owner", 9, 0)}}, nil},
		"3 overtaken of 60 answers": {worklet.WorkPatterns{Answers: 60, Superseded: 1, Moot: 2},
			[]advisor.Class{advisor.ClassAskOvertaken}},
		"3 overtaken of 61 answers": {worklet.WorkPatterns{Answers: 61, Superseded: 1, Moot: 2}, nil},
		"2 overtaken of 2 answers":  {worklet.WorkPatterns{Answers: 2, Moot: 2}, nil},
		"one idle review": {worklet.WorkPatterns{IdleReviews: []worklet.IdleReview{{Key: "W-1", Holder: "qa"}}},
			[]advisor.Class{advisor.ClassReviewIdle}},
		"no idle review": {worklet.WorkPatterns{IdleReviews: []worklet.IdleReview{}}, nil},
		"350 notices, 87 put to the person": {worklet.WorkPatterns{Notices: []worklet.NoticeLoad{
			{Handle: "owner", Notices: 350, Addressed: 87}}}, []advisor.Class{advisor.ClassNoticeLoad}},
		"349 notices": {worklet.WorkPatterns{Notices: []worklet.NoticeLoad{
			{Handle: "owner", Notices: 349, Addressed: 0}}}, nil},
		"400 notices, a quarter put to the person": {worklet.WorkPatterns{Notices: []worklet.NoticeLoad{
			{Handle: "owner", Notices: 400, Addressed: 100}}}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var got []advisor.Class
			for _, f := range advisor.Detect(advisor.Evidence{Work: tc.work}, kindOf) {
				got = append(got, f.Class)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("raised %v, want %v", got, tc.want)
			}
		})
	}
}

// started is one ledger row of a seat's started turns under wake with outcome.
func started(seat, wake, outcome string, turns int64) usage.TurnLedgerRow {
	return usage.TurnLedgerRow{AgentID: "id-" + seat, Handle: seat, Wake: wake,
		Disposition: "started", Outcome: outcome, Turns: turns}
}

// absorbed is a seat's wakes a completed turn had already read past.
func absorbed(seat string, wakes int64) usage.TurnLedgerRow {
	return usage.TurnLedgerRow{AgentID: "id-" + seat, Handle: seat, Wake: "work_item:comment",
		Disposition: "absorbed", Turns: wakes}
}

// spent is a seat's started turn that spent in input and out output tokens.
func spent(seat string, in, out int64) usage.TurnLedgerRow {
	r := started(seat, "chat:message", "moved", 1)
	r.Input, r.Output = in, out
	return r
}

// EACH LEDGER DETECTOR FIRES AT ITS THRESHOLD AND IS SILENT ONE BELOW IT, and a
// wake that was held, never started, counts toward none.
func TestEachLedgerDetectorFiresAtItsThresholdAndNotBelow(t *testing.T) {
	t.Parallel()
	const pickup = "work_item:pickup"
	held := usage.TurnLedgerRow{AgentID: "id-app", Handle: "app", Wake: pickup, Disposition: "held", Turns: 500}
	for name, tc := range map[string]struct {
		ledger []usage.TurnLedgerRow
		want   []advisor.Class
	}{
		"5 of 20 turns did nothing": {[]usage.TurnLedgerRow{started("app", "chat:message", "nothing", 5),
			started("app", "chat:message", "moved", 15)}, []advisor.Class{advisor.ClassNoopShare}},
		"4 of 20 turns did nothing": {[]usage.TurnLedgerRow{started("app", "chat:message", "nothing", 4),
			started("app", "chat:message", "moved", 16)}, nil},
		"19 turns, all nothing": {[]usage.TurnLedgerRow{started("app", "chat:message", "nothing", 19), held}, nil},
		"2 of 10 pickups said words": {[]usage.TurnLedgerRow{started("app", pickup, "words", 1),
			started("qa", pickup, "words", 1), started("qa", pickup, "moved", 8)},
			[]advisor.Class{advisor.ClassPickupStillWaiting}},
		"1 of 10 pickups said words": {[]usage.TurnLedgerRow{started("app", pickup, "words", 1),
			started("qa", pickup, "moved", 9)}, nil},
		"2 of 10 pickups said words, one a hand-back": {[]usage.TurnLedgerRow{
			started("app", "work_item:dead_wait", "words", 1), started("qa", pickup, "words", 1),
			started("qa", pickup, "moved", 8)}, []advisor.Class{advisor.ClassPickupStillWaiting}},
		"9 pickups, all words":     {[]usage.TurnLedgerRow{started("app", pickup, "words", 9), held}, nil},
		"words under another wake": {[]usage.TurnLedgerRow{started("app", "chat:message", "words", 10)}, nil},
		"10 of 50 wakes already read": {[]usage.TurnLedgerRow{started("qa", "chat:message", "moved", 40),
			absorbed("qa", 10)}, []advisor.Class{advisor.ClassRedeliveredSeen}},
		"10 of 51 wakes already read": {[]usage.TurnLedgerRow{started("qa", "chat:message", "moved", 41),
			absorbed("qa", 10)}, nil},
		"9 wakes already read, all of them": {[]usage.TurnLedgerRow{absorbed("qa", 9)}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var got []advisor.Class
			for _, f := range advisor.Detect(advisor.Evidence{Ledger: tc.ledger}, kindOf) {
				got = append(got, f.Class)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("raised %v, want %v", got, tc.want)
			}
		})
	}
}

// A HEALTHY WEEK'S LEDGER RAISES NOTHING: agents that mostly move work, pickups
// that move what they pick up, modest auxiliary spend, and an SRE seat whose
// schedules fire 48 times a day and find nothing, which is the schedule working.
func TestAHealthyLedgerRaisesNothing(t *testing.T) {
	t.Parallel()
	const pickup = "work_item:pickup"
	healthy := []usage.TurnLedgerRow{
		started("pm", "chat:message", "moved", 40), started("pm", "chat:message", "words", 15),
		started("pm", "chat:message", "nothing", 5),
		started("app", pickup, "moved", 25), started("app", pickup, "words", 4),
		started("app", pickup, "nothing", 1),
		started("sre", "schedule:health-check", "nothing", 336), started("sre", "chat:message", "moved", 6),
		absorbed("pm", 3),
		spent("backend", 2_000_000, 200_000),
	}
	if got := advisor.Detect(advisor.Evidence{Ledger: healthy}, kindOf); len(got) != 0 {
		t.Errorf("a healthy week raised %v", got)
	}
}

// A LEDGER FINDING NAMES ITS SEAT by the handle the ledger carries, and by the
// seat's id when the ledger carries none, so no finding is about nobody.
func TestALedgerFindingNamesItsSeat(t *testing.T) {
	t.Parallel()
	unnamed, gone := started("", "chat:message", "moved", 10), absorbed("", 10)
	unnamed.AgentID, gone.AgentID = "id-gone", "id-gone"
	found := advisor.Detect(advisor.Evidence{Ledger: []usage.TurnLedgerRow{
		started("app", "chat:message", "moved", 10), absorbed("app", 10), unnamed, gone}}, kindOf)
	var seats []string
	for _, f := range found {
		seats = append(seats, f.Subject.Seat)
	}
	if !slices.Equal(seats, []string{"app", "id-gone"}) {
		t.Errorf("the ledger findings name %v, want app and the unnamed seat's id", seats)
	}
}

// THE BACKUP FINDING IS THE OWNER'S AND BLOCKS, while the backup alarm stands
// and only then; it is a step taken on the dashboard's Backups page, with
// nothing to send, and its sentence names no command.
func TestTheBackupFindingBlocksWhileTheBackupAlarmStands(t *testing.T) {
	t.Parallel()
	if got := advisor.Detect(advisor.Evidence{}, kindOf); len(got) != 0 {
		t.Fatalf("no standing alarm raised %v", got)
	}
	got := advisor.Detect(advisor.Evidence{Backup: advisor.Backup{Standing: true, Logs: 12}}, kindOf)
	if len(got) != 1 {
		t.Fatalf("a standing backup alarm raised %d findings, want 1", len(got))
	}
	f := got[0]
	if f.Class != advisor.ClassNoVerifiedBackup || f.Severity != advisor.SeverityBlocks ||
		f.Actor != advisor.ActorOwner || f.Fix.Kind != advisor.FixOpenPage ||
		f.Fix.Page != advisor.PageBackups || len(f.Fix.Options) != 0 || f.Fix.Sentence == "" {
		t.Errorf("the backup finding is %+v, want the owner's, blocking, taken on the backups page", f)
	}
	if strings.Contains(f.Fix.Sentence, "`") || strings.Contains(f.Fix.Sentence, "crewlet ") {
		t.Errorf("the backup finding sends a person to a command: %q", f.Fix.Sentence)
	}
	if len(f.Evidence) != 1 || f.Evidence[0] != (advisor.Fact{Key: "logs", Value: 12}) {
		t.Errorf("the backup finding's evidence is %v, want logs=12", f.Evidence)
	}
}

// AN EVIDENCE FINDING IS THE ENGINE'S, never the owner's to-do: it offers no
// change to send, and names at most five records behind it.
func TestAnEvidenceFindingIsTheEnginesAndOffersNothingToSend(t *testing.T) {
	t.Parallel()
	many := make([]string, 9)
	for i := range many {
		many[i] = "c-" + strconv.Itoa(i)
	}
	work := worklet.WorkPatterns{AgentComments: 9, Answers: 3, Moot: 3, Overtaken: many[:5],
		Named: []worklet.NamedWithoutAsk{{Handle: "pm", Told: 9, Woken: 9, WokenComments: many[:5]},
			{Handle: "qa", Told: 4, Woken: 4, WokenComments: many[5:]},
			{Handle: "owner", Told: 6, Requested: 6, Comments: many[:5], RequestedComments: many[:5]}},
		IdleReviews: []worklet.IdleReview{{Task: "t-1", Key: "W-1", Holder: "qa"}},
		Notices:     []worklet.NoticeLoad{{Handle: "owner", Notices: 400}}}
	ledger := []usage.TurnLedgerRow{started("app", "work_item:pickup", "words", 10),
		started("app", "work_item:pickup", "nothing", 10), spent("app", 500_000, 500_000), absorbed("app", 10)}
	found := advisor.Detect(advisor.Evidence{Work: work, Ledger: ledger}, kindOf)
	// Every class but the owner's (approval.rubber_stamp, integration.inbound_silent
	// and the open work's two), each held on its own.
	if len(found) != len(advisor.WorkClasses())-4+len(advisor.LedgerClasses()) {
		t.Fatalf("raised %d findings, want one per engine class the work patterns and the ledger raise", len(found))
	}
	// A COUNT NAMES NO RECORD: these classes read totals, not rows to open.
	counts := append([]advisor.Class{advisor.ClassNoticeLoad}, advisor.LedgerClasses()...)
	for _, f := range found {
		if f.Actor != advisor.ActorEngine || f.Source != advisor.SourceEvidence ||
			f.Fix.Kind != advisor.FixNone || len(f.Fix.Options) != 0 {
			t.Errorf("%s is %s from %s with a %s fix of %d options, want the engine's, "+
				"from evidence, with nothing to send", f.Class, f.Actor, f.Source, f.Fix.Kind, len(f.Fix.Options))
		}
		if len(f.Records) > worklet.MaxPatternExamples ||
			len(f.Records) == 0 != slices.Contains(counts, f.Class) {
			t.Errorf("%s names %d records, want 1 to %d, or none for a count", f.Class, len(f.Records),
				worklet.MaxPatternExamples)
		}
		if f.Title == "" || f.Why == "" || f.Fix.Sentence == "" || len(f.Evidence) == 0 {
			t.Errorf("%s has no words or no evidence: %+v", f.Class, f)
		}
	}
}

// NO DETECTOR CALLS A MODEL: a finding is a fixed reading of records, and a
// model choosing one would let words in a comment steer what the owner is told.
func TestNoDetectorCallsAModel(t *testing.T) {
	t.Parallel()
	pkg, err := build.ImportDir(".", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, imp := range pkg.Imports {
		for _, banned := range []string{"internal/providers", "internal/assistant", "internal/agent"} {
			if strings.Contains(imp, banned) {
				t.Errorf("internal/advisor imports %s: a detector reads records and calls no model", imp)
			}
		}
	}
}

// THE ENGINE'S PATTERNS SIT BESIDE THE DOCUMENT'S FINDINGS, a seat named as
// the chart names it, and the document's own findings unchanged.
func TestReadWithEvidenceAddsTheEnginesPatternsToTheDocuments(t *testing.T) {
	t.Parallel()
	c := liveShape(t)
	in := advisor.Inputs{Company: c, Revision: "rev-1", Integrations: []integration.State{}}
	static := advisor.Read(in)
	work := worklet.WorkPatterns{AgentComments: 20,
		Named: []worklet.NamedWithoutAsk{named("pm", 6, 6), requested("owner", 5)}}
	got := advisor.ReadWithEvidence(in, advisor.Evidence{Work: work})
	var engine []string
	for _, f := range got.Findings {
		if f.Actor == advisor.ActorEngine {
			engine = append(engine, string(f.Class)+":"+f.Subject.Name)
		}
	}
	slices.Sort(engine)
	want := []string{"person.requests_without_ask:Owner", "wake.agent_mentions_without_ask:"}
	if !slices.Equal(engine, want) {
		t.Errorf("engine findings %v, want %v", engine, want)
	}
	if len(got.Findings) != len(static.Findings)+len(want) || got.Revision != "rev-1" {
		t.Errorf("%d findings at %s, want the document's %d and %d more at rev-1",
			len(got.Findings), got.Revision, len(static.Findings), len(want))
	}
}

// THE TRACKER READ COVERS THE WEEK BEFORE NOW and calls a review idle after a
// day untouched, over every agent seat and no person.
func TestThePatternsWindowIsAWeekAndAReviewIsIdleAfterADay(t *testing.T) {
	t.Parallel()
	now := time.Date(2030, 1, 9, 12, 0, 0, 0, time.UTC)
	q := advisor.PatternsWindow(now, liveShape(t))
	if !q.Until.Equal(now) || !q.Since.Equal(now.Add(-7*24*time.Hour)) ||
		!q.QuietSince.Equal(now.Add(-24*time.Hour)) {
		t.Errorf("the window is %s to %s, quiet since %s; want the week before %s and a day", q.Since,
			q.Until, q.QuietSince, now)
	}
	if !slices.Equal(q.Reviewers, []string{"pm", "designer", "app", "backend", "qa", "sre"}) {
		t.Errorf("the reviewers are %v, want every agent seat in the chart's order", q.Reviewers)
	}
	if !slices.Equal(q.People, []string{"owner"}) {
		t.Errorf("the notice loads read are %v, want every person and no agent", q.People)
	}
}

// A SOURCE THE CALLER COULD NOT READ RAISES NOTHING AND IS NAMED: what would
// have fired stays silent, and the answer says the list may be short.
func TestAnUnreadSourceRaisesNothingAndIsNamed(t *testing.T) {
	t.Parallel()
	firing := advisor.Evidence{Work: worklet.WorkPatterns{Answers: 4, Moot: 4, Overtaken: []string{"c-1"}},
		Ledger: []usage.TurnLedgerRow{started("app", "lead_fallback", "nothing", 60)},
		Backup: advisor.Backup{Standing: true}}
	classes := []advisor.Class{advisor.ClassAskOvertaken, advisor.ClassWakeReasonWaste, advisor.ClassNoVerifiedBackup}
	in := advisor.Inputs{Company: liveShape(t), Revision: "rev-1", Integrations: []integration.State{}}
	read := advisor.ReadWithEvidence(in, firing)
	if !slices.Equal(read.Unread, []string{}) {
		t.Fatalf("with every source read, unread %v", read.Unread)
	}
	for _, c := range classes {
		if !hasClass(read, c) {
			t.Fatalf("with every source read, %s did not fire: %v", c, read.Findings)
		}
	}
	blind := firing
	blind.WorkUnread, blind.LedgerUnread, blind.AlarmsUnread = true, true, true
	answer := advisor.ReadWithEvidence(in, blind)
	if slices.ContainsFunc(classes, func(c advisor.Class) bool { return hasClass(answer, c) }) {
		t.Errorf("an unread source still raised its classes: %v", answer.Findings)
	}
	if !slices.Equal(answer.Unread, []string{advisor.UnreadWork, advisor.UnreadLedger, advisor.UnreadAlarms}) {
		t.Errorf("unread %v, want work, the ledger and alarms named", answer.Unread)
	}
}

func hasClass(a advisor.Answer, class advisor.Class) bool {
	return slices.ContainsFunc(a.Findings, func(f advisor.Finding) bool { return f.Class == class })
}

// ONE SERVER THAT HAS SAID NOTHING HIDES NO OTHER'S WORD AND CLOSES NOTHING: what the rest
// said opens and refreshes the findings of the classes that go by it, and one no reading
// shows any more stays open until the silent server has spoken, when it closes. Each such
// class says who it waits for. A class that goes by no such word closes as ever.
//
// Mutations: close on a silence; hold every class.
func TestASilentServerHidesNoOtherAndClosesNothing(t *testing.T) {
	t.Parallel()
	in := advisor.Inputs{Company: company(t, stallShape), Revision: "r1", Integrations: []integration.State{}}
	loud := advisor.Evidence{Until: monday,
		Own: advisor.OwnBackups{Unproven: []advisor.UnprovenBackups{{Node: "data-1", Failed: 2}},
			Uncopied: []advisor.UncopiedBackups{{Node: "data-1", Since: monday.Add(-48 * time.Hour)}}, Beside: []string{"data-1", "data-2"}},
		Errors: []advisor.EngineError{{Name: "backup_failed", Lines: 9, Nodes: 1}},
		Gone:   []advisor.GoneNode{{Node: "data-9", Silent: 26 * time.Hour, Member: true}}}
	waits := []advisor.Class{advisor.ClassBackupNotOffsite, advisor.ClassBackupUncopied, advisor.ClassBackupUnproven,
		advisor.ClassEngineError}
	var stored []advisor.Stored
	for _, f := range advisor.ReadWithEvidence(in, loud).Findings {
		if slices.Contains(waits, f.Class) || f.Class == advisor.ClassRemovalUnfinished {
			stored = append(stored, storedAs(t, observed(f), advisor.StateOpen))
		}
	}
	if len(stored) != len(waits)+1 {
		t.Fatalf("premise: %d findings of the %d classes", len(stored), len(waits)+1)
	}
	// NOBODY SAYS ANY OF IT NOW, one of them because it has not spoken.
	quiet := advisor.Evidence{Until: monday, Own: advisor.OwnBackups{Silent: []string{"data-1"}},
		ErrorsSilent: []string{"data-1", "seats-2"},
		Errors:       []advisor.EngineError{{Name: "code_repos_not_applied", Lines: 5, Nodes: 1}}}
	closed := func(a advisor.Answer) (out []advisor.Class) {
		r := evidenceRun()
		r.Cuts = a.Partial
		for _, s := range advisor.Reconcile(stored, nil, r) {
			if s.Step == advisor.StepClose {
				out = append(out, s.Stored.Observation.Finding.Class)
			}
		}
		slices.Sort(out)
		return out
	}
	a := advisor.ReadWithEvidence(in, quiet)
	if !hasClass(a, advisor.ClassEngineError) {
		t.Error("while one server is silent the error another keeps logging is not found")
	}
	if got := closed(a); !slices.Equal(got, []advisor.Class{advisor.ClassRemovalUnfinished}) {
		t.Errorf("while one server is silent the run closes %q, want the removed server's alone", got)
	}
	for _, class := range waits {
		if !slices.ContainsFunc(a.Silent, func(s advisor.Silence) bool {
			return s.Class == class && strings.Contains(s.Reason, "data-1")
		}) {
			t.Errorf("%s says nothing of the server it waits for: %+v", class, a.Silent)
		}
	}
	quiet.Own.Silent, quiet.ErrorsSilent = nil, nil
	if got := closed(advisor.ReadWithEvidence(in, quiet)); len(got) != len(waits)+1 {
		t.Errorf("once every server has spoken the run closes %q, want all of them", got)
	}
}

// A PERSON WHO TAKES ONE AGENT'S RECOMMENDATION NEARLY EVERY TIME is told so,
// as the owner's call: the fix is a draft Ask Crewlet writes for review, never
// a change, and below the threshold nothing is said.
// ONE FINDING PER AGENT, naming every person who takes its recommendation:
// two people stamping one agent are one row, and one person stamping two
// agents is a row for each, so no two findings share their row's key.
func TestARubberStampIsOneFindingPerAgent(t *testing.T) {
	t.Parallel()
	work := worklet.WorkPatterns{Decisions: []worklet.DecisionTally{
		{Person: "admin2", Asker: "pm", Decided: 22, Recommended: 21},
		{Person: "owner", Asker: "cto", Decided: 20, Recommended: 20},
		{Person: "owner", Asker: "pm", Decided: 20, Recommended: 18},
	}}
	found := advisor.Detect(advisor.Evidence{Work: work}, kindOf)
	if len(found) != 2 {
		t.Fatalf("raised %d findings, want one for cto and one for pm: %+v", len(found), found)
	}
	bySeat := map[string]advisor.Finding{}
	for _, f := range found {
		bySeat[f.Subject.Seat] = f
	}
	pm := bySeat["pm"]
	if !strings.Contains(pm.Item, "admin2 and owner") || !strings.Contains(pm.Item, "39 of 42") {
		t.Errorf("pm's finding says %q, want both people and their 39 of 42", pm.Item)
	}
	if bySeat["cto"].Item == "" || strings.Contains(bySeat["cto"].Item, "admin2") {
		t.Errorf("cto's finding = %+v, want owner's alone", bySeat["cto"])
	}
	if pm.Title != bySeat["cto"].Title || pm.Why != bySeat["cto"].Why {
		t.Errorf("the two say different things: %q / %q", pm.Title, bySeat["cto"].Title)
	}
}

func TestDecisionsTakenAsRecommendedAreTheOwnersToWeigh(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                 string
		decided, recommended int
		want                 bool
	}{
		{"nine in ten of twenty", 20, 18, true},
		{"every one of thirty", 30, 30, true},
		{"too few to say", 19, 19, false},
		{"often declined", 20, 17, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			work := worklet.WorkPatterns{Decisions: []worklet.DecisionTally{
				{Person: "owner", Asker: "pm", Decided: tc.decided, Recommended: tc.recommended}}}
			found := advisor.Detect(advisor.Evidence{Work: work}, kindOf)
			if (len(found) == 1) != tc.want || len(found) > 1 {
				t.Fatalf("raised %+v, want a finding %v", found, tc.want)
			}
			if !tc.want {
				return
			}
			f := found[0]
			if f.Class != advisor.ClassApprovalRubberStamp || f.Actor != advisor.ActorOwner ||
				f.Severity != advisor.SeverityNote || f.Subject.Seat != "pm" ||
				f.Fix.Kind != advisor.FixAskCrewlet || len(f.Fix.Options) != 0 {
				t.Errorf("finding = %+v, want the owner's note about pm with a draft to review", f)
			}
			for _, want := range []string{"owner", "pm", strconv.Itoa(tc.decided), "Show me the change"} {
				if !strings.Contains(f.Fix.Prompt, want) {
					t.Errorf("the draft's prompt %q does not say %q", f.Fix.Prompt, want)
				}
			}
		})
	}
}

// A SEAT THE ENGINE PAUSED FOR A FAILURE IS THE OWNER'S TO FIX: one blocking
// finding per failure kind, naming every agent it holds, with that kind's fix;
// a kind this build does not know raises nothing, and an unread store nothing.
func TestASeatPausedForAFailureIsOneFindingPerKind(t *testing.T) {
	t.Parallel()
	ev := advisor.Evidence{Paused: []advisor.PausedSeat{
		{Handle: "ops", Name: "Ops", Failure: "sandbox_configuration"},
		{Handle: "app", Name: "App", Failure: "sandbox_configuration"},
		{Handle: "pm", Name: "PM", Failure: "models_refused"},
		{Handle: "qa", Name: "QA", Failure: "a_later_kind"},
		{Handle: "dev", Name: "Dev", Failure: "sign_in_address"},
	}}
	found := advisor.Detect(ev, kindOf)
	byClass := map[advisor.Class]advisor.Finding{}
	for _, f := range found {
		byClass[f.Class] = f
	}
	if len(found) != 3 {
		t.Fatalf("raised %+v, want one finding for the sandbox, one for the models and one for the address", found)
	}
	box := byClass[advisor.ClassSandboxUnstartable]
	if box.Severity != advisor.SeverityBlocks || box.Actor != advisor.ActorOwner ||
		box.Subject.Kind != advisor.SubjectCompany || !slices.Equal(box.Names, []string{"App", "Ops"}) ||
		box.Fix.Kind != advisor.FixOpenSetting || box.Fix.Setting != "providers.sandbox" {
		t.Errorf("the sandbox finding = %+v, want the owner's block naming both, opening the sandbox", box)
	}
	models := byClass[advisor.ClassModelsCredential]
	if models.Subject.Seat != "pm" || !slices.Equal(models.Names, []string{"PM"}) ||
		models.Fix.Kind != advisor.FixExternalStep || !strings.Contains(models.Fix.Sentence, "under Settings › Models & Fleets, then") {
		t.Errorf("the models finding = %+v, want PM's, its credentials replaced under Settings", models)
	}
	address := byClass[advisor.ClassSignInAddress]
	if address.Subject.Seat != "dev" || address.Fix.Kind != advisor.FixOpenSetting ||
		address.Fix.Setting != "providers.llm" || !strings.Contains(address.Fix.Sentence, "setup step") {
		t.Errorf("the address finding = %+v, want Dev's, with the entry and the setup step as its ways out", address)
	}
	// ITS WORDS ARE THE KIND'S, whoever it holds: the agents are its Names.
	for _, f := range found {
		if strings.Contains(f.Title+f.Why, "App") || strings.Contains(f.Title+f.Why, "PM") ||
			f.Why != box.Why {
			t.Errorf("%s names whom it holds in its words: %q / %q", f.Class, f.Title, f.Why)
		}
	}
	ev.PausesUnread = true
	if found := advisor.Detect(ev, kindOf); len(found) != 0 {
		t.Errorf("an unread pause store raised %+v", found)
	}
}

// A BOX THAT RAN OUT OF MEMORY TWICE IN A WEEK IS THE OWNER'S TO SIZE: one
// finding per agent naming its ceiling, opening the sandbox settings; once is
// a spike, and an unread source raises nothing.
func TestARunStoppedForMemoryTwiceIsTheOwnersToSize(t *testing.T) {
	t.Parallel()
	oom := types.ExecutorErrorOutOfMemory
	ev := advisor.Evidence{Runs: []advisor.EndedRun{
		{Seat: "app", Kind: oom, MemoryBytes: 2 << 30}, {Seat: "app", Kind: oom, MemoryBytes: 2 << 30},
		{Seat: "ops", Kind: oom}, {Seat: "ops", Kind: types.ExecutorErrorMaxTurns},
	}}
	found := advisor.Detect(ev, kindOf)
	if len(found) != 1 {
		t.Fatalf("raised %+v, want app's alone", found)
	}
	f := found[0]
	if f.Class != advisor.ClassSandboxOutOfMemory || f.Actor != advisor.ActorOwner ||
		f.Subject.Seat != "app" || f.Fix.Kind != advisor.FixOpenSetting ||
		f.Fix.Setting != "providers.sandbox" || f.Item != "2 runs stopped at its 2 GB ceiling" {
		t.Errorf("finding = %+v, want the owner's, about app's 2 GB box, opening the sandbox", f)
	}
	ev.RunsUnread = true
	if found := advisor.Detect(ev, kindOf); len(found) != 0 {
		t.Errorf("an unread source raised %+v", found)
	}
}

// ONLY THE POLL SETTLING SAYS THE WEBHOOK IS SILENT: a pull request the poll
// settled after the webhook's newest is the owner's to look into, and a
// delivery since clears it. Each code host is judged by its own, and one whose
// deliveries never settle anything is not silent.
func TestOnlyThePollSettlingSaysTheWebhookIsSilent(t *testing.T) {
	t.Parallel()
	at := func(h int) time.Time { return time.Date(2026, 3, 6, h, 0, 0, 0, time.UTC) }
	polled := func(host string, n, h int) worklet.ChangeSettles {
		return worklet.ChangeSettles{Host: host, Source: worklet.SettledByPoll, Count: n, Newest: at(h)}
	}
	delivered := func(host string, n, h int) worklet.ChangeSettles {
		return worklet.ChangeSettles{Host: host, Source: worklet.SettledByWebhook, Count: n, Newest: at(h)}
	}
	hosts := []codehost.Host{{Connection: "forge", Title: "Forge", Noun: "change", Tells: true},
		{Connection: "forge_eu", Title: "Forge (forge_eu)", Noun: "change", Tells: true},
		{Connection: "mute", Title: "Mute", Noun: "change"}}
	silent := func(s ...worklet.ChangeSettles) []advisor.Finding {
		var out []advisor.Finding
		ev := advisor.Evidence{Work: worklet.WorkPatterns{Settled: s}, CodeHosts: hosts}
		for _, f := range advisor.Detect(ev, kindOf) {
			if f.Class == advisor.ClassInboundSilent {
				out = append(out, f)
			}
		}
		return out
	}
	found := silent(delivered("forge", 1, 10), polled("forge", 1, 9), polled("forge_eu", 2, 9), delivered("forge_eu", 1, 8))
	if len(found) != 1 {
		t.Fatalf("the poll settled after one host's newest delivery and raised %d findings, want that host's", len(found))
	}
	f := found[0]
	if f.Actor != advisor.ActorOwner || f.Severity != advisor.SeverityCosts ||
		f.Subject != (advisor.Subject{Kind: advisor.SubjectIntegration, Name: "Forge (forge_eu)"}) ||
		f.Path != "integrations.forge_eu" || f.Item != "2 pull requests" || len(f.Evidence) != 2 ||
		f.Fix.Kind != advisor.FixExternalStep || f.Fix.Setting != "forge_eu" ||
		!strings.Contains(f.Fix.Sentence, "Open Forge (forge_eu)'s settings") {
		t.Errorf("the finding is %+v, want the owner's external step at the silent host with its two counts", f)
	}
	if both := silent(polled("forge", 1, 9), polled("forge_eu", 1, 9)); len(both) != 2 {
		t.Errorf("two silent hosts raised %d findings, want one each", len(both))
	}
	for name, s := range map[string][]worklet.ChangeSettles{
		"a delivery since":               {polled("forge", 2, 9), delivered("forge", 1, 10)},
		"only deliveries":                {delivered("forge", 3, 9)},
		"nothing settled":                nil,
		"a delivery at the same instant": {polled("forge", 1, 9), delivered("forge", 1, 9)},
		"a host that never tells":        {polled("mute", 2, 9)},
		"a host the company has no more": {polled("gone", 2, 9)},
	} {
		if got := silent(s...); len(got) != 0 {
			t.Errorf("%s raised %+v", name, got)
		}
	}
}

// AN IDLE REVIEW NAMES WHOM IT WAITS ON (ADR-0124): the agent holding it, the
// person its holder asked to review it, or nobody, for a review its holder
// submitted itself with no question open on it, one finding per party.
//
// Mutation: group by holder alone and the person whose answer it waits on is
// never named.
func TestAnIdleReviewNamesWhoItWaitsOn(t *testing.T) {
	t.Parallel()
	work := worklet.WorkPatterns{IdleReviews: []worklet.IdleReview{
		{Key: "W-1", Holder: "qa", SubmittedBy: "app"},
		{Key: "W-2", Holder: "pm", SubmittedBy: "pm", WaitsOn: []string{"owner"}},
		{Key: "W-3", Holder: "designer", SubmittedBy: "designer"},
		{Key: "W-4", Holder: "app", SubmittedBy: "app", WaitsOn: []string{"owner"}},
	}}
	got := map[string]advisor.Finding{}
	for _, f := range advisor.Detect(advisor.Evidence{Work: work}, kindOf) {
		if f.Class == advisor.ClassReviewIdle {
			got[f.Subject.Seat] = f
		}
	}
	for seat, want := range map[string]struct{ title, item string }{
		"qa":       {"waited a day for the agent holding it", "1 item in review"},
		"owner":    {"waited a day for a person's answer", "2 items in review"},
		"designer": {"has no reviewer", "1 item in review"},
	} {
		f, ok := got[seat]
		if !ok || !strings.Contains(f.Title, want.title) || f.Item != want.item {
			t.Errorf("the finding about %s is %+v, want %q about %q", seat, f, want.title, want.item)
		}
	}
	if len(got) != 3 {
		t.Errorf("raised findings about %d parties, want 3", len(got))
	}
}

// A CLASS THE LIST NO LONGER STATES IS STILL READ FOR THE INSIGHTS IT SHARES: agents whose turns
// mostly changed nothing are wake.reason_waste's to list, and wake.noop_share is kept apart for
// the usage insights' published catalogue, never listed. Mutation: list it again, and one cause
// reads twice.
func TestANoopShareIsSharedNeverListed(t *testing.T) {
	t.Parallel()
	answer := richAnswer(t)
	for _, f := range answer.Findings {
		if f.Class == advisor.ClassNoopShare {
			t.Errorf("listed %+v", f)
		}
	}
	if len(answer.Shared) == 0 || !slices.ContainsFunc(answer.Shared, func(f advisor.Finding) bool {
		return f.Class == advisor.ClassNoopShare
	}) {
		t.Errorf("shared %+v, want the agents whose turns changed nothing", answer.Shared)
	}
}
