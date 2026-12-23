package advisor_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/statelog"
)

// readAlarms is a run over a fleet whose alarms are alarms.
func readAlarms(t *testing.T, alarms advisor.FleetAlarms) advisor.Answer {
	t.Helper()
	return advisor.ReadWithEvidence(advisor.Inputs{Company: company(t, stallShape), Revision: "r1",
		Integrations: []integration.State{}}, advisor.Evidence{Until: monday, Alarms: alarms})
}

// stays is kind, staying on nodes, as the alarm table words it.
func stays(kind string, nodes ...string) advisor.FleetAlarm {
	title, person, _ := statelog.PersonWords(statelog.Kind(kind))
	return advisor.FleetAlarm{Kind: kind, Title: title, Person: person, Halts: statelog.Halts(statelog.Kind(kind)),
		Nodes: nodes}
}

// alarmsFound is the kind of each alarm answer finds.
func alarmsFound(answer advisor.Answer) (out []string) {
	for _, f := range answer.Findings {
		if f.Class == advisor.ClassEngineAlarm {
			out = append(out, f.Subject.Name)
		}
	}
	slices.Sort(out)
	return out
}

// AN ALARM THAT STAYS IS ONE FINDING, however many servers it stays on, in the alarm
// table's own words, the owner's to have looked into. One that halts work blocks the
// company; any other costs it. A server more is the same finding, since what a person
// dismissed or is looking into is the alarm.
//
// Mutations: a finding per server; the servers in the key; one severity for all.
func TestAnAlarmThatStaysIsOneFinding(t *testing.T) {
	t.Parallel()
	const low, stopped = string(statelog.KindVolumeLow), string(statelog.KindLogStopped)
	on := func(nodes ...string) advisor.FleetAlarms {
		return advisor.FleetAlarms{Settled: []advisor.FleetAlarm{stays(low, nodes...), stays(stopped, "data-0")}}
	}
	answer := readAlarms(t, on("data-0", "data-1"))
	if got := alarmsFound(answer); !slices.Equal(got, []string{stopped, low}) {
		t.Fatalf("two alarms are found as %q, want one finding of each", got)
	}
	keys := map[string]string{}
	for _, f := range answer.Findings {
		if f.Class != advisor.ClassEngineAlarm {
			continue
		}
		keys[f.Subject.Name] = advisor.Key(f)
		title, person, _ := statelog.PersonWords(statelog.Kind(f.Subject.Name))
		want := advisor.Finding{Severity: advisor.SeverityCosts, Item: "data-0 and data-1",
			Headline: title + ". 2 servers say so: data-0 and data-1."}
		if f.Subject.Name == stopped {
			want = advisor.Finding{Severity: advisor.SeverityBlocks, Item: "data-0",
				Headline: title + ". 1 server says so: data-0."}
		}
		if f.Title != title+"." || f.Why != person || f.Severity != want.Severity || f.Item != want.Item ||
			f.Headline != want.Headline {
			t.Errorf("%s is found as %q, %q (%s on %s), led by %q; want the alarm table's words, %s on %s, led by %q",
				f.Subject.Name, f.Title, f.Why, f.Severity, f.Item, f.Headline, want.Severity, want.Item, want.Headline)
		}
		if f.Actor != advisor.ActorOwner || f.Subject.Kind != advisor.SubjectAlarm || f.Fix.Kind != advisor.FixAskCrewlet {
			t.Errorf("%s = %+v, want the owner's, about the alarm, prepared by Ask Crewlet", f.Subject.Name, f)
		}
		if !strings.Contains(f.Fix.Prompt, "`"+f.Subject.Name+"`") || !strings.Contains(f.Fix.Prompt, f.Item) {
			t.Errorf("%s asks %q, which does not name the alarm and where it stands", f.Subject.Name, f.Fix.Prompt)
		}
	}
	for _, f := range readAlarms(t, on("data-0", "data-1", "data-2", "seats-1", "seats-2")).Findings {
		if f.Class != advisor.ClassEngineAlarm || f.Subject.Name != low {
			continue
		}
		if advisor.Key(f) != keys[low] {
			t.Errorf("on more servers it is another finding, %s", advisor.Key(f))
		}
		if f.Item != "data-0, data-1, data-2 and 2 more" {
			t.Errorf("five servers are said as %q", f.Item)
		}
	}
}

