package notice_test

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/notice"
	"github.com/crewlet/crewlet/internal/statelog"
)

var t0 = time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)

func marks(node string, kinds map[string]time.Time) notice.NodeAlarms {
	n := notice.NodeAlarms{Node: node}
	for kind, since := range kinds {
		n.Marks = append(n.Marks, coord.AlarmMark{Kind: kind, Since: since})
	}
	return n
}

// on is what the nodes say of themselves, and nothing of a model or a tool server.
func on(nodes ...notice.NodeAlarms) notice.Alarms { return notice.Alarms{Nodes: nodes} }

func alarm(kind string, since time.Time, nodes ...string) notice.Notice {
	title, person, _ := statelog.PersonWords(statelog.Kind(kind))
	return notice.Notice{Class: string(advisor.ClassEngineAlarm), Alarm: kind,
		Subject: advisor.Subject{Kind: advisor.SubjectAlarm, Name: kind},
		Since:   since, Nodes: nodes, Title: title, Person: person}
}

// about is the notice of kind about one model or tool server.
func about(kind statelog.Kind, of advisor.Subject, since time.Time) notice.Notice {
	n := alarm(string(kind), since)
	n.Subject, n.Title = of, n.Title+": "+of.Name
	return n
}

func model(name string) advisor.Subject {
	return advisor.Subject{Kind: advisor.SubjectModel, Name: name}
}

func toolServer(name string) advisor.Subject {
	return advisor.Subject{Kind: advisor.SubjectToolServer, Name: name}
}

// AN ALARM'S NOTICE SAYS WHAT IS WRONG IN ITS KIND'S WORDS, and a kind this
// build does not raise is still a notice, with no words rather than a guess.
// Mutation: drop the words from FromAlarms, or fill them for an unknown kind.
func TestAnAlarmsNoticeCarriesItsKindsWords(t *testing.T) {
	t.Parallel()
	backup := string(statelog.KindBackupAge)
	got := notice.FromAlarms(notice.Alarms{Nodes: []notice.NodeAlarms{marks("node-a",
		map[string]time.Time{"apply_lag": t0, backup: t0, "a_newer_kind": t0})},
		Company: []coord.AlarmRun{{Kind: "a_newer_kind_about_something", Entry: "x", Since: t0, Stands: true}}},
		t0.Add(notice.AlarmAfter))
	if len(got) != 4 {
		t.Fatalf("four standing alarms give %d notices, want 4: %+v", len(got), got)
	}
	for _, n := range got {
		title, person, known := statelog.PersonWords(statelog.Kind(n.Alarm))
		if n.Title != title || n.Person != person {
			t.Errorf("%s's notice says %q, %q, want %q, %q", n.Alarm, n.Title, n.Person, title, person)
		}
		if known == (n.Title == "") {
			t.Errorf("%s's notice says %q, and the kind is known to this build: %v", n.Alarm, n.Title, known)
		}
		if !known && n.Subject != (advisor.Subject{Kind: advisor.SubjectAlarm, Name: n.Alarm}) {
			t.Errorf("%s's notice is about %+v, which this build cannot tell", n.Alarm, n.Subject)
		}
	}
}

// AN ALARM ABOUT A MODEL OR A TOOL SERVER IS THAT ONE'S NOTICE, NAMED: two servers down are
// two notices, each dated from its own raise and past the threshold on its own, and a server
// with two alarms has one of each. None names a node, and one that has only just cleared is
// none.
//
// Mutations, each red: raise a cleared one; one notice for a kind, however many it is about;
// one for a server, however many alarms it has; leave the name out of the words; name a tool
// server as a model.
func TestAnAlarmAboutAModelOrAToolServerIsThatOnesNotice(t *testing.T) {
	t.Parallel()
	const down, slow, refused = statelog.KindMCPServerFailing, statelog.KindMCPServerWaitingLong, statelog.KindLLMSignInRefused
	run := func(kind statelog.Kind, name string, since time.Duration, stands bool) coord.AlarmRun {
		return coord.AlarmRun{Kind: string(kind), Entry: name, Since: t0.Add(since), Stands: stands, Settled: true}
	}
	alarms := notice.Alarms{Company: []coord.AlarmRun{run(down, "linear", 0, true), run(down, "github", time.Minute, true),
		run(slow, "linear", 0, true), run(refused, "claude", 0, true), run(down, "slack", 0, false)}}
	at := func(after time.Duration) []notice.Notice {
		return notice.FromAlarms(alarms, t0.Add(notice.AlarmAfter+after))
	}
	first := []notice.Notice{about(refused, model("claude"), t0), about(down, toolServer("linear"), t0),
		about(slow, toolServer("linear"), t0)}
	if got := at(0); !reflect.DeepEqual(got, first) {
		t.Errorf("at the first's threshold the notices are\n%+v\nwant\n%+v", got, first)
	}
	if got, want := at(time.Minute), append(first, about(down, toolServer("github"), t0.Add(time.Minute))); !reflect.DeepEqual(got, want) {
		t.Errorf("at the last's threshold the notices are\n%+v\nwant\n%+v", got, want)
	}
	if got, want := at(0)[1].Title, "A tool server is down: linear"; got != want {
		t.Errorf("a tool server's notice says %q, want %q", got, want)
	}
}

