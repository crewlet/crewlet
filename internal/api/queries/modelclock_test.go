package queries_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
)

// clockedFleet is backend's status store, its clock reading *stamped: what
// stamps the rows a case writes and what the pages judge them at.
func clockedFleet(backend coord.Backend, stamped *time.Time) {
	fleet := coordmemory.NewFleet()
	fleet.Clock = func() time.Time { return *stamped }
	recordsBeside.Store(backend, fleet)
}

// bothPages is the Models page's entry key and the Fleets view's member key
// of fleet opus, both read by a reader whose own clock reads reader.
func bothPages(t *testing.T, backend coord.Backend, key string, reader time.Time) (queries.ModelEntry,
	queries.FleetMember) {
	t.Helper()
	s := llmFleetSources(t, backend, nil)
	s.Now = func() time.Time { return reader }
	entry := entryOf(t, answer(t, s, "llm_entries", nil).(queries.ModelEntriesAnswer), key)
	for _, m := range llmFleetNamed(t, llmFleetsOf(t, s), "opus").Members {
		if m.Entry == key {
			return entry, m
		}
	}
	t.Fatalf("no member %s in opus", key)
	return entry, queries.FleetMember{}
}

// limitOn is entry's window, false where it shows none.
func limitOn(e queries.ModelEntry, window string) (queries.ModelLimit, bool) {
	for _, l := range e.Limits {
		if l.Window == window {
			return l, true
		}
	}
	return queries.ModelLimit{}, false
}

// A READER AN HOUR OFF ITS WRITER IS NEVER EARLY ON STALE OR TURNOVER, on the
// Models page or the Fleets view: a reading is aged, and its window run down,
// from its row's stamp on the node status bucket's clock, so a reading heard
// twenty minutes before its row goes stale ten minutes of the bucket's clock
// after the stamp and not a second before, and a window with ten minutes left
// turns over then, whatever the writer's Seen and ResetsAt or the reader's
// own clock say. Both pages read it alike, since the Fleets view restates what
// the page judged.
//
// Mutation: judge Stale by the reader's clock against Seen, keep At(now) in
// limitOf, or keep the raw Seen or ResetsAt in entrySignals, and this is red.
func TestAReaderAnHourOffItsWriterIsNeverEarlyOnStaleOrTurnover(t *testing.T) {
	t.Parallel()
	for _, skew := range []time.Duration{time.Hour, -time.Hour} {
		backend := queries.StillLeases()
		stamped := pinned
		clockedFleet(backend, &stamped)
		writer, full, in := pinned.Add(skew), 1.0, 10*time.Minute
		far := 2 * time.Hour
		presentNodeAsWritten(t, backend, "node-a", &coord.NodeStatusRecord{Models: []coord.ModelStatus{
			{Key: "max", SignIn: "token", Resolves: true, Limits: []coord.ModelLimit{{Window: "session", Hours: 5,
				State: "reached", Used: &full, Seen: writer.Add(-20 * time.Minute), SeenAgo: 20 * time.Minute,
				ResetsAt: writer.Add(far), ResetsIn: &far}}},
			{Key: "team", SignIn: "token", Resolves: true, Limits: []coord.ModelLimit{{Window: "session", Hours: 5,
				State: "reached", Used: &full, Seen: writer, ResetsAt: writer.Add(in), ResetsIn: &in}}},
		}})
		for _, step := range []struct {
			after       time.Duration
			stale, over bool
		}{
			{10*time.Minute - time.Second, false, false},
			{10 * time.Minute, false, true},
			{10*time.Minute + time.Second, true, true},
		} {
			stamped = pinned.Add(step.after)
			reader := pinned.Add(step.after - skew)
			maxEntry, maxMember := bothPages(t, backend, "max", reader)
			l, ok := limitOn(maxEntry, "session")
			if !ok || l.Stale != step.stale || l.State != "reached" {
				t.Errorf("writer %v off, %v after the stamp: max's window on the page is %+v (%v), want stale %v",
					skew, step.after, l, ok, step.stale)
			}
			if limited := maxMember.State == "limit"; limited == step.stale {
				t.Errorf("writer %v off, %v after the stamp: max in the fleet is %s, want limited while fresh (%v)",
					skew, step.after, maxMember.State, !step.stale)
			}
			teamEntry, teamMember := bothPages(t, backend, "team", reader)
			l, ok = limitOn(teamEntry, "session")
			if turned := ok && l.State == "ok" && l.Used == nil; turned != step.over {
				t.Errorf("writer %v off, %v after the stamp: team's window on the page is %+v (%v), want turned "+
					"over %v", skew, step.after, l, ok, step.over)
			}
			if limited := teamMember.State == "limit"; limited == step.over {
				t.Errorf("writer %v off, %v after the stamp: team in the fleet is %s, want limited until it "+
					"turns over (%v)", skew, step.after, teamMember.State, !step.over)
			}
			if !step.over && (teamMember.Until == nil || !teamMember.Until.Equal(reader.Add(in-step.after))) {
				t.Errorf("writer %v off, %v after the stamp: team has room again at %v, want the reader's now "+
					"plus what is left", skew, step.after, teamMember.Until)
			}
		}
	}
}