// AN ALARM THAT COMES AND GOES KEEPS ITS ONE FINDING: one that has just cleared is not over,
// so its finding stays, and closes once no server says it any more. So does one this build
// has no words for, which a newer server found. No other alarm's finding is held by either,
// and the run says what it waits for.
//
// Mutations: close on a clear; hold the class for one kind; find an alarm without words.
func TestAnAlarmThatComesAndGoesKeepsItsFinding(t *testing.T) {
	t.Parallel()
	const low, large, newer = string(statelog.KindVolumeLow), string(statelog.KindWALLarge), "a_newer_kind"
	standing := advisor.FleetAlarms{Settled: []advisor.FleetAlarm{stays(low, "data-0"), stays(large, "data-0")}}
	var stored []advisor.Stored
	for _, f := range readAlarms(t, standing).Findings {
		if f.Class == advisor.ClassEngineAlarm {
			stored = append(stored, storedAs(t, observed(f), advisor.StateOpen))
			if f.Subject.Name == low {
				f.Subject.Name = newer
				stored = append(stored, storedAs(t, observed(f), advisor.StateOpen))
			}
		}
	}
	if len(stored) != 3 {
		t.Fatalf("premise: %d alarms found", len(stored))
	}
	closed := func(a advisor.Answer) (out []string) {
		r := evidenceRun()
		r.Cuts = a.Partial
		for _, s := range advisor.Reconcile(stored, nil, r) {
			if s.Step == advisor.StepClose {
				out = append(out, s.Stored.Observation.Finding.Subject.Name)
			}
		}
		slices.Sort(out)
		return out
	}
	held := readAlarms(t, advisor.FleetAlarms{Lapsed: []string{low},
		Settled: []advisor.FleetAlarm{stays(newer, "data-1")}})
	if got := alarmsFound(held); len(got) != 0 {
		t.Errorf("an alarm that cleared and one with no words are found as %q", got)
	}
	if got := closed(held); !slices.Equal(got, []string{large}) {
		t.Errorf("the run closes %q, want %s alone", got, large)
	}
	i := slices.IndexFunc(advisor.Outcomes(held.Findings, held.Unread, held.Silent), func(o advisor.ClassOutcome) bool {
		return o.Class == advisor.ClassEngineAlarm && o.Outcome == advisor.OutcomeSilent &&
			strings.Contains(o.Reason, low) && strings.Contains(o.Reason, newer)
	})
	if i < 0 {
		t.Errorf("the run says %+v of the alarms, want why it waits for both", held.Silent)
	}
	if got := closed(readAlarms(t, advisor.FleetAlarms{})); !slices.Equal(got, []string{newer, low, large}) {
		t.Errorf("once no server says any of them the run closes %q, want all three", got)
	}
}

// ALARMS THAT COULD NOT BE READ ARE NOT NONE, and nothing is found from what part of them
// was.
//
// Mutations: take an unread fleet for one with no alarm; find what half a read handed over.
func TestAlarmsThatCouldNotBeReadAreUnread(t *testing.T) {
	t.Parallel()
	answer := advisor.ReadWithEvidence(advisor.Inputs{Company: company(t, stallShape), Revision: "r1",
		Integrations: []integration.State{}}, advisor.Evidence{Until: monday, FleetAlarmsUnread: true,
		Alarms: advisor.FleetAlarms{Settled: []advisor.FleetAlarm{{Kind: "volume_low",
			Title: "A server is running out of disk", Nodes: []string{"data-1"}}}}})
	for _, f := range answer.Findings {
		if f.Class == advisor.ClassEngineAlarm {
			t.Errorf("a fleet that was not read raises %+v", f)
		}
	}
	if !slices.Contains(answer.Unread, advisor.UnreadFleetAlarms) {
		t.Errorf("an unread fleet leaves %q unread, want %s among them", answer.Unread, advisor.UnreadFleetAlarms)
	}
	for _, o := range advisor.Outcomes(answer.Findings, answer.Unread, answer.Silent) {
		if o.Class == advisor.ClassEngineAlarm && o.Outcome != advisor.OutcomeUnread {
			t.Errorf("the run concludes %+v of the alarms it could not read", o)
		}
	}
}