// EVERY KIND THAT NAMES A MODEL OR A TOOL SERVER HAS A SUBJECT TO NAME IT BY, so a new kind
// of thing an alarm is about is not told as the alarm alone.
//
// Mutation: leave one of [statelog.About]'s out of the subjects.
func TestEveryAlarmsSubjectIsWhatItIsAbout(t *testing.T) {
	t.Parallel()
	kinds := statelog.PerEntryKinds()
	if len(kinds) == 0 {
		t.Fatal("premise: the table has no alarm about a model or a tool server")
	}
	for _, kind := range kinds {
		of := notice.SubjectOf(coord.AlarmRun{Kind: string(kind), Entry: "x"})
		if of.Kind == advisor.SubjectAlarm || of.Name != "x" {
			t.Errorf("%s about %q, a %s, is said to be about %+v", kind, "x", statelog.AboutOf(kind), of)
		}
	}
}

// AN ALARM PAST ITS THRESHOLD REACHES THE ADMINISTRATORS ONCE: one notice per
// kind however many nodes report it and however often it is read, opened at the
// earliest raise; below the threshold, or with no known raise, it is no notice.
func TestAnAlarmPastItsThresholdReachesTheAdministratorsOnce(t *testing.T) {
	t.Parallel()
	past := t0.Add(notice.AlarmAfter)
	fleet := on(
		marks("node-b", map[string]time.Time{"apply_lag": t0.Add(time.Minute)}),
		marks("node-a", map[string]time.Time{"apply_lag": t0, "volume_low": t0.Add(time.Minute), "wal_large": {}}),
	)
	want := []notice.Notice{alarm("apply_lag", t0, "node-a", "node-b")}
	for range 100 {
		if got := notice.FromAlarms(fleet, past); !reflect.DeepEqual(got, want) {
			t.Fatalf("at the threshold the notices are\n%+v\nwant\n%+v", got, want)
		}
	}
	if got := notice.FromAlarms(fleet, past.Add(-time.Second)); len(got) != 0 {
		t.Errorf("a second before the threshold the notices are %+v, want none", got)
	}
	later := past.Add(time.Minute)
	want = []notice.Notice{alarm("apply_lag", t0, "node-a", "node-b"), alarm("volume_low", t0.Add(time.Minute), "node-a")}
	if got := notice.FromAlarms(fleet, later); !reflect.DeepEqual(got, want) {
		t.Errorf("past both thresholds the notices are\n%+v\nwant\n%+v", got, want)
	}
}

// AN ALARM THAT HALTS WORK REACHES THEM AS IT IS RAISED, since waiting is what no time
// ends: it is told at the first read, and with no known raise too.
//
// Mutation: hold it to the threshold of the others.
func TestAnAlarmThatHaltsWorkWaitsForNothing(t *testing.T) {
	t.Parallel()
	stopped, blocked := string(statelog.KindLogStopped), string(statelog.KindExecutorResumeBlocked)
	fleet := on(marks("node-a", map[string]time.Time{stopped: t0, "apply_lag": t0, blocked: {}}))
	want := []notice.Notice{alarm(stopped, t0, "node-a"), alarm(blocked, time.Time{}, "node-a")}
	if got := notice.FromAlarms(fleet, t0); !reflect.DeepEqual(got, want) {
		t.Errorf("as they are raised the notices are\n%+v\nwant\n%+v", got, want)
	}
}