// THE NEWEST WINDOW ACROSS TWO NODES IS THE YOUNGER BY AGE on the node status
// bucket's clock, even where its writer's Seen is the older: a reading heard
// five minutes before its row on a writer an hour behind beats one heard
// twenty minutes before its row on a writer an hour ahead, on the page and in
// the fleet's share.
//
// Mutation: pick the newest across nodes by Seen, and this is red.
func TestTheNewestWindowAcrossNodesIsTheYoungerByAge(t *testing.T) {
	t.Parallel()
	backend := queries.StillLeases()
	stamped := pinned
	clockedFleet(backend, &stamped)
	ahead, behind := pinned.Add(time.Hour), pinned.Add(-time.Hour)
	presentNodeAsWritten(t, backend, "node-a", &coord.NodeStatusRecord{Models: []coord.ModelStatus{
		{Key: "max", SignIn: "token", Resolves: true, Limits: []coord.ModelLimit{{Window: "weekly", State: "ok",
			Used: used(0.5), Seen: ahead.Add(-20 * time.Minute), SeenAgo: 20 * time.Minute}}},
	}})
	presentNodeAsWritten(t, backend, "node-b", &coord.NodeStatusRecord{Models: []coord.ModelStatus{
		{Key: "max", SignIn: "token", Resolves: true, Limits: []coord.ModelLimit{{Window: "weekly", State: "ok",
			Used: used(0.7), Seen: behind.Add(-5 * time.Minute), SeenAgo: 5 * time.Minute}}},
	}})
	entry, member := bothPages(t, backend, "max", pinned)
	if l, ok := limitOn(entry, "weekly"); !ok || l.Used == nil || *l.Used != 0.7 ||
		!l.Seen.Equal(behind.Add(-5*time.Minute)) {
		t.Errorf("max's weekly window on the page is %+v (%v), want node-b's, the younger, its Seen shown", l, ok)
	}
	if member.Share == nil || *member.Share != 70 {
		t.Errorf("max's share in the fleet is %v, want node-b's 70", deref(member.Share))
	}
}

// A REFUSAL AND AN ANSWER ON TWO NODES ARE ORDERED BY AGE, alike on the Models
// page and in the Fleets view (and in the model alarms, internal/engine's
// TestARefusalIsOrderedAgainstAnAnswerByAgeOnTheStatusBucketsClock): an
// answer older than the refusal on a writer an hour ahead leaves the sign-in
// refused, a younger one on a writer an hour behind signs it back in, and two
// of one age read refused. The order can flip only for events closer than the
// two rows' writes plus a millisecond of rounding.
//
// Mutation: order them by their instants, or read a tie as answered, on the
// page or in the fleet, and this is red.
func TestARefusalAndAnAnswerOnTwoNodesAreOrderedByAgeOnBothPages(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		skew, ago time.Duration
		refused   bool
	}{
		{"an older answer on a writer an hour ahead", time.Hour, 10 * time.Minute, true},
		{"a younger answer on a writer an hour behind", -time.Hour, 2 * time.Minute, false},
		{"an answer of the refusal's age", time.Hour, 5 * time.Minute, true},
	} {
		backend := queries.StillLeases()
		stamped := pinned
		clockedFleet(backend, &stamped)
		writer := pinned.Add(c.skew)
		presentNodeAsWritten(t, backend, "node-a", &coord.NodeStatusRecord{Models: []coord.ModelStatus{
			{Key: "spare", SignIn: "token", Resolves: true, LastAnswer: writer.Add(-c.ago), AnsweredAgo: c.ago},
		}})
		presentNodeAsWritten(t, backend, "node-b", &coord.NodeStatusRecord{Models: []coord.ModelStatus{
			{Key: "spare", SignIn: "token", Resolves: true, LastFailure: &coord.ModelFailure{Kind: "auth",
				At: pinned.Add(-5 * time.Minute), Ago: 5 * time.Minute, Said: "Invalid token"}},
		}})
		stamped = pinned.Add(time.Minute)
		entry, member := bothPages(t, backend, "spare", pinned.Add(time.Minute-c.skew))
		if got := entry.Health == queries.HealthRejected; got != c.refused {
			t.Errorf("%s: the page reads %s, want refused %v", c.name, entry.Health, c.refused)
		}
		if got := member.State == "signedout" && member.Why == "Its sign-in was refused"; got != c.refused {
			t.Errorf("%s: the fleet reads %s %q, want refused %v", c.name, member.State, member.Why, c.refused)
		}
		if entry.LastFailure == nil || !entry.LastFailure.At.Equal(pinned.Add(-5*time.Minute)) ||
			entry.LastSuccess == nil || !entry.LastSuccess.Equal(writer.Add(-c.ago)) {
			t.Errorf("%s: the page shows failure %+v and answer %v, want the writers' instants", c.name,
				entry.LastFailure, deref(entry.LastSuccess))
		}
	}
}

