package queries

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisor/duty"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/backupschedule"
	"github.com/crewlet/crewlet/internal/codehost"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/issuereport"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/notice"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

// THE ADVISOR READS THE BACKUP ALARM AS THE EVALUATION HOLDS IT, every log it
// stands on counted, and nothing from any other alarm.
func TestTheAdvisorReadsTheBackupAlarmAsItStands(t *testing.T) {
	t.Parallel()
	if got := backupEvidence(nil); got.Standing {
		t.Errorf("no evaluation reads as a standing backup alarm: %+v", got)
	}
	others := []statelog.Alarm{{Kind: statelog.KindVolumeLow}, {Kind: statelog.KindTrimBlocked}}
	if got := backupEvidence(others); got.Standing {
		t.Errorf("other alarms read as a standing backup alarm: %+v", got)
	}
	standing := append(others, statelog.Alarm{Kind: statelog.KindBackupAge, Domains: []statelog.AlarmDomain{
		{Domains: []string{"tracker", "identity"}}, {Domains: []string{"chat"}}}})
	if got := backupEvidence(standing); got != (advisor.Backup{Standing: true, Logs: 3}) {
		t.Errorf("a backup alarm on three logs reads as %+v", got)
	}
}

// patternsWork answers the patterns read and nothing else.
type patternsWork struct {
	WorkReader
	work worklet.WorkPatterns
	err  error
}

func (p patternsWork) WorkPatterns(context.Context, worklet.PatternsQuery) (worklet.WorkPatterns, error) {
	return p.work, p.err
}

// FlowHours and FlowItems answer that this reader keeps no flow record.
func (patternsWork) FlowHours(context.Context, worklet.FlowHoursQuery) ([]worklet.FlowHours, error) {
	return nil, errors.New("this reader keeps no flow record")
}

func (patternsWork) FlowItems(context.Context, worklet.FlowHoursQuery) (map[string]int, error) {
	return nil, errors.New("this reader keeps no flow record")
}

func (patternsWork) FlowPickups(context.Context, worklet.FlowHoursQuery) ([]time.Duration, error) {
	return nil, errors.New("this reader keeps no flow record")
}

// ledgerUsage answers the turn ledger read and nothing else, keeping the range asked.
type ledgerUsage struct {
	UsageReads
	rows  []usage.TurnLedgerRow
	err   error
	asked *usage.SpendQuery
}

// ScheduleSkips answers none: a week whose schedules skipped nothing.
func (ledgerUsage) ScheduleSkips(context.Context, usage.ScheduleSkipsQuery) ([]usage.ScheduleSkips, error) {
	return nil, nil
}

func (l ledgerUsage) TurnLedger(_ context.Context, q usage.SpendQuery) ([]usage.TurnLedgerRow, error) {
	if l.asked != nil {
		*l.asked = q
	}
	return l.rows, l.err
}

// hostsOnly answers the company's code hosts and nothing else.
type hostsOnly struct {
	DelegatedCode
	hosts []codehost.Host
}

func (h hostsOnly) Connected() []codehost.Host { return h.hosts }

// A SOURCE THE ADVISOR CANNOT READ IS NAMED, never read as clear: a failed
// tracker read and an alarm table not yet evaluated each say unread.
func TestTheAdvisorNamesASourceItCouldNotRead(t *testing.T) {
	t.Parallel()
	now := time.Date(2030, 1, 9, 12, 0, 0, 0, time.UTC)
	standing := []statelog.Alarm{{Kind: statelog.KindBackupAge}}
	turns := []usage.TurnLedgerRow{{AgentID: "a-1", Handle: "app", Wake: "chat:message",
		Disposition: "started", Outcome: "moved", Turns: 2}}
	read := ledgerUsage{rows: turns}
	backup := advisor.Backup{Standing: true}
	hosts := []codehost.Host{{Connection: "forge", Title: "Forge", Noun: "change", Tells: true}}
	for _, c := range []struct {
		name      string
		work      patternsWork
		usage     UsageReads
		evaluated func() bool
		want      func(ev *advisor.Evidence)
	}{
		{"every source read", patternsWork{work: worklet.WorkPatterns{AgentComments: 3}}, read,
			func() bool { return true }, func(ev *advisor.Evidence) {
				ev.Work, ev.Ledger, ev.Backup = worklet.WorkPatterns{AgentComments: 3}, turns, backup
			}},
		{"the tracker failed", patternsWork{err: errors.New("no data node answered")}, read,
			func() bool { return true }, func(ev *advisor.Evidence) {
				ev.WorkUnread, ev.Ledger, ev.Backup = true, turns, backup
			}},
		{"the ledger failed", patternsWork{}, ledgerUsage{err: errors.New("no data node answered")},
			func() bool { return true }, func(ev *advisor.Evidence) { ev.LedgerUnread, ev.Backup = true, backup }},
		{"a node with no usage half", patternsWork{}, nil, func() bool { return true },
			func(ev *advisor.Evidence) { ev.LedgerUnread, ev.SkipsUnread, ev.Backup = true, true, backup }},
		{"the alarms not yet evaluated", patternsWork{}, read, func() bool { return false },
			func(ev *advisor.Evidence) { ev.AlarmsUnread, ev.Ledger = true, turns }},
		{"a node with no alarm table", patternsWork{}, read, nil,
			func(ev *advisor.Evidence) { ev.AlarmsUnread, ev.Ledger = true, turns }},
	} {
		s := Sources{FleetTime: fleettime.New(nil, nil), Work: c.work, Usage: c.usage, AlarmsEvaluated: c.evaluated,
			Alarms: func() []statelog.Alarm { return standing }, DelegatedCode: hostsOnly{hosts: hosts}}
		// WHAT THIS NODE NEVER READS, with no event log, advisor log, flow record or
		// status records.
		want := advisor.Evidence{Until: now, CodeHosts: hosts, RunsUnread: true, FiresUnread: true, StopsUnread: true, UnlinkedUnread: true,
			EpisodesUnread: true, CapacityUnread: true, FlowUnread: true, StaffingUnread: true,
			FailuresUnread: true, MarksUnread: true, OwnUnread: true, GoneUnread: true, DefectsUnread: true,
			ErrorsUnread: true, FleetAlarmsUnread: true}
		c.want(&want)
		if got := s.advisorEvidence(t.Context(), &config.Company{}, now); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: evidence %+v, want %+v", c.name, got, want)
		}
	}
}