// A PLATFORM NOTICE CLEARS WITH ITS CONDITION: the next read of a fleet whose
// alarm cleared holds no notice, and a later raise is a new notice from its own
// instant once it is past the threshold.
func TestAPlatformNoticeClearsWithItsCondition(t *testing.T) {
	t.Parallel()
	now := t0.Add(notice.AlarmAfter)
	if got := notice.FromAlarms(on(marks("node-a", map[string]time.Time{"apply_lag": t0})), now); len(got) != 1 {
		t.Fatalf("a standing alarm gives %d notices, want 1", len(got))
	}
	if got := notice.FromAlarms(on(notice.NodeAlarms{Node: "node-a"}), now); len(got) != 0 {
		t.Errorf("a cleared alarm gives %+v, want no notice", got)
	}
	raised := now.Add(time.Minute)
	again := on(marks("node-a", map[string]time.Time{"apply_lag": raised}))
	if got := notice.FromAlarms(again, raised.Add(time.Minute)); len(got) != 0 {
		t.Errorf("a new raise below the threshold gives %+v, want none", got)
	}
	want := []notice.Notice{alarm("apply_lag", raised, "node-a")}
	if got := notice.FromAlarms(again, raised.Add(notice.AlarmAfter)); !reflect.DeepEqual(got, want) {
		t.Errorf("a new raise past the threshold gives %+v, want %+v", got, want)
	}
}

// THE BACKUP ALARM IS THE ADVISOR'S FINDING, NOT A SECOND NOTICE: its notice
// carries the class and subject the advisor's own finding has, so the dashboard
// attaches that fix, and its alarm kind, for a reader without the finding; the
// finding read off the same alarm adds no notice.
func TestTheBackupAlarmIsTheAdvisorsFinding(t *testing.T) {
	t.Parallel()
	found := advisor.Detect(advisor.Evidence{Until: t0, Backup: advisor.Backup{Standing: true, Logs: 2}}, nil)
	if len(found) != 1 {
		t.Fatalf("a standing backup alarm raises %d findings, want 1", len(found))
	}
	backup := string(statelog.KindBackupAge)
	got := notice.FromAlarms(on(marks("node-a", map[string]time.Time{backup: t0})), t0.Add(notice.AlarmAfter))
	title, person, _ := statelog.PersonWords(statelog.KindBackupAge)
	want := []notice.Notice{{Class: string(found[0].Class), Subject: found[0].Subject, Since: t0,
		Nodes: []string{"node-a"}, Alarm: backup, Title: title, Person: person}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the backup alarm's notice is\n%+v\nwant the finding's class and subject\n%+v", got, want)
	}
	if got := notice.FromFindings(found); len(got) != 0 {
		t.Errorf("the backup finding adds %+v beside the alarm's notice, want nothing", got)
	}
}

// ONLY A FINDING THAT BLOCKS THE COMPANY AND IS THE OWNER'S TO FIX IS A NOTICE:
// what costs or is worth knowing stays on the advisor's page, and the engine's
// own work never reaches the owner as a to-do.
func TestOnlyAnOwnersBlockingFindingIsANotice(t *testing.T) {
	t.Parallel()
	github := advisor.Subject{Kind: advisor.SubjectIntegration, Name: "GitHub"}
	findings := []advisor.Finding{
		{Class: "integration.awaiting_admin", Severity: advisor.SeverityBlocks, Actor: advisor.ActorOwner, Subject: github},
		{Class: "integration.awaiting_admin", Severity: advisor.SeverityBlocks, Actor: advisor.ActorOwner, Subject: github},
		{Class: "integration.unconfigured", Severity: advisor.SeverityBlocks, Actor: advisor.ActorEngine, Subject: github},
		{Class: "grant.health_unheld", Severity: advisor.SeverityCosts, Actor: advisor.ActorOwner},
		{Class: "schedule.frequent", Severity: advisor.SeverityNote, Actor: advisor.ActorOwner},
	}
	// AN ALARM'S FINDING IS ITS ALARM'S NOTICE, which also says where it stands: two
	// producers of one notice would differ by which was read last.
	findings = append(findings, advisor.Finding{Class: advisor.ClassEngineAlarm, Severity: advisor.SeverityBlocks,
		Actor: advisor.ActorOwner, Subject: advisor.Subject{Kind: advisor.SubjectAlarm, Name: "log_stopped"}})
	want := []notice.Notice{{Class: "integration.awaiting_admin", Subject: github}}
	if got := notice.FromFindings(findings); !reflect.DeepEqual(got, want) {
		t.Errorf("the notices are %+v, want %+v", got, want)
	}
}