// A REFUSAL STANDS OVER A FAILURE OF ANOTHER KIND AFTER IT, on the Models page
// and the Fleets view as in the model alarms: a harness one node could not
// start a minute ago says nothing of the sign-in another node had refused five
// minutes ago, after its last answer ten minutes ago. The page still shows the
// newest failure, whatever its kind.
//
// Mutation: judge the refusal by the newest failure of any kind, and this is
// red.
func TestARefusalStandsOverALaterFailureOfAnotherKindOnBothPages(t *testing.T) {
	t.Parallel()
	backend := queries.StillLeases()
	stamped := pinned
	clockedFleet(backend, &stamped)
	presentNodeAsWritten(t, backend, "node-a", &coord.NodeStatusRecord{Models: []coord.ModelStatus{
		{Key: "spare", SignIn: "token", Resolves: true, LastAnswer: pinned.Add(-10 * time.Minute),
			AnsweredAgo: 10 * time.Minute, LastFailure: &coord.ModelFailure{Kind: "auth",
				At: pinned.Add(-5 * time.Minute), Ago: 5 * time.Minute, Said: "Invalid token"}},
	}})
	presentNodeAsWritten(t, backend, "node-b", &coord.NodeStatusRecord{Models: []coord.ModelStatus{
		{Key: "spare", SignIn: "token", Resolves: true, LastFailure: &coord.ModelFailure{Kind: "fatal",
			At: pinned.Add(-time.Minute), Ago: time.Minute, Said: "the harness could not be started"}},
	}})
	entry, member := bothPages(t, backend, "spare", pinned)
	if entry.Health != queries.HealthRejected {
		t.Errorf("the page reads %s, want %s: the refusal is younger than the answer", entry.Health,
			queries.HealthRejected)
	}
	if member.State != "signedout" || member.Why != "Its sign-in was refused" {
		t.Errorf("the fleet reads %s %q, want the refused sign-in", member.State, member.Why)
	}
	if f := entry.LastFailure; f == nil || f.Kind != "fatal" || f.Node != "node-b" {
		t.Errorf("the page shows failure %+v, want node-b's newer harness failure", f)
	}
}

// A SEAT JOB'S NEWEST HOME ACROSS NODES IS THE YOUNGEST BY AGE, and the member
// it names last served that long before the reader's now: a home taken two
// minutes before its row on a writer an hour behind beats one taken ten
// minutes before its row on a writer an hour ahead, so the job's next piece of
// work stays there.
//
// Mutation: pick the newest home by At, and this is red.
func TestASeatJobsNewestHomeIsTheYoungestByAge(t *testing.T) {
	t.Parallel()
	backend := queries.StillLeases()
	stamped := pinned
	clockedFleet(backend, &stamped)
	ahead, behind := pinned.Add(time.Hour), pinned.Add(-time.Hour)
	presentNodeAsWritten(t, backend, "node-a", &coord.NodeStatusRecord{Models: []coord.ModelStatus{
		{Key: "max", SignIn: "token", Resolves: true, Homes: []coord.FleetHome{{Fleet: "opus",
			Subject: "engineer", Job: "execute", At: ahead.Add(-10 * time.Minute), Ago: 10 * time.Minute}}},
	}})
	presentNodeAsWritten(t, backend, "node-b", &coord.NodeStatusRecord{Models: []coord.ModelStatus{
		{Key: "old", SignIn: "token", Resolves: true, Homes: []coord.FleetHome{{Fleet: "opus",
			Subject: "engineer", Job: "execute", At: behind.Add(-2 * time.Minute), Ago: 2 * time.Minute}}},
	}})
	stamped = pinned.Add(time.Minute)
	s := llmFleetSources(t, backend, nil)
	s.Now = func() time.Time { return pinned }
	got := llmFleetsOf(t, s)
	if engineer := assignmentOf(t, got, "engineer"); deref(engineer.Now) != "old" {
		t.Errorf("engineer runs next on %v, want old, its youngest home", deref(engineer.Now))
	}
	for _, m := range llmFleetNamed(t, got, "opus").Members {
		if m.Entry == "old" && (m.LastServedAt == nil || !m.LastServedAt.Equal(pinned.Add(-3*time.Minute))) {
			t.Errorf("old last served %v, want three minutes before the reader's now", deref(m.LastServedAt))
		}
	}
}

