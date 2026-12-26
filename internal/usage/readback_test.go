package usage_test

import (
	"bytes"
	"reflect"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/usage"
)

// wholeRecords is a record of every kind with every field its kind carries set,
// two entries to a list and no two figures alike within one.
func wholeRecords() []usage.Record {
	at := time.Date(2026, 9, 23, 9, 8, 7, 654_321_000, time.UTC)
	busy, working := int64(7001), int64(8002)
	on := func(s usage.Subject) usage.Record {
		s.Node, s.Day = "node-gone", "2026-09-23"
		return usage.Record{RecordEnvelope: usage.RecordEnvelope{Subject: s}}
	}
	cells := []usage.Tokens{
		{Phase: "execute", Worker: "w-1", Model: "m-1", ProviderKey: "primary", Input: 11, Output: 12,
			CacheRead: 13, CacheWrite: 14, Total: 23, Calls: 15, Gapped: 16},
		{Phase: "review", Worker: "w-2", Model: "m-2", ProviderKey: "spare", Input: 21, Output: 22,
			CacheRead: 24, CacheWrite: 25, Total: 43, Calls: 26, Gapped: 27},
	}

	seat := on(usage.Subject{Kind: usage.KindSeat, Seat: "0c9d1f0e-6a53-5d3b-8a55-0f2f3f2b1a10"})
	seat.Handle, seat.Role = "dev-gone", "Dev"
	seat.Tokens = cells
	seat.Turns = &usage.Turns{Count: 9, Failed: 1, Reviewed: 8, FirstPass: 5, SentBack: 4,
		Durations: histOf(time.Minute, 2*time.Hour, 2*time.Hour), BusyMS: &busy, WorkingMS: &working, LastEndedAt: at}
	seat.Reads = []usage.Read{
		{Backend: "native", PageID: "p-1", Via: "get_page", Count: 3, LastAt: at, LastTurnID: "t-1",
			LastWorkKey: "ENG-1", LastQuery: "how"},
		{Backend: "native", PageID: "p-2", Via: "search", Count: 2, LastAt: at.Add(time.Second), LastTurnID: "t-2",
			LastWorkKey: "ENG-2", LastQuery: "why"},
	}
	seat.ReadsElided = 31
	seat.Tools = []usage.ToolCalls{
		{Server: "github", Tool: "a", Calls: 41, Failed: 42, Unavailable: 43, Refused: 44, TotalMS: 45, LastAt: at},
		{Server: "linear", Tool: "b", Calls: 51, Failed: 52, Unavailable: 53, Refused: 54, TotalMS: 55,
			LastAt: at.Add(time.Minute)},
	}
	seat.ToolsElided = 32
	seat.Ledger = []usage.LedgerRow{
		{Wake: "chat/mention", Disposition: types.DispositionStarted, Outcome: string(types.TurnOutcomes[0]),
			Turns: 61, Input: 62, Output: 63, CacheRead: 64, CacheWrite: 65, Gapped: 66},
		{Wake: "chat/room", Disposition: types.DispositionStarted, Outcome: string(types.TurnOutcomes[1]),
			Turns: 71, Input: 72, Output: 73, CacheRead: 74, CacheWrite: 75, Gapped: 76},
	}
	seat.LedgerElided, seat.LedgerUntallied = 33, 34
	seat.Refusals = []usage.RefusalRow{
		{Server: "github", Tool: "a", Class: "gate", Calls: 81}, {Server: "linear", Tool: "b", Class: "shape", Calls: 82},
	}
	seat.RefusalsElided = 35
	seat.Code = &usage.CodeDay{ChangesOpened: 91, ReviewsGiven: 92, FindingsReceived: 93, ChecksFailed: 94, Ejections: 95}

	schedule := on(usage.Subject{Kind: usage.KindSchedule, ScopeType: "role", ScopeID: "Dev", Schedule: "standup"})
	schedule.Fires = []usage.Fire{
		{At: fleettime.StoredStarted(at), ScheduledAt: at.Add(-time.Minute), FireLabel: "2026-09-23T09:07",
			Target: "dev-gone", Outcome: "dispatched", TraceID: "trace-1", TurnID: "turn-1"},
		{At: fleettime.StoredStarted(at.Add(time.Hour)), ScheduledAt: at.Add(time.Hour - time.Minute),
			FireLabel: "2026-09-23T10:07", Target: "dev-gone", Outcome: "failed", TraceID: "trace-2", TurnID: "turn-2"},
	}
	schedule.Superseded = []usage.Superseded{{TraceID: "trace-3", At: at}, {TraceID: "trace-4", At: at.Add(time.Hour)}}

	person := on(usage.Subject{Kind: usage.KindPerson, Person: "maya"})
	person.Role = "CTO"
	for _, c := range cells {
		c.Gapped = 0 // a person's cell holds none ([usage.Tokens.Gapped])
		person.Tokens = append(person.Tokens, c)
	}

	repo := on(usage.Subject{Kind: usage.KindRepoRead, Repo: "7f0c6a52-9f4e-4d0c-9b1a-5a4f0b0c2d11"})
	repo.RepoName, repo.RepoReadersElided = "vault", 36
	repo.RepoReads = []usage.RepoRead{
		{PrincipalKind: "agent", Principal: "dev-gone", Seat: "dev-gone", Via: "tool", Reads: 101, Bytes: 102, LastAt: at},
		{PrincipalKind: "operator", Principal: "maya/laptop", Seat: "maya", Via: "git", Reads: 103, Bytes: 104,
			LastAt: at.Add(time.Hour)},
	}

	meters := on(usage.Subject{Kind: usage.KindMeters})
	meters.Meters = &usage.Meters{AgentRuns: 111, BusyMS: 112, InputTokens: 113, OutputTokens: 114, ToolCalls: 115,
		Agents: map[string]int64{seat.Subject.Seat: 116, repo.Subject.Repo: 117}}
	return []usage.Record{seat, schedule, person, repo, meters}
}