// A PLATFORM NOTICE OFFERS NO ANSWER: it says what holds and since when, and
// names the finding whose fix ends it, carrying nothing a reader could answer
// or decide; it ends when its condition does.
func TestAPlatformNoticeOffersNoAnswer(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(alarm("apply_lag", t0, "node-a"))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	got := slices.Sorted(maps.Keys(fields))
	if want := []string{"alarm", "class", "finding", "nodes", "person", "since", "subject", "title"}; !slices.Equal(got, want) {
		t.Errorf("a notice carries %v, want only %v", got, want)
	}
}

// A CONVERSATION THE ENGINE HOLDS IS ONE NOTICE, under its seat and the
// conversation, from when it was held, saying how it failed; one whose seat the
// company no longer has is left to its removal.
func TestAHeldConversationIsANotice(t *testing.T) {
	t.Parallel()
	dev, gone := uuid.New(), uuid.New()
	holds := []coord.ConversationHold{
		{Seat: dev, Conversation: "task:t-1", Kind: notice.CauseContextExhausted, Basis: "b", At: t0},
		{Seat: dev, Conversation: "task:t-3", Kind: notice.CauseOutOfMemory, Basis: "b", At: t0},
		{Seat: dev, Conversation: "schedule/role/r-1/check", Kind: notice.CauseRequestRefused, Basis: "b", At: t0},
		{Seat: gone, Conversation: "task:t-2", Kind: notice.CauseContextExhausted, Basis: "b", At: t0},
	}
	got := notice.FromConversationHolds(holds, func(seat uuid.UUID) (string, bool) { return "dev", seat == dev })
	want := []notice.Notice{
		{Class: notice.ClassConversationHeld, Since: t0, Cause: notice.CauseRequestRefused,
			Subject: advisor.Subject{Kind: advisor.SubjectSeat, Seat: "dev", Name: "schedule/role/r-1/check"}},
		{Class: notice.ClassConversationHeld, Since: t0, Cause: notice.CauseContextExhausted,
			Subject: advisor.Subject{Kind: advisor.SubjectSeat, Seat: "dev", Name: "task:t-1"}},
		{Class: notice.ClassConversationHeld, Since: t0, Cause: notice.CauseOutOfMemory,
			Subject: advisor.Subject{Kind: advisor.SubjectSeat, Seat: "dev", Name: "task:t-3"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the held conversations' notices are %+v, want %+v", got, want)
	}
}

// A DISK HOVERING AT THE LINE STILL REACHES A PERSON. A volume whose free space
// moves around the raise threshold every beat stays one alarm, and one that
// clears past the wider margin and comes back keeps its first raise, so the
// administrators get one notice once the grace has passed since that raise.
//
// Mutation: drop volume_low's wider clear, or the tracker's resumption of a
// run, and a case is red.
func TestAFlappingVolumeAlarmStillReachesTheAdministrators(t *testing.T) {
	t.Parallel()
	const store = 1900 << 20
	free := func(factor float64) int64 { return int64(factor * store) }
	clock := t0
	tracker := statelog.NewTracker(nil, func() time.Time { return clock })
	var said []statelog.AlarmTransition
	tracker.OnTransition("node-a", func(tr statelog.AlarmTransition) { said = append(said, tr) })
	volume := string(statelog.KindVolumeLow)

	// The first ten minutes alternate every beat between short of the raise
	// and short of the clear; then each six minutes spend two past the clear.
	reading := func(at time.Duration, beat int) int64 {
		if at < 10*time.Minute {
			return free([]float64{1.05, 1.18}[beat%2])
		}
		if (at-10*time.Minute)%(6*time.Minute) < 2*time.Minute {
			return free(1.4)
		}
		return free(1.05)
	}
	cleared := 0
	notified := false
	for beat := 0; ; beat++ {
		at := time.Duration(beat) * statelog.AlarmInterval
		if at > 45*time.Minute {
			break
		}
		clock = t0.Add(at)
		up, _ := tracker.Standing()
		tracker.Observe(t.Context(), statelog.Evaluate(statelog.Reading{Up: up,
			FreeBytes: reading(at, beat), StoreBytes: store, StoreVolume: "/var/lib/crewlet"}))
		for _, tr := range said {
			if tr.Change == statelog.TransitionCleared {
				cleared++
			}
		}
		said = said[:0]
		if at < 10*time.Minute && cleared > 0 {
			t.Fatalf("at %v the alarm cleared on a reading short of its clear margin", at)
		}
		marks, _, _ := tracker.Marks()
		got := notice.FromAlarms(on(notice.NodeAlarms{Node: "node-a", Marks: marks}), clock)
		standing := len(marks) > 0
		switch {
		case at < notice.AlarmAfter && len(got) != 0:
			t.Fatalf("at %v, inside the grace, the notices are %+v, want none", at, got)
		case at >= notice.AlarmAfter && standing:
			want := []notice.Notice{alarm(volume, t0, "node-a")}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("at %v the notices are %+v, want one dated from the first raise %+v", at, got, want)
			}
			notified = true
		}
	}
	if cleared < 3 {
		t.Fatalf("the alarm cleared %d times, want the reading past the margin to clear it each cycle", cleared)
	}
	if !notified {
		t.Fatal("no beat past the grace found the alarm standing: the case proves nothing")
	}
}

// A NOTICE NAMES THE FINDING WHOSE FIX ENDS IT, by the finding's class and
// subject, an alarm's and the backup alarm's included; an alarm no finding carries
// names none.
func TestANoticeNamesTheFindingWhoseFixEndsIt(t *testing.T) {
	t.Parallel()
	company := advisor.Subject{Kind: advisor.SubjectCompany}
	backup := advisor.Finding{Class: advisor.ClassNoVerifiedBackup, Subject: company, Title: "No verified backup.",
		Fix: advisor.Fix{Sentence: "Take a backup."}}
	backupAlarm := notice.Notice{Class: string(advisor.ClassNoVerifiedBackup), Subject: company,
		Alarm: string(statelog.KindBackupAge), Since: t0, Nodes: []string{"node-a"}}
	lag := advisor.Finding{Class: advisor.ClassEngineAlarm, Title: "A server is falling behind.",
		Subject: advisor.Subject{Kind: advisor.SubjectAlarm, Name: "apply_lag"}, Fix: advisor.Fix{Sentence: "Look into it."}}
	got := notice.WithFindings([]notice.Notice{backupAlarm, alarm("volume_low", t0, "node-a"), alarm("apply_lag", t0, "node-a")},
		[]notice.Listed{{ID: "f-1", Finding: backup}, {ID: "f-2", Finding: lag}})
	if got[0].Finding == nil || *got[0].Finding != (notice.FindingRef{ID: "f-1", Title: "No verified backup.",
		Fix: "Take a backup."}) {
		t.Errorf("the backup alarm's notice names %+v, want finding f-1", got[0].Finding)
	}
	if got[1].Finding != nil {
		t.Errorf("an alarm no finding carries names %+v", got[1].Finding)
	}
	if got[2].Finding == nil || got[2].Finding.ID != "f-2" {
		t.Errorf("an alarm's notice names %+v, want its own finding f-2", got[2].Finding)
	}
}

// EACH TOOL SERVER'S NOTICE NAMES ITS OWN FINDING: with two down, another's fix would be read
// as the way to mend this one, as another alarm's of the same server would.
//
// Mutations, each red: match a finding by its class and its alarm alone; by its class and its
// subject alone.
func TestEachToolServersNoticeNamesItsOwnFinding(t *testing.T) {
	t.Parallel()
	const down, slow = statelog.KindMCPServerFailing, statelog.KindMCPServerWaitingLong
	of := func(id string, kind statelog.Kind, server string) notice.Listed {
		return notice.Listed{ID: id, Finding: advisor.Finding{Class: advisor.ClassEngineAlarm, Focus: string(kind),
			Subject: toolServer(server)}}
	}
	notices := []notice.Notice{about(down, toolServer("linear"), t0), about(slow, toolServer("linear"), t0),
		about(down, toolServer("github"), t0), about(down, toolServer("slack"), t0)}
	var got []string
	for _, n := range notice.WithFindings(notices, []notice.Listed{of("f-2", slow, "linear"), of("f-3", down, "github"),
		of("f-1", down, "linear")}) {
		if n.Finding == nil {
			got = append(got, "")
			continue
		}
		got = append(got, n.Finding.ID)
	}
	if want := []string{"f-1", "f-2", "f-3", ""}; !slices.Equal(got, want) {
		t.Errorf("the four notices name the findings %q, want %q", got, want)
	}
}