// WHAT AN ALARM EXPLAINS IS THE ALARM'S TO FIND. No finding opens for the error beside it,
// and one that was open before the alarm was raised stays while the error goes on: it is
// not over. Once the error is, it closes, whatever stands. An error no alarm explains is
// found as ever.
//
// Mutations: find the explained error; close the one it had; hold every error's.
func TestAnErrorAnAlarmExplainsIsTheAlarmsToFind(t *testing.T) {
	t.Parallel()
	in := advisor.Inputs{Company: company(t, stallShape), Revision: "r1", Integrations: []integration.State{}}
	const failed, other = "backup_failed", "nats_server"
	read := func(errors ...advisor.EngineError) advisor.Answer {
		return advisor.ReadWithEvidence(in, advisor.Evidence{Until: monday, Errors: errors})
	}
	before := read(advisor.EngineError{Name: failed, Lines: 9, Nodes: 1}, advisor.EngineError{Name: other, Lines: 5, Nodes: 1})
	var stored []advisor.Stored
	for _, f := range before.Findings {
		if f.Class == advisor.ClassEngineError {
			stored = append(stored, storedAs(t, observed(f), advisor.StateOpen))
		}
	}
	if len(stored) != 2 {
		t.Fatalf("premise: %d errors found", len(stored))
	}
	closed := func(a advisor.Answer) (out []string) {
		r := evidenceRun()
		r.Cuts = a.Partial
		for _, s := range advisor.Reconcile(stored, nil, r) {
			if s.Step == advisor.StepClose {
				out = append(out, s.Stored.Observation.Finding.Item)
			}
		}
		slices.Sort(out)
		return out
	}
	explained := read(advisor.EngineError{Name: failed, Lines: 40, Nodes: 1,
		ExplainedBy: []string{string(statelog.KindVolumeLow)}})
	if hasClass(explained, advisor.ClassEngineError) {
		t.Error("an error an alarm explains is found beside the alarm")
	}
	if got := closed(explained); !slices.Equal(got, []string{other}) {
		t.Errorf("the run closes the findings of %q, want %s alone", got, other)
	}
	if !slices.ContainsFunc(explained.Silent, func(s advisor.Silence) bool {
		return s.Class == advisor.ClassEngineError && strings.Contains(s.Reason, failed+" (volume_low)")
	}) {
		t.Errorf("the run says %+v, not which alarm it puts the error down to", explained.Silent)
	}
	if got := closed(read()); len(got) != 2 {
		t.Errorf("once neither error goes on the run closes %q, want both", got)
	}
}

// A SERVER AWAY FOR A MOMENT TAKES NOTHING BACK. One that has gone and may be restarting is
// waited for like one that has not spoken, for as long as it is not yet called gone: then
// what only it said is over, and its going is the finding.
//
// Mutations: close on a restart; wait for a server that is gone.
func TestAServerAwayForAMomentTakesNothingBack(t *testing.T) {
	t.Parallel()
	in := advisor.Inputs{Company: company(t, stallShape), Revision: "r1", Integrations: []integration.State{}}
	waits := []advisor.Class{advisor.ClassEngineAlarm, advisor.ClassEngineError, advisor.ClassBackupUnproven,
		advisor.ClassBackupUncopied, advisor.ClassBackupNotOffsite}
	for away, want := range map[time.Duration]bool{time.Minute: true, time.Hour - time.Second: true, time.Hour: false} {
		a := advisor.ReadWithEvidence(in, advisor.Evidence{Until: monday,
			Gone: []advisor.GoneNode{{Node: "data-1", Silent: away, Logs: 14}}})
		for _, class := range waits {
			held := slices.ContainsFunc(a.Partial, func(c advisor.Cut) bool { return c.Class == class && c.Name == "" })
			said := slices.ContainsFunc(a.Silent, func(s advisor.Silence) bool {
				return s.Class == class && strings.Contains(s.Reason, "data-1")
			})
			if held != want || said != want {
				t.Errorf("away for %s: %s is held %t and says so %t, want %t", away, class, held, said, want)
			}
		}
	}
}