// WHAT IS READ BACK FROM THE ROWS IS THE RECORD THAT WROTE THEM, byte for byte,
// for every kind: a day put back on the log is read off a node's rows, so a field
// the rows drop would be gone from every node's.
//
// Mutation: leave one column out of [usage.Applied], or set no value for a field a
// kind gained in [wholeRecords], and its kind goes red.
func TestARecordReadBackFromTheRowsIsTheOneApplied(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	kinds, set := map[usage.Kind]bool{}, map[string]bool{}
	for i, want := range wholeRecords() {
		kinds[want.Subject.Kind] = true
		fieldsSet(reflect.ValueOf(want), "Record", set)
		sameReadBack(t, db, want, uint64(i+1))
	}
	for _, kind := range usage.Kinds {
		if !kinds[kind] {
			t.Errorf("no record of kind %s is read back", kind)
		}
	}
	for field, isSet := range set {
		if !isSet {
			t.Errorf("%s is set on no record here, so nothing says the rows keep it", field)
		}
	}
}

// AND SO IS A SPARSE ONE, whose absent instants and figures are absent again: read
// back as zeros they would name fields the record never carried.
func TestASparseRecordReadBackFromTheRowsIsTheOneApplied(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	for i, whole := range wholeRecords() {
		sparse := usage.Record{RecordEnvelope: whole.RecordEnvelope}
		switch whole.Subject.Kind {
		case usage.KindSeat:
			sparse.Turns = &usage.Turns{}
			sparse.Reads = []usage.Read{{PageID: "p-1", Via: "get_page", Count: 1}}
			sparse.Tools = []usage.ToolCalls{{Server: "github", Tool: "a", Calls: 1}}
		case usage.KindSchedule:
			sparse.Fires = []usage.Fire{{At: whole.Fires[0].At}}
		case usage.KindPerson:
			sparse.Tokens = []usage.Tokens{{Calls: 1}}
		case usage.KindRepoRead:
			sparse.RepoReads = []usage.RepoRead{{PrincipalKind: "agent", Principal: "dev", Via: "tool", Reads: 1}}
		case usage.KindMeters:
			sparse.Meters = &usage.Meters{AgentRuns: 1}
		}
		sameReadBack(t, db, sparse, uint64(i+1))
	}
}

// sameReadBack applies want at seq and reads its object back.
func sameReadBack(t *testing.T, db *store.DB, want usage.Record, seq uint64) {
	t.Helper()
	rec := recordAt(t, want, seq)
	if err := applyRecord(t.Context(), db, rec); err != nil {
		t.Fatalf("apply %s: %v", want.Subject, err)
	}
	got, held, err := usage.Applied(t.Context(), db.Replicated().Reader(), want.Subject)
	if err != nil || !held {
		t.Fatalf("read %s back: held %v, %v", want.Subject, held, err)
	}
	body, err := got.Encode()
	if err != nil {
		t.Fatalf("encode %s as read back: %v", want.Subject, err)
	}
	if !bytes.Equal(body, rec.Payload) {
		t.Errorf("%s reads back as\n  %s\nand was applied as\n  %s", want.Subject, body, rec.Payload)
	}
}

// fieldsSet records, for every field of the body reached from v, whether any record set it.
func fieldsSet(v reflect.Value, name string, set map[string]bool) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			fieldsSet(v.Elem(), name, set)
		}
	case reflect.Slice:
		for i := range v.Len() {
			fieldsSet(v.Index(i), name, set)
		}
	case reflect.Struct:
		switch v.Interface().(type) {
		case time.Time, usage.Hist, fleettime.Started, statelog.ScopeSet:
			return
		}
		for i := range v.NumField() {
			f := v.Type().Field(i)
			// The envelope and the edition are the writer's, and Extra a newer build's.
			if !f.IsExported() || f.Type == reflect.TypeFor[usage.RecordEnvelope]() || f.Name == "FileEdition" ||
				f.Name == "Extra" {
				continue
			}
			at := f.Name
			if v.Type() != reflect.TypeFor[usage.Record]() {
				at = v.Type().Name() + "." + f.Name
			}
			set[at] = set[at] || !v.Field(i).IsZero()
			fieldsSet(v.Field(i), at, set)
		}
	}
}
