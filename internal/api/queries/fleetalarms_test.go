package queries_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/statelog"
)

// AN ALARM'S KEY IS NEVER SHOWN AS A NAME: its finding's title says in words which alarm it
// is, on the finding's page and in a week's report. The key is still sent, as the subject's
// id, since the page finds the servers it stands on by it.
//
// Mutations: name the subject by its key; leave the key out.
func TestAnAlarmsKeyIsNotItsName(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	const low = string(statelog.KindVolumeLow)
	f := advisor.Finding{Class: advisor.ClassEngineAlarm, Severity: advisor.SeverityCosts, Title: "Disk space is low.",
		Subject: advisor.Subject{Kind: advisor.SubjectAlarm, Name: low}}
	shown, err := queries.Sources{}.AsRead(everyGrant(t), f, now)
	if err != nil {
		t.Fatal(err)
	}
	if shown.Subject.Name != "" || shown.Subject.ID != low || shown.Subject.Kind != advisor.SubjectAlarm {
		t.Errorf("an alarm's finding is about %+v, want the alarm by its id %s and no name", shown.Subject, low)
	}
	top := advisor.TopOf([]advisor.Stored{{ID: "f-1", State: advisor.StateOpen, OpenedAt: now.Add(-time.Hour),
		Observation: advisor.Observe(f, advisor.Span{From: now, To: now}, "r1")}}, now)
	if len(top) != 1 || top[0].Subject != string(advisor.SubjectAlarm) {
		t.Errorf("a week's report has %+v, want the finding, about an alarm", top)
	}
}