// THE ADVISOR NOTICES WHAT STANDS ON THE FLEET: every node's heartbeat marks are
// read, a node that has not evaluated its table says nothing and leaves the
// fleet's alarms unread, as do models and tool servers nobody has judged, two nodes
// holding one alarm past its threshold give one notice, and the answer carries the
// notices beside the findings.
//
// Mutation: take models and tool servers nobody has judged for ones nothing is wrong with.
func TestTheAdvisorNoticesTheFleetsAlarms(t *testing.T) {
	t.Parallel()
	backend := StillLeases()
	since := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	for node, status := range map[string]coord.NodeStatus{
		"node-a": {AlarmsEvaluated: true, Alarms: []coord.AlarmMark{{Kind: "apply_lag", Since: since}}},
		"node-b": {AlarmsEvaluated: true, Alarms: []coord.AlarmMark{{Kind: "apply_lag", Since: since.Add(time.Minute)}}},
		"node-c": {Alarms: []coord.AlarmMark{{Kind: "volume_low", Since: since}}},
	} {
		if _, _, err := backend.TryAcquire(t.Context(), coord.NodeResource(node), coord.AcquireOptions{
			Owner: node + ":1", TTL: time.Minute, Meta: map[string]any{coord.StatusKey: status.Meta()},
		}); err != nil {
			t.Fatal(err)
		}
	}
	// JUDGED, and nothing wrong with any model or tool server.
	none := func() *coord.AlarmRuns { return &coord.AlarmRuns{} }
	if _, known := (Sources{FleetTime: fleettime.New(nil, nil), AlarmRuns: none}).noticedAlarms(t.Context()); known {
		t.Error("a node with no coordination store says it read the fleet's alarms")
	}
	fleet, known := Sources{FleetTime: fleettime.New(nil, nil), Coord: backend, AlarmRuns: none}.noticedAlarms(t.Context())
	if known {
		t.Error("node-c has not evaluated its alarms, and the fleet's read as known")
	}
	got := notice.Read(nil, fleet, nil, nil, nil, nil, since.Add(notice.AlarmAfter))
	title, person, _ := statelog.PersonWords(statelog.KindApplyLag)
	want := []notice.Notice{{Class: string(advisor.ClassEngineAlarm), Alarm: "apply_lag",
		Subject: advisor.Subject{Kind: advisor.SubjectAlarm, Name: "apply_lag"},
		Since:   since, Nodes: []string{"node-a", "node-b"}, Title: title, Person: person}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the fleet's notices are\n%+v\nwant\n%+v", got, want)
	}
	raw, err := json.Marshal(AdvisorNotices{Notices: got, Unread: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if keys := slices.Sorted(maps.Keys(fields)); !slices.Equal(keys, []string{"notices", "unread"}) {
		t.Errorf("the notices answer %v", keys)
	}
	// ONCE EVERY LIVE NODE HAS EVALUATED, the fleet's alarms are known.
	settled := StillLeases()
	if _, _, err := settled.TryAcquire(t.Context(), coord.NodeResource("node-a"), coord.AcquireOptions{
		Owner: "node-a:1", TTL: time.Minute,
		Meta: map[string]any{coord.StatusKey: coord.NodeStatus{AlarmsEvaluated: true}.Meta()},
	}); err != nil {
		t.Fatal(err)
	}
	read := Sources{FleetTime: fleettime.New(nil, nil), Coord: settled, AlarmRuns: none}
	if _, known := read.noticedAlarms(t.Context()); !known {
		t.Error("every live node has evaluated, and the fleet's alarms read as unknown")
	}
	read.AlarmRuns = func() *coord.AlarmRuns { return nil }
	if _, known := read.noticedAlarms(t.Context()); known {
		t.Error("nobody has judged a model or a tool server, and the fleet's alarms read as known")
	}
	read.AlarmRuns = none
	// A NODE SAYING NOTHING YET, its heartbeat carrying no status, may hold one.
	if _, _, err := settled.TryAcquire(t.Context(), coord.NodeResource("node-d"), coord.AcquireOptions{
		Owner: "node-d:1", TTL: time.Minute}); err != nil {
		t.Fatal(err)
	}
	if _, known := read.noticedAlarms(t.Context()); known {
		t.Error("a live node with no status left the fleet's alarms known")
	}
}

// noticeLog is an advisor log whose latest run could not read unread, and
// whose live findings are live.
type noticeLog struct {
	unread []string
	live   []advisordomain.FindingRow
}

func (noticeLog) Findings(context.Context, advisordomain.Filter, statelog.Freshness) ([]advisordomain.FindingRow, string, error) {
	return nil, "", nil
}
func (l noticeLog) NonClosed(context.Context, statelog.Freshness) ([]advisordomain.FindingRow, error) {
	return l.live, nil
}
func (noticeLog) Finding(context.Context, string, statelog.Freshness) (advisordomain.FindingRow, []advisordomain.HistoryRow, error) {
	return advisordomain.FindingRow{}, nil, advisordomain.ErrNotFound
}
func (noticeLog) Episodes(context.Context, string, statelog.Freshness) ([]advisordomain.FindingRow, error) {
	return nil, nil
}
func (l noticeLog) LatestRun(context.Context, statelog.Freshness) (advisordomain.RunRow, bool, error) {
	var scopes []duty.ScopeRecord
	for _, word := range l.unread {
		scopes = append(scopes, duty.ScopeRecord{Class: "evidence/" + word, Status: advisordomain.ClassUnread})
	}
	raw, err := json.Marshal(scopes)
	return advisordomain.RunRow{ID: "r", Status: advisordomain.RunDone, Classes: raw}, true, err
}
func (noticeLog) LiveProgress(context.Context, statelog.Freshness) (string, []advisordomain.ProgressLine, bool, error) {
	return "", nil, false, nil
}
func (noticeLog) Checkpoint(context.Context, string, statelog.Freshness) (json.RawMessage, bool, error) {
	return nil, false, nil
}

func (noticeLog) RunProgress(context.Context, string, statelog.Freshness) ([]advisordomain.ProgressLine, error) {
	return nil, nil
}
func (noticeLog) PendingRequests(context.Context, statelog.Freshness) ([]advisordomain.RunRow, error) {
	return nil, nil
}
func (noticeLog) Looks(context.Context, statelog.Freshness) ([]advisordomain.RunRow, error) {
	return nil, nil
}
func (noticeLog) LastRunOfClasses(context.Context, statelog.Freshness) (map[string]time.Time, error) {
	return map[string]time.Time{}, nil
}
func (noticeLog) AlarmEpisodes(context.Context, time.Time, statelog.Freshness) ([]advisordomain.AlarmEpisodeRow, error) {
	return nil, nil
}
func (noticeLog) Reports(context.Context, string, int, statelog.Freshness) ([]advisordomain.ReportRow, string, error) {
	return nil, "", nil
}
func (noticeLog) Report(context.Context, string, statelog.Freshness) (advisordomain.ReportRow, bool, error) {
	return advisordomain.ReportRow{}, false, nil
}

// THE FLEET'S ALARMS ARE NAMED UNREAD ONCE, whether the latest run could not read
// them, this answer could not, or both; and what else the latest run could not
// read, a node's own evaluation among it, is named beside them. A model and a tool
// server have theirs as a node has: until somebody has judged them, they are unread.
//
// Mutation: read alarms that nobody has judged as none.
func TestTheAdvisorNamesItsAlarmsUnreadOnce(t *testing.T) {
	t.Parallel()
	settled := StillLeases()
	if _, _, err := settled.TryAcquire(t.Context(), coord.NodeResource("node-a"), coord.AcquireOptions{
		Owner: "node-a:1", TTL: time.Minute,
		Meta: map[string]any{coord.StatusKey: coord.NodeStatus{AlarmsEvaluated: true}.Meta()},
	}); err != nil {
		t.Fatal(err)
	}
	judged := &coord.AlarmRuns{}
	for _, c := range []struct {
		name   string
		unread []string
		fleet  coord.Backend
		runs   *coord.AlarmRuns
		want   []string
	}{
		{"both read", []string{}, settled, judged, []string{}},
		{"this node not evaluated", []string{advisor.UnreadAlarms}, settled, judged, []string{advisor.UnreadAlarms}},
		{"no model or tool server judged", []string{}, settled, nil, []string{advisor.UnreadFleetAlarms}},
		{"the fleet unread", []string{advisor.UnreadWork}, nil, judged,
			[]string{advisor.UnreadWork, advisor.UnreadFleetAlarms}},
		{"both unread", []string{advisor.UnreadAlarms}, nil, judged,
			[]string{advisor.UnreadAlarms, advisor.UnreadFleetAlarms}},
		{"the fleet unread twice", []string{advisor.UnreadFleetAlarms}, nil, nil, []string{advisor.UnreadFleetAlarms}},
	} {
		s := Sources{FleetTime: fleettime.New(nil, nil), Advisor: noticeLog{unread: c.unread}, Coord: c.fleet,
			AlarmRuns: func() *coord.AlarmRuns { return c.runs }}
		got, err := s.advisorNotices(t.Context(), Params{})
		if err != nil {
			t.Fatal(err)
		}
		if unread := got.(AdvisorNotices).Unread; !slices.Equal(unread, c.want) {
			t.Errorf("%s: unread %v, want %v", c.name, unread, c.want)
		}
	}
}

// A BLOCKING FINDING'S NOTICE NAMES ITS FINDING, so the Inbox opens it and says
// its fix; a finding a person snoozed raises no notice while it sleeps.
func TestABlockingFindingsNoticeNamesItsFinding(t *testing.T) {
	t.Parallel()
	now := time.Date(2030, 1, 9, 12, 0, 0, 0, time.UTC)
	f := advisor.Finding{Class: advisor.ClassSandboxUnstartable, Severity: advisor.SeverityBlocks,
		Actor: advisor.ActorOwner, Source: advisor.SourceEvidence, Subject: advisor.Subject{Kind: advisor.SubjectSeat, Seat: "dev"},
		Title: "Paused because the sandbox could not start as configured.",
		Fix:   advisor.Fix{Kind: advisor.FixOpenSetting, Sentence: "Fix the sandbox's image.", Options: []advisor.Option{}}}
	body, err := json.Marshal(advisor.Observe(f, advisor.Span{From: now, To: now}, "r1"))
	if err != nil {
		t.Fatal(err)
	}
	row := advisordomain.FindingRow{ID: "f-1", Key: advisor.Key(f), Class: string(f.Class),
		Severity: advisordomain.Severity(f.Severity), State: advisordomain.State(advisor.StateOpen), Body: body}
	notices := func(rows ...advisordomain.FindingRow) []notice.Notice {
		t.Helper()
		got, err := Sources{FleetTime: fleettime.New(nil, nil), Advisor: noticeLog{live: rows}, Now: func() time.Time { return now }}.
			advisorNotices(t.Context(), Params{})
		if err != nil {
			t.Fatal(err)
		}
		return got.(AdvisorNotices).Notices
	}
	got := notices(row)
	if len(got) != 1 || got[0].Finding == nil || got[0].Finding.ID != "f-1" || got[0].Finding.Fix != f.Fix.Sentence {
		t.Fatalf("notices %+v, want one naming finding f-1 and its fix", got)
	}
	row.SnoozedUntil = now.Add(time.Hour)
	if got := notices(row); len(got) != 0 {
		t.Errorf("a snoozed finding raised %+v", got)
	}
}

// THE LEDGER IS READ OVER THE WEEK'S COMPANY DAYS, today included, and each
// seat the chart holds is named by the chart's handle, not the one its days
// recorded; a seat the chart no longer holds keeps its recorded handle.
func TestTheAdvisorReadsTheLedgerOverTheWeekByTheChartsHandles(t *testing.T) {
	t.Parallel()
	cfg, err := config.ParseCompany([]byte("name: Acme\nproviders:\n  llm:\n    p: {model: m}\n  sandbox: {fake: true}\n" +
		"roles:\n  - name: CEO\n    handle: ceo\n    llm: p\n"))
	if err != nil {
		t.Fatal(err)
	}
	roster, err := cfg.Organization()
	if err != nil {
		t.Fatal(err)
	}
	ceo, ok := roster.AgentIDFor(roster.AgentSeatByHandle("ceo"))
	if !ok {
		t.Fatal("the chart holds no ceo seat")
	}
	var asked usage.SpendQuery
	s := Sources{FleetTime: fleettime.New(nil, nil),
		Company: func() (*config.Company, *org.Organization) { return cfg, roster },
		Usage: ledgerUsage{asked: &asked, rows: []usage.TurnLedgerRow{
			{AgentID: ceo.String(), Handle: "chief"}, {AgentID: "a-gone", Handle: "gone"}}},
	}
	got, err := s.advisorLedger(t.Context(), time.Date(2030, 1, 9, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if asked != (usage.SpendQuery{From: "2030-01-03", To: "2030-01-09"}) {
		t.Errorf("read the ledger over %s..%s, want the 7 company days to 2030-01-09", asked.From, asked.To)
	}
	if len(got) != 2 || got[0].Handle != "ceo" || got[1].Handle != "gone" {
		t.Errorf("the ledger names %+v, want the chart's ceo and the recorded gone", got)
	}
}

// pauseList is a pause store that lists what it holds, or fails.
type pauseList struct {
	pauses []coord.SeatPause
	err    error
}

func (p pauseList) ListSeatPauses(context.Context) ([]coord.SeatPause, error) {
	return p.pauses, p.err
}

// THE ADVISOR READS THE SEATS THE ENGINE PAUSED FOR A FAILURE, by the handle
// their agent id derives from: a person's pause is not one, and a store that
// fails is named unread rather than read as no pauses.
func TestTheAdvisorReadsTheSeatsTheEnginePausedForAFailure(t *testing.T) {
	t.Parallel()
	c, err := config.ParseCompany([]byte("name: Acme\nroles:\n" +
		"  - name: Founder\n    kind: human\n    contact:\n      atlassian_account_id: acc-founder\n" +
		"  - name: App\n    handle: app\n  - name: Ops\n    handle: ops\n"))
	if err != nil {
		t.Fatal(err)
	}
	app, _ := org.DeriveAgentID("Acme", "app")
	ops, _ := org.DeriveAgentID("Acme", "ops")
	s := Sources{FleetTime: fleettime.New(nil, nil), Work: patternsWork{}, Pauses: pauseList{pauses: []coord.SeatPause{
		{Seat: app, Failure: &coord.SeatFailure{Kind: "sandbox_configuration", Basis: "b"}},
		{Seat: ops},
	}}}
	got, err := s.pausedSeats(t.Context(), c)
	want := []advisor.PausedSeat{{Handle: "app", Name: "App", Failure: "sandbox_configuration"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("paused = %+v, %v, want %+v", got, err, want)
	}
	s.Pauses = pauseList{err: errors.New("no fleet store answered")}
	if ev := s.advisorEvidence(t.Context(), c, time.Now()); !ev.PausesUnread {
		t.Error("a pause store that failed was read as no pauses")
	}
}

// episodeLog is an advisor log holding alarm episodes.
type episodeLog struct {
	noticeLog
	rows  []advisordomain.AlarmEpisodeRow
	since time.Time
}

func (l *episodeLog) AlarmEpisodes(_ context.Context, since time.Time, _ statelog.Freshness) ([]advisordomain.AlarmEpisodeRow, error) {
	l.since = since
	return l.rows, nil
}

// THE ALARMS' HISTORY IS READ OVER THE FLEET'S WEEK, each episode as the log
// keeps it: the log stamps the episodes, so a node whose clock runs an hour
// ahead still reads the week the fleet's time ends, at its earliest.
// Mutation: read since the node's own clock, or since now, and it goes red.
func TestTheAlarmsHistoryIsReadOverTheFleetsWeek(t *testing.T) {
	t.Parallel()
	now := time.Date(2030, 1, 9, 12, 0, 0, 0, time.UTC)
	w := fleettime.WindowClockErr
	raised := now.Add(-time.Hour)
	row := advisordomain.AlarmEpisodeRow{SeriesID: "s", Node: "data-1", Kind: "pool_starved",
		Instance: "pool_starved", RaisedLogged: raised, ClearedLogged: raised.Add(time.Minute), StoodFor: time.Minute}
	l := &episodeLog{rows: []advisordomain.AlarmEpisodeRow{row}}
	ahead := fleettime.New(func() time.Time { return now.Add(time.Hour) },
		func() (time.Duration, time.Duration, bool) { return time.Hour, w, true })
	got, until, err := Sources{FleetTime: ahead, Advisor: l}.alarmEpisodes(t.Context())
	if err != nil || !until.Equal(now.Add(-w)) || !l.since.Equal(until.Add(-advisor.Window)) {
		t.Fatalf("read since %s up to %s (%v), want the week before the fleet's %s", l.since, until, err, now)
	}
	if want := []advisor.AlarmEpisode{{Node: "data-1", Kind: "pool_starved", Instance: "pool_starved",
		RaisedLogged: raised, ClearedLogged: raised.Add(time.Minute), StoodFor: time.Minute}}; !reflect.DeepEqual(got, want) {
		t.Errorf("episodes %+v, want %+v", got, want)
	}
}

// THE COUNTS ARE WHAT WAITS ON A PERSON: the owner's open findings, not
// snoozed and not applied. An engine finding is the engine's own work, which
// never reaches a person as a to-do, so the sidebar's figure over these counts
// would ask an administrator about something nobody can act on. Mutation: drop
// the actor test, or the snooze test, and the case goes red.
func TestTheFindingCountsAreWhatWaitsOnAPerson(t *testing.T) {
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	row := func(actor advisordomain.Actor, severity advisordomain.Severity, state advisordomain.State,
		snoozed time.Time) advisordomain.FindingRow {
		return advisordomain.FindingRow{Actor: actor, Severity: severity, State: state, SnoozedUntil: snoozed}
	}
	rows := []advisordomain.FindingRow{
		row(advisordomain.ActorOwner, advisordomain.SeverityBlocks, advisordomain.StateOpen, time.Time{}),
		row(advisordomain.ActorOwner, advisordomain.SeverityCosts, advisordomain.StateOpen, time.Time{}),
		row(advisordomain.ActorOwner, advisordomain.SeverityCosts, advisordomain.StateOpen,
			now.Add(time.Hour)),
		row(advisordomain.ActorOwner, advisordomain.SeverityCosts, advisordomain.StateOpen,
			now.Add(-time.Hour)),
		row(advisordomain.ActorOwner, advisordomain.SeverityBlocks, advisordomain.StateApplied,
			time.Time{}),
		row(advisordomain.ActorEngine, advisordomain.SeverityBlocks, advisordomain.StateOpen,
			time.Time{}),
		row(advisordomain.ActorEngine, advisordomain.SeverityNote, advisordomain.StateOpen, time.Time{}),
	}
	got := countsOf(rows, now)
	want := map[advisor.Severity]int{advisor.SeverityBlocks: 1, advisor.SeverityCosts: 2, advisor.SeverityNote: 0}
	if !maps.Equal(got, want) {
		t.Errorf("counts = %v, want %v (the owner's open findings, a snooze ended counted, none of the engine's)",
			got, want)
	}
}

// A LIVE NODE'S GROWTH SIGNALS REACH THE ADVISOR'S NOTICES: its status record's
// growth row, read with the node's own row, names the version whose vendor
// called it deprecated. The growth row is read only where a reader asks for it,
// so a read that left it out would drop every node's notices with the source
// still reported as read.
//
// Mutation: read the records without their growth rows, and no notice names
// the node.
func TestTheAdvisorsNoticesReadEachLiveNodesGrowthRow(t *testing.T) {
	t.Parallel()
	leases, fleet := StillLeases(), coordmemory.NewFleet()
	presence, _, err := leases.TryAcquire(t.Context(), coord.NodeResource("node-a"), coord.AcquireOptions{
		Owner: "node-a:1", TTL: time.Minute,
	})
	if err != nil || presence == nil {
		t.Fatalf("claim node-a's presence: %v, %v", presence, err)
	}
	since := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	if err := coordtest.PutNodeStatus(t.Context(), fleet, coord.NodeStatusRecord{Node: "node-a",
		Epoch: presence.Epoch, Growth: &coord.GrowthSignals{Deprecations: []coord.GrowthDeprecation{
			{Product: "meta_ads", Version: "v0.0", Since: since}}},
	}); err != nil {
		t.Fatal(err)
	}
	sources := Sources{FleetTime: fleettime.New(nil, nil), Coord: leases, NodeStatuses: fleet,
		Company: companyOn(config.Integrations{MetaAds: &config.MetaAds{Enabled: true}})}
	got, read := sources.vendorNotices(t.Context(), since.Add(time.Hour))
	if !read {
		t.Fatal("the status records read as unread")
	}
	if !slices.ContainsFunc(got, func(n notice.Notice) bool {
		return n.Class == notice.ClassAPIVersionRetiring && n.Subject.Name == "meta_ads/v0.0" &&
			slices.Equal(n.Nodes, []string{"node-a"})
	}) {
		t.Errorf("the notices are %+v, want the deprecation node-a heard at meta_ads", got)
	}
}

// A LIVE NODE'S CLOCK THAT AN APP REFUSES REACHES THE ADVISOR'S NOTICES under what people read
// for the connection, and one refused by an app the company let go since does not.
//
// Mutation: word it by the connection's name, or keep what the company has no connection to.
func TestTheAdvisorsNoticesReadEachLiveNodesRefusedClock(t *testing.T) {
	t.Parallel()
	cfg, err := config.ParseCompanyDocument([]byte("name: Acme\n" + moduletest.InstalledSuite +
		"integrations: {suite: {}, suite_eu: {module: suite}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: moduletest.Suite()}); err != nil {
		t.Fatal(err)
	}
	leases, fleet := StillLeases(), coordmemory.NewFleet()
	since := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	for node, connection := range map[string]string{"node-a": "suite_eu", "node-b": "suite_us", "node-c": "suite_eu"} {
		presence, _, err := leases.TryAcquire(t.Context(), coord.NodeResource(node), coord.AcquireOptions{
			Owner: node + ":1", TTL: time.Minute,
		})
		if err != nil || presence == nil {
			t.Fatalf("claim %s's presence: %v, %v", node, presence, err)
		}
		if err := coordtest.PutNodeStatus(t.Context(), fleet, coord.NodeStatusRecord{Node: node, Epoch: presence.Epoch,
			Clock: &coord.RefusedClock{Connection: connection, Ahead: 5 * time.Minute, Since: since}}); err != nil {
			t.Fatal(err)
		}
	}
	got, read := Sources{FleetTime: fleettime.New(nil, nil), Coord: leases, NodeStatuses: fleet,
		Company: func() (*config.Company, *org.Organization) { return cfg, nil }}.vendorNotices(t.Context(), since)
	if !read || len(got) != 1 {
		t.Fatalf("the notices are %+v (read %t), want one", got, read)
	}
	suite, _ := cfg.Connected("suite_eu")
	if n := got[0]; n.Class != notice.ClassClockSkew || n.Subject.Name != "suite_eu" ||
		!slices.Equal(n.Nodes, []string{"node-a", "node-c"}) || !strings.HasPrefix(n.Title, suite.Title+" (suite_eu) ") {
		t.Errorf("the notice is %+v", n)
	}
}

// companyOn is a running company whose integrations are on.
func companyOn(on config.Integrations) func() (*config.Company, *org.Organization) {
	return func() (*config.Company, *org.Organization) { return &config.Company{Integrations: on}, nil }
}

// A GROWTH NOTICE IS OF A PRODUCT THE COMPANY HAS ON. A node keeps what a vendor
// called deprecated for a day after it last heard it, though the product was turned
// off since.
//
// Mutation: leave the notices of a product that is off in, and the first two
// companies are told of one.
func TestAGrowthNoticeIsOfAProductTheCompanyHasOn(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	leases, fleet := StillLeases(), coordmemory.NewFleet()
	presence, _, err := leases.TryAcquire(t.Context(), coord.NodeResource("node-a"), coord.AcquireOptions{
		Owner: "node-a:1", TTL: time.Minute,
	})
	if err != nil || presence == nil {
		t.Fatalf("claim node-a's presence: %v, %v", presence, err)
	}
	if err := coordtest.PutNodeStatus(t.Context(), fleet, coord.NodeStatusRecord{Node: "node-a",
		Epoch: presence.Epoch, Growth: &coord.GrowthSignals{Deprecations: []coord.GrowthDeprecation{
			{Product: "meta_ads", Version: "v23.0", Since: now}}},
	}); err != nil {
		t.Fatal(err)
	}
	retiring := notice.ClassAPIVersionRetiring + " meta_ads/v23.0"
	for _, c := range []struct {
		name string
		on   config.Integrations
		want []string
	}{
		{"no product connected", config.Integrations{}, nil},
		{"turned off", config.Integrations{MetaAds: &config.MetaAds{}}, nil},
		{"Meta Ads on", config.Integrations{MetaAds: &config.MetaAds{Enabled: true}}, []string{retiring}},
	} {
		notices, read := Sources{FleetTime: fleettime.New(nil, nil), Coord: leases, NodeStatuses: fleet,
			Company: companyOn(c.on)}.vendorNotices(t.Context(), now)
		if !read {
			t.Fatalf("%s: the status records read as unread", c.name)
		}
		var got []string
		for _, n := range notices {
			got = append(got, n.Class+" "+n.Subject.Name)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: told of %v, want %v", c.name, got, c.want)
		}
	}
}

// A MODULE THAT CALLS WHAT ITS VENDOR TAKES AWAY IS ONE NOTICE FOR EACH THING IT IS
// CONNECTED TO, however many connections there are to it, and none before its time: one
// update of the module is the answer for all of them.
//
// Mutation: say it for every connection, and a company with two ad accounts has two
// notices of one update.
func TestAModulesRetirementIsOneNoticeHoweverOftenItIsConnected(t *testing.T) {
	t.Parallel()
	const at = "category: advertising\n"
	pack := strings.Replace(moduletest.Suite(), at, at+"retires: {what: Acme Ads API v26, day: 2027-11-01}\n", 1)
	cfg, err := config.ParseCompanyDocument([]byte("name: Acme\n" + moduletest.InstalledSuite +
		"integrations: {suite: {}, ads_eu: {base: suite, product: suite_ads}, suite_ads: {base: suite}, suite_mail: {base: suite}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: pack}); err != nil {
		t.Fatal(err)
	}
	s := Sources{Company: func() (*config.Company, *org.Organization) { return cfg, nil }}
	day := time.Date(2027, 11, 1, 0, 0, 0, 0, time.UTC)
	if got := s.moduleNotices(day.Add(-notice.RetiringWithin - time.Hour)); len(got) != 0 {
		t.Errorf("before its time the company is told of %+v", got)
	}
	got := s.moduleNotices(day.Add(-time.Hour))
	if len(got) != 1 || got[0].Subject.Name != "ads_eu" || got[0].Title != "Acme Ads API v26 is retiring" ||
		!strings.Contains(got[0].Person, "The module Acme Suite") {
		t.Errorf("the notices are %+v, want one, of the first connection to the ads", got)
	}
	if got := (Sources{}).moduleNotices(day); len(got) != 0 {
		t.Errorf("a node that holds no company tells of %+v", got)
	}
}

// THE ADVISOR GOES BY EACH NODE'S OWN WORD of its backups, by id: one that says
// nothing shows they would restore, or that none reaches its bucket, is evidence, with
// what it came to, and one that says neither is not, however old its last test or copy
// looks from here. A live node that has said nothing leaves the source unread, one that
// holds no company data asks nothing of it.
//
// Mutations: judge the age here, and a node whose clock is behind is a finding; pass
// over the silent node, and its finding closes at its every restart.
func TestTheAdvisorGoesByEachNodesWordOfItsBackups(t *testing.T) {
	t.Parallel()
	fleet, records := StillLeases(), coordmemory.NewFleet()
	due := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	live := func(node string, role placement.NodeRole, backups *coord.BackupSchedule) {
		t.Helper()
		lease, _, err := fleet.TryAcquire(t.Context(), coord.NodeResource(node), coord.AcquireOptions{
			Owner: node + ":1", TTL: time.Minute,
			Meta: map[string]any{"roles": []string{string(role)}}})
		if err != nil || lease == nil {
			t.Fatalf("claim %s's presence: %v, %v", node, lease, err)
		}
		if backups == nil {
			return
		}
		if err := coordtest.PutNodeStatus(t.Context(), records, coord.NodeStatusRecord{Node: node,
			Epoch: lease.Epoch, Backups: backups}); err != nil {
			t.Fatal(err)
		}
	}
	live("data-3", placement.RoleData, &coord.BackupSchedule{Tests: coord.BackupTests{Since: due, Unproven: true,
		Owed: string(backupschedule.SkipNoRoom)}})
	live("data-2", placement.RoleData, &coord.BackupSchedule{Tests: coord.BackupTests{Since: due, InARow: 2,
		Refused: due, Unproven: true}})
	live("data-1", placement.RoleData, &coord.BackupSchedule{Kept: 5, Tests: coord.BackupTests{Since: due.Add(-99 * time.Hour)},
		Copies: &coord.BackupCopies{Since: due.Add(-99 * time.Hour), Failure: "access denied"}})
	live("data-4", placement.RoleData, &coord.BackupSchedule{Kept: 5, Copies: &coord.BackupCopies{Since: due, Overdue: true}})
	live("seats-1", placement.RoleSeats, nil)
	s := Sources{FleetTime: fleettime.New(nil, nil), Coord: fleet, NodeStatuses: records}
	want := advisor.OwnBackups{Unproven: []advisor.UnprovenBackups{{Node: "data-2", Failed: 2, Due: due},
		{Node: "data-3", Due: due, NoRoom: true}}, Uncopied: []advisor.UncopiedBackups{{Node: "data-4", Since: due}}}
	if got, err := s.ownBackups(t.Context()); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("the nodes' word reads %+v (%v), want %+v", got, err, want)
	}
	live("data-0", placement.RoleData, nil)
	want.Silent = []string{"data-0"}
	if got, err := s.ownBackups(t.Context()); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("with a data node that has said nothing yet the word reads %+v (%v), want %+v", got, err, want)
	}
}

// THE ADVISOR IS HANDED EVERY NODE THE ENGINE CALLS GONE, however short a while, with what
// still counts it: how long is long is the rule's to say. A read that fails leaves the
// source unread, so what the last run found of a gone node stands.
//
// Mutations: hand over none; take the failed read for nobody gone.
func TestTheAdvisorIsHandedEveryGoneNode(t *testing.T) {
	t.Parallel()
	s := Sources{FleetTime: fleettime.New(nil, nil), Work: patternsWork{},
		GoneNodes: func(context.Context) ([]advisor.GoneNode, error) {
			return []advisor.GoneNode{{Node: "data-2", Silent: time.Minute, Logs: 14},
				{Node: "data-3", Silent: 26 * time.Hour, Member: true}}, nil
		}}
	want := []advisor.GoneNode{{Node: "data-2", Silent: time.Minute, Logs: 14},
		{Node: "data-3", Silent: 26 * time.Hour, Member: true}}
	if got := s.advisorEvidence(t.Context(), &config.Company{}, time.Now()); got.GoneUnread ||
		!slices.Equal(got.Gone, want) {
		t.Errorf("the Advisor is handed %+v (unread %t), want %+v", got.Gone, got.GoneUnread, want)
	}
	s.GoneNodes = func(context.Context) ([]advisor.GoneNode, error) { return nil, errors.New("no quorum") }
	if got := s.advisorEvidence(t.Context(), &config.Company{}, time.Now()); !got.GoneUnread {
		t.Errorf("a read that failed handed the Advisor %+v as read", got.Gone)
	}
}

// THE ADVISOR IS HANDED EVERY DEFECT THE PROJECT HAS NOT HEARD OF, and a record it could
// not read is unread: what the last run found stands.
//
// Mutation: take the failed read for an engine with no defect.
func TestTheAdvisorIsHandedTheEnginesOwnDefects(t *testing.T) {
	t.Parallel()
	want := []issuereport.Defect{{Fingerprint: "aa", Title: "The engine panicked", FirstAt: time.Now()}}
	s := Sources{FleetTime: fleettime.New(nil, nil), Work: patternsWork{}, IssueReports: untoldDefects{defects: want}}
	if got := s.advisorEvidence(t.Context(), &config.Company{}, time.Now()); got.DefectsUnread ||
		!slices.Equal(got.Defects, want) {
		t.Errorf("the Advisor is handed %+v (unread %t), want %+v", got.Defects, got.DefectsUnread, want)
	}
	s.IssueReports = untoldDefects{err: errors.New("no quorum")}
	if got := s.advisorEvidence(t.Context(), &config.Company{}, time.Now()); !got.DefectsUnread {
		t.Errorf("a read that failed handed the Advisor %+v as read", got.Defects)
	}
}

// untoldDefects is a reporter whose company has defects the project has not heard of.
type untoldDefects struct {
	IssueReportReader
	defects []issuereport.Defect
	err     error
}

func (r untoldDefects) Untold(context.Context) ([]issuereport.Defect, error) { return r.defects, r.err }

// THE ADVISOR IS HANDED THE ERRORS THAT KEEP COMING BACK and no other: one that came up
// once is a moment that passed. A live node that has not said what it logged is named
// beside them, so what the last run found on it stands while it starts.
//
// Mutations: hand over every error; pass over the silent node.
func TestTheAdvisorIsHandedTheErrorsThatKeepComingBack(t *testing.T) {
	t.Parallel()
	fleet, records := StillLeases(), coordmemory.NewFleet()
	live := func(node string, record *coord.NodeStatusRecord) {
		t.Helper()
		lease, _, err := fleet.TryAcquire(t.Context(), coord.NodeResource(node), coord.AcquireOptions{
			Owner: node + ":1", TTL: time.Minute, Meta: map[string]any{"roles": []string{"seats"}}})
		if err != nil || lease == nil {
			t.Fatalf("claim %s's presence: %v, %v", node, lease, err)
		}
		if record == nil {
			return
		}
		record.Node, record.Epoch = node, lease.Epoch
		if err := coordtest.PutNodeStatus(t.Context(), records, *record); err != nil {
			t.Fatal(err)
		}
	}
	live("node-a", &coord.NodeStatusRecord{Errors: []coord.NodeError{
		{Name: "code_repos_not_applied", Lines: 7, Recurring: true, Said: "no space left"},
		{Name: "schedule_claim_failed", Lines: 1}}})
	live("node-b", &coord.NodeStatusRecord{Errors: []coord.NodeError{{Name: "code_repos_not_applied", Lines: 2}}})
	s := Sources{FleetTime: fleettime.New(nil, nil), Work: patternsWork{}, Coord: fleet, NodeStatuses: records}
	want := []advisor.EngineError{{Name: "code_repos_not_applied", Lines: 9, Nodes: 2}}
	if got := s.advisorEvidence(t.Context(), &config.Company{}, time.Now()); got.ErrorsUnread ||
		!reflect.DeepEqual(got.Errors, want) {
		t.Errorf("the Advisor is handed %+v (unread %t), want %+v", got.Errors, got.ErrorsUnread, want)
	}
	live("node-c", nil)
	if got := s.advisorEvidence(t.Context(), &config.Company{}, time.Now()); got.ErrorsUnread ||
		!reflect.DeepEqual(got.Errors, want) || !slices.Equal(got.ErrorsSilent, []string{"node-c"}) {
		t.Errorf("with a node that has said nothing yet the Advisor is handed %+v, silent %q (unread %t), want %+v "+
			"and node-c silent", got.Errors, got.ErrorsSilent, got.ErrorsUnread, want)
	}
}

// THE ADVISOR IS HANDED WHICH ALARMS STAY, AND WHERE. An alarm is the fleet's once any node
// says it stays, on the nodes that say so. One that has cleared is still handed over until
// its run is over, unless it stays on another node. A model's and a tool server's is about the
// thing itself, whichever node says it stays, one that has not stood long enough apart, and
// never one whose own words say all there is to know. A live node whose table has not run is
// named, whatever its heartbeat carries, and a fleet that cannot be read is unread.
//
// Mutations: hand over an alarm that has just been raised; one whose run is over; one both
// standing and cleared; a spent plan's; leave out what another node alone says of a tool
// server; take a silent node for a quiet one, or the failed read for a fleet with no alarm.
func TestTheAdvisorIsHandedWhichAlarmsStay(t *testing.T) {
	t.Parallel()
	backend := StillLeases()
	since := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	stays := func(kind string) coord.AlarmMark { return coord.AlarmMark{Kind: kind, Since: since, Settled: true} }
	for node, status := range map[string]*coord.NodeStatus{
		"data-0": {AlarmsEvaluated: true, Alarms: []coord.AlarmMark{stays("volume_low"), {Kind: "apply_lag", Since: since}},
			AlarmsLapsed: []coord.AlarmLapse{{Kind: "clock_skew"}, {Kind: "wal_large", Settled: true}}},
		"data-1": {AlarmsEvaluated: true, Alarms: []coord.AlarmMark{{Kind: "volume_low", Since: since}},
			AlarmsLapsed: []coord.AlarmLapse{{Kind: "feed_stopped", Settled: true}}},
		"data-2":  {AlarmsEvaluated: true, Alarms: []coord.AlarmMark{stays("wal_large"), stays("volume_low")}},
		"data-3":  {Alarms: []coord.AlarmMark{stays("log_stopped")}},
		"seats-1": nil,
	} {
		var meta map[string]any
		if status != nil {
			meta = map[string]any{coord.StatusKey: status.Meta()}
		}
		if _, _, err := backend.TryAcquire(t.Context(), coord.NodeResource(node), coord.AcquireOptions{
			Owner: node + ":1", TTL: time.Minute, Meta: meta}); err != nil {
			t.Fatal(err)
		}
	}
	run := func(kind statelog.Kind, entry string, stands, settled bool) coord.AlarmRun {
		return coord.AlarmRun{Kind: string(kind), Entry: entry, Since: since, Stands: stands, Settled: settled}
	}
	// WHAT data-2 SAYS OF THEM, and this node of the same and one more.
	fleet := coordmemory.NewFleet()
	if err := coordtest.PutNodeStatus(t.Context(), fleet, coord.NodeStatusRecord{Node: "data-2", Epoch: 1,
		Alarms: &coord.AlarmRuns{Runs: []coord.AlarmRun{run(statelog.KindMCPServerFailing, "linear", true, true),
			run(statelog.KindLLMSignInRefused, "codex", true, false)}}}); err != nil {
		t.Fatal(err)
	}
	s := Sources{FleetTime: fleettime.New(nil, nil), Work: patternsWork{}, Coord: backend, NodeStatuses: fleet,
		NodeID: "data-0", AlarmRuns: func() *coord.AlarmRuns {
			return &coord.AlarmRuns{Runs: []coord.AlarmRun{run(statelog.KindLLMLimit, "claude", true, true),
				run(statelog.KindLLMSignInRefused, "codex", true, false),
				run(statelog.KindMCPServerFailing, "github", false, true)}}
		}}
	worded := func(kind string, nodes ...string) advisor.FleetAlarm {
		title, person, _ := statelog.PersonWords(statelog.Kind(kind))
		return advisor.FleetAlarm{AlarmID: advisor.AlarmID{Kind: kind}, Title: title, Person: person, Nodes: nodes}
	}
	server := func(name string) advisor.Subject { return advisor.Subject{Kind: advisor.SubjectToolServer, Name: name} }
	linear := worded("mcp_server_failing")
	linear.Of = server("linear")
	want := advisor.FleetAlarms{Settled: []advisor.FleetAlarm{worded("volume_low", "data-0", "data-2"),
		worded("wal_large", "data-2"), linear},
		Lapsed: []advisor.AlarmID{{Kind: "feed_stopped"}, {Kind: "mcp_server_failing", Of: server("github")}},
		Begun: []advisor.AlarmID{{Kind: "llm_sign_in_refused",
			Of: advisor.Subject{Kind: advisor.SubjectModel, Name: "codex"}}},
		Silent: []string{"data-3", "seats-1"}}
	if got := s.advisorEvidence(t.Context(), &config.Company{}, time.Now()); got.FleetAlarmsUnread ||
		!reflect.DeepEqual(got.Alarms, want) {
		t.Errorf("the Advisor is handed %+v (unread %t), want %+v", got.Alarms, got.FleetAlarmsUnread, want)
	}
	s.Coord = nil
	if got := s.advisorEvidence(t.Context(), &config.Company{}, time.Now()); !got.FleetAlarmsUnread {
		t.Errorf("a fleet that could not be read handed the Advisor %+v as read", got.Alarms)
	}
}

// EVERY ALARM HAS ONE WAY TO ITS OWNER: a finding of its own, about the servers it stands on
// or about the one thing it is of, a class that is raised off the same condition, or its own
// words, which say all there is to know. An alarm added to the table is
// found as one until somebody gives it another way. Those that halt work block the company.
//
// Mutations: leave a kind out of all three; find one twice; hand over which halt work wrong.
func TestEveryAlarmHasOneWayToItsOwner(t *testing.T) {
	t.Parallel()
	elsewhere := map[statelog.Kind]advisor.Class{
		statelog.KindBackupAge:    advisor.ClassNoVerifiedBackup,
		statelog.KindPoolStarved:  advisor.ClassPoolWaits,
		statelog.KindBoxRoomHeld:  advisor.ClassBoxRoomHeld,
		statelog.KindBoxQuotaHeld: advisor.ClassBoxQuotaHeld,
	}
	for _, kind := range statelog.Kinds() {
		about, node, runs := string(kind), nodeAlarms{node: "data-0", said: true}, &coord.AlarmRuns{}
		if statelog.AboutOf(kind) == "" {
			node.marks = []coord.AlarmMark{{Kind: string(kind), Settled: true}}
		} else {
			about = "x"
			runs.Runs = []coord.AlarmRun{{Kind: string(kind), Entry: about, Stands: true, Settled: true}}
		}
		answer := advisor.ReadWithEvidence(advisor.Inputs{Company: &config.Company{}, Revision: "r1"},
			advisor.Evidence{Until: time.Now(), Alarms: standing([]nodeAlarms{node}, runs)})
		var found []advisor.Severity
		for _, f := range answer.Findings {
			if f.Class == advisor.ClassEngineAlarm && advisor.AlarmOf(f) == string(kind) && f.Subject.Name == about {
				found = append(found, f.Severity)
			}
		}
		var want []advisor.Severity
		if _, other := elsewhere[kind]; !other && !statelog.Known(kind) {
			want = []advisor.Severity{advisor.SeverityCosts}
			if statelog.Halts(kind) {
				want = []advisor.Severity{advisor.SeverityBlocks}
			}
		}
		if !slices.Equal(found, want) {
			t.Errorf("%s is found as %q, want %q", kind, found, want)
		}
	}
	for kind, class := range elsewhere {
		if !slices.Contains(advisor.EvidenceClasses(), class) {
			t.Errorf("%s is left to %s, which no run finds", kind, class)
		}
	}
}

// BACKUPS ARE BESIDE THEIR DATA ONLY WHERE NO NODE COPIES ANY: one that does holds the
// whole company, whatever the others do, and an operator whose word the company goes by
// takes them off themselves. A node with none yet has nothing beside anything, and one
// that has not said may be the one that copies.
//
// Mutations: ask it of every node; name a node that has taken none; name any beside a
// silent one.
func TestBackupsAreBesideTheirDataWhereNoNodeCopiesAny(t *testing.T) {
	t.Parallel()
	off := (*coord.BackupSchedule)(nil)
	none, held := &coord.BackupSchedule{}, &coord.BackupSchedule{Kept: 5}
	copied := &coord.BackupSchedule{Kept: 5, Copies: &coord.BackupCopies{Where: "s3://acme-backups/data-1/"}}
	silent := &coord.BackupSchedule{}
	for name, tc := range map[string]struct {
		nodes []*coord.BackupSchedule
		floor config.BackupFloor
		want  []string
	}{
		"a node on its own":          {[]*coord.BackupSchedule{held}, "", []string{"data-0"}},
		"one that has taken none":    {[]*coord.BackupSchedule{none}, "", nil},
		"no schedule anywhere":       {[]*coord.BackupSchedule{off, off}, "", nil},
		"some of three":              {[]*coord.BackupSchedule{held, off, held}, config.BackupFloorEngine, []string{"data-0", "data-2"}},
		"one of two copies its own":  {[]*coord.BackupSchedule{held, copied}, "", nil},
		"one of two has not said":    {[]*coord.BackupSchedule{held, silent}, "", nil},
		"an operator takes them off": {[]*coord.BackupSchedule{held}, config.BackupFloorOperator, nil},
	} {
		fleet, records := StillLeases(), coordmemory.NewFleet()
		for i, backups := range tc.nodes {
			node := fmt.Sprintf("data-%d", i)
			lease, _, err := fleet.TryAcquire(t.Context(), coord.NodeResource(node), coord.AcquireOptions{
				Owner: node + ":1", TTL: time.Minute,
				Meta: map[string]any{"roles": []string{string(placement.RoleData)}}})
			if err != nil || lease == nil {
				t.Fatalf("%s: claim %s's presence: %v, %v", name, node, lease, err)
			}
			if backups == silent {
				continue
			}
			if err := coordtest.PutNodeStatus(t.Context(), records, coord.NodeStatusRecord{Node: node,
				Epoch: lease.Epoch, At: time.Now(), Backups: backups}); err != nil {
				t.Fatal(err)
			}
		}
		s := Sources{FleetTime: fleettime.New(nil, nil), Coord: fleet, NodeStatuses: records, BackupFloor: tc.floor}
		if got, err := s.ownBackups(t.Context()); err != nil || !slices.Equal(got.Beside, tc.want) {
			t.Errorf("%s: the backups of %v are beside their data (%v), want those of %v", name, got.Beside, err, tc.want)
		}
	}
}

// registeredClients is the OAuth clients a person registered, as the engine
// reads them, or the read's failure.
type registeredClients struct {
	clients  []notice.RegisteredClient
	callback string
	err      error
}

func (r registeredClients) RegisteredClients(context.Context) ([]notice.RegisteredClient, error) {
	return r.clients, r.err
}
func (r registeredClients) CallbackURL() string { return r.callback }

// THE NOTICES NAME THE CLIENTS A MOVED ADDRESS LEFT BEHIND, read off the grants
// at each answer against this node's callback; grants that cannot be read are
// named `oauth_grants`, never answered as nothing stale.
//
// Mutation: drop the redirect notices from the answer, or swallow the read's
// error, and the case goes red.
func TestTheAdvisorNoticesNameTheClientsAMovedAddressLeftBehind(t *testing.T) {
	t.Parallel()
	const now = "https://crewlet.example.com/webhooks/mcp-oauth"
	stale := notice.RegisteredClient{Vendor: notice.VendorMCP, ID: "search-client", Label: "search",
		Uses:     []notice.ClientUse{{Name: "search", Title: "search"}},
		Redirect: "https://old-tunnel.example.com/webhooks/mcp-oauth", At: time.Now()}
	answer := func(r registeredClients) AdvisorNotices {
		t.Helper()
		got, err := Sources{FleetTime: fleettime.New(nil, nil), Advisor: noticeLog{}, OAuthClients: r}.advisorNotices(t.Context(), Params{})
		if err != nil {
			t.Fatal(err)
		}
		return got.(AdvisorNotices)
	}
	moved := func(a AdvisorNotices) []notice.Notice {
		return slices.DeleteFunc(slices.Clone(a.Notices), func(n notice.Notice) bool {
			return n.Class != notice.ClassOAuthRedirectMoved
		})
	}
	got := answer(registeredClients{clients: []notice.RegisteredClient{stale}, callback: now})
	if m := moved(got); len(m) != 1 || m[0].Redirect == nil || m[0].Redirect.URI != now ||
		len(m[0].Redirect.Clients) != 1 || slices.Contains(got.Unread, UnreadOAuthGrants) {
		t.Errorf("the notices are %+v (unread %v), want the redirect notice naming search", m, got.Unread)
	}
	got = answer(registeredClients{err: errors.New("the store blinked"), callback: now})
	if m := moved(got); len(m) != 0 || !slices.Contains(got.Unread, UnreadOAuthGrants) {
		t.Errorf("with the grants unread the notices are %+v (unread %v), want none and %q named",
			m, got.Unread, UnreadOAuthGrants)
	}
}

// emailBudgets is the budgets of a company's emails, or the failure to read them.
type emailBudgets struct {
	budgets []engine.EmailBudget
	err     error
}

func (emailBudgets) EmailState(context.Context) (engine.EmailState, error) {
	return engine.EmailState{}, nil
}
func (b emailBudgets) EmailBudgets(context.Context) ([]engine.EmailBudget, error) {
	return b.budgets, b.err
}

// A SPENT EMAIL BUDGET TELLS THE ADMINISTRATORS while its window lasts, whichever half of it is used
// up, and one that has room left says nothing. Emails that cannot be read are named `emails`, never
// answered as nothing spent.
//
// Mutation: tell one that is nearly used up, leave out the half of new writers, or swallow the error.
func TestASpentEmailBudgetTellsTheAdmins(t *testing.T) {
	t.Parallel()
	answer := func(b emailBudgets) (spent []notice.Notice, unread bool) {
		t.Helper()
		got, _ := Sources{FleetTime: fleettime.New(nil, nil), Advisor: noticeLog{}, Email: b}.platformNotices(t.Context())
		return slices.DeleteFunc(got.Notices, func(n notice.Notice) bool { return n.Class != notice.ClassEmailBudgetSpent }),
			slices.Contains(got.Unread, UnreadEmails)
	}
	room := func(left int, state types.BudgetState) engine.EmailRoom {
		return engine.EmailRoom{Used: 10 - left, Limit: 10, Left: left, State: state}
	}
	ends := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	of := func(agent, counts string, all, half engine.EmailRoom) engine.EmailBudget {
		return engine.EmailBudget{Agent: agent, Counts: counts, Period: period.Day, ResetsAt: ends, EmailRoom: all, New: half, Setting: "x"}
	}
	ok, near, none := room(9, types.BudgetOK), room(1, types.BudgetNear), room(0, types.BudgetRefusing)
	spent, unread := answer(emailBudgets{budgets: []engine.EmailBudget{of("", "received", none, none), of("", "sent", near, ok),
		of("maya", "sent", near, none), of("ben", "received", ok, ok)}})
	var said []string
	for _, n := range spent {
		said = append(said, n.Subject.Seat+"/"+n.Subject.Name+": "+n.Title)
	}
	if want := []string{"/received-day-2026-12-29: No more emails come in today",
		"maya/maya-new-sent-day-2026-12-29: No more emails from new writers come in for maya today"}; !slices.Equal(said, want) || unread {
		t.Errorf("the notices are %q (the emails unread: %t), want %q", said, unread, want)
	}
	if spent, unread := answer(emailBudgets{err: errors.New("the store blinked")}); len(spent) != 0 || !unread {
		t.Errorf("with the emails unread the notices are %+v and %q is named: %t, want none and named", spent, UnreadEmails, unread)
	}
}