// A MEMBER'S WORK IN FLIGHT DATES ITS LAST SERVE BY ITS AGE, restated on the
// reader's now: work that started ten minutes before its row on a writer an
// hour off the store says the member last served ten minutes ago, never fifty
// minutes ahead or seventy behind, whatever the writer's Since says.
//
// Mutation: take the work's Since as written, and this is red.
func TestAMembersWorkInFlightDatesItsLastServeByItsAge(t *testing.T) {
	t.Parallel()
	for _, skew := range []time.Duration{time.Hour, -time.Hour} {
		backend := queries.StillLeases()
		stamped := pinned
		clockedFleet(backend, &stamped)
		writer := pinned.Add(skew)
		presentNodeAsWritten(t, backend, "node-a", &coord.NodeStatusRecord{Models: []coord.ModelStatus{
			{Key: "max", SignIn: "token", Resolves: true, Running: []coord.FleetRunning{{Fleet: "opus",
				Subject: "engineer", Job: "review", Since: writer.Add(-10 * time.Minute), Ago: 10 * time.Minute}}},
		}})
		s := llmFleetSources(t, backend, nil)
		s.Now = func() time.Time { return pinned }
		for _, m := range llmFleetNamed(t, llmFleetsOf(t, s), "opus").Members {
			if m.Entry == "max" && (m.LastServedAt == nil || !m.LastServedAt.Equal(pinned.Add(-10*time.Minute))) {
				t.Errorf("a writer %v off: max last served %v, want ten minutes before the reader's now", skew,
					deref(m.LastServedAt))
			}
		}
	}
}

// A ROW WHOSE WRITER CARRIED NO SPANS (an older build's) IS AGED FROM ITS STAMP
// ALONE AND NEVER TURNS OVER: its reading reads as heard at its row's write,
// so it goes stale late, never early, and its window, whose time left nobody
// said, holds until then and limits nothing once stale.
//
// Mutation: read its reset against the reader's clock, or keep a stale
// reading limiting, and this is red.
func TestARowWithNoSpansGoesStaleLateAndNeverTurnsOver(t *testing.T) {
	t.Parallel()
	backend := queries.StillLeases()
	stamped := pinned
	clockedFleet(backend, &stamped)
	presentNodeAsWritten(t, backend, "node-a", &coord.NodeStatusRecord{Models: []coord.ModelStatus{
		{Key: "max", SignIn: "token", Resolves: true, Limits: []coord.ModelLimit{{Window: "session", Hours: 5,
			State: "reached", Used: used(1), Seen: pinned.Add(-time.Hour), ResetsAt: pinned.Add(time.Minute)}}},
	}})
	for after, limited := range map[time.Duration]bool{
		30 * time.Minute: true, 30*time.Minute + time.Second: false,
	} {
		stamped = pinned.Add(after)
		entry, member := bothPages(t, backend, "max", pinned.Add(after))
		l, ok := limitOn(entry, "session")
		if !ok || l.State != "reached" || l.Stale == limited {
			t.Errorf("%v after the stamp: the page shows %+v (%v), want reached, stale %v", after, l, ok, !limited)
		}
		if got := member.State == "limit"; got != limited {
			t.Errorf("%v after the stamp: the fleet reads max %s, want limited %v", after, member.State, limited)
		}
		if limited && member.Until != nil {
			t.Errorf("%v after the stamp: max has room again at %v, want unknown", after, *member.Until)
		}
	}
}
