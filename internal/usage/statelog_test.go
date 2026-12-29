package usage_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/statelogtest"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/usage"
)

// THE USAGE DOMAIN IS CERTIFIED BY THE FRAMEWORK'S OWN SUITE, as every domain
// is: the one compacted log, so the suite's compacted half is proved here.
func TestTheUsageDomainIsACertifiedDomain(t *testing.T) {
	t.Parallel()
	statelogtest.Run(t, func(t *testing.T) statelogtest.Candidate {
		return statelogtest.Candidate{
			Domain:  usage.Domain{},
			Applier: usage.NewApplier(),
			// THE RECORD HOLDS EVERYTHING: this domain has no payload beneath it.
			Record: usage.Record{},
			// WHAT A RECORD DOES WHERE ONE BEFORE IT WAS LOST.
			Lost: lostRows(),
			// Migrate is nil: the tables ship in the replicated
			// migration `a_nodes_day_is_replicated`, so a fresh store
			// already has them — a schema created from test code would
			// be one the suite proved and the migration did not.
			Encode: encodeSuiteRecord,
			// EACH VERSIONED FIELD brought by a record that carries it,
			// which fails on the first row somebody adds without a case.
			Carrying: carryingSuiteField,
			Kinds: []string{string(usage.KindSeat), string(usage.KindSchedule),
				string(usage.KindPerson), string(usage.KindRepoRead), string(usage.KindMeters)},
			Rows:  usage.NewRows,
			Write: suiteWrite,
			// NO READ INDEX: the engine registers no barrier for the
			// usage log, which grants no linearizable read.
			NoBarrier: true,
		}
	})
}

// carryingSuiteField builds a valid record carrying the named versioned field and
// no other it can do without, what it needs left to the encoder: a repository's
// day carries its kind, repository and readers on every row's record, and a
// day's failed checks ride its code day. A row added without a case here fails
// the suite rather than passing unexamined: a record not carrying the field
// would be reported as the path being wrong, a fixture fault dressed as a domain
// one.
func carryingSuiteField(field statelog.VersionedField) ([]byte, error) {
	switch field.Name {
	case "Subject.Kind repo_read", "Subject.Repo", "Record.RepoReads", "Record.RepoName",
		"Record.RepoReadersElided":
		rec := suiteRepoRead("suite-carrying", "", nil)
		switch field.Name {
		case "Record.RepoName":
			rec.RepoName = "platform"
		case "Record.RepoReadersElided":
			rec.RepoReadersElided = 3
		}
		return rec.Encode()
	case "Subject.Kind meters", "Record.Meters":
		body, err := encodeSuiteRecord(string(usage.KindMeters), "carrying", "", nil)
		if err != nil {
			return nil, err
		}
		return body, nil
	case "Meters.Agents":
		body, err := encodeSuiteRecord(string(usage.KindMeters), "carrying", "", nil)
		if err != nil {
			return nil, err
		}
		rec, err := usage.Decode(body)
		if err != nil {
			return nil, err
		}
		rec.Needs = nil
		rec.Meters.Agents = map[string]int64{"0f0a7c1e-1a2b-5c3d-8e4f-000000000009": 90_000}
		return rec.Encode()
	case "Record.Code", "Record.Code.ChecksFailed", "Record.Code.Ejections":
		seat := usage.Record{
			RecordEnvelope: usage.RecordEnvelope{Writer: "suite-node",
				Subject: usage.Subject{Kind: usage.KindSeat, Node: "suite-node", Day: "2026-09-23",
					Seat: "suite-carrying"}},
			Handle: "dev", Turns: &usage.Turns{Count: 1},
			Code: &usage.CodeDay{ChangesOpened: 1, ReviewsGiven: 2, FindingsReceived: 3},
		}
		switch field.Name {
		case "Record.Code.ChecksFailed":
			seat.Code = &usage.CodeDay{ChecksFailed: 2}
		case "Record.Code.Ejections":
			seat.Code = &usage.CodeDay{Ejections: 1}
		}
		return seat.Encode()
	}
	kind := usage.KindSeat
	if strings.HasPrefix(field.Name, "Fire.") || field.Name == "Record.Superseded" {
		kind = usage.KindSchedule
	}
	body, err := encodeSuiteRecord(string(kind), "carrying", "", nil)
	if err != nil {
		return nil, err
	}
	rec, err := usage.Decode(body)
	if err != nil {
		return nil, err
	}
	rec.Needs = nil
	switch field.Name {
	case "Record.Tools":
		rec.Tools = []usage.ToolCalls{{Server: "github", Tool: "github_get_issue", Calls: 2,
			Failed: 1, TotalMS: 300, LastAt: time.Date(2026, 9, 23, 9, 0, 0, 0, time.UTC)}}
	case "Record.ToolsElided":
		rec.ToolsElided = 3
	case "Record.Ledger":
		rec.Ledger = []usage.LedgerRow{{Wake: "work_item:assignee", Disposition: "started", Outcome: "moved", Turns: 2,
			Input: 1_000, Output: 200}}
	case "Record.LedgerElided":
		rec.LedgerElided = 3
	case "Record.FileEdition":
		rec.FileEdition = 7
	case "Record.LedgerUntallied":
		rec.LedgerUntallied = 2
	case "Record.Refusals":
		rec.Refusals = []usage.RefusalRow{{Tool: "merge_change", Class: "forbidden", Calls: 2}}
	case "Record.RefusalsElided":
		rec.RefusalsElided = 1
	case "LedgerRow.Disposition joined":
		rec.Ledger = []usage.LedgerRow{{Wake: "chat:mention", Disposition: "joined", Turns: 1}}
	case "Turns.BusyMS":
		busy := int64(90_000)
		rec.Turns.BusyMS = &busy
	case "Turns.WorkingMS":
		working := int64(120_000)
		rec.Turns.WorkingMS = &working
	case "Tokens.Gapped":
		rec.Tokens = []usage.Tokens{{Phase: "execute", Model: "claude-sonnet", Input: 900, Output: 100,
			Total: 1_000, Calls: 1, Gapped: 1}}
	case "LedgerRow.Gapped":
		rec.Ledger = []usage.LedgerRow{{Wake: "work_item:assignee", Disposition: "started", Outcome: "moved",
			Turns: 1, Input: 900, Output: 100, Gapped: 1}}
	case "Fire.ScheduledAt":
		rec.Fires[0].ScheduledAt = rec.Fires[0].At.Shown()
	case "Fire.FireLabel":
		rec.Fires[0].FireLabel = "20260923T0900Z"
	case "Record.Superseded":
		rec.Superseded = []usage.Superseded{{TraceID: "trace-superseded",
			At: time.Date(2026, 9, 23, 10, 0, 0, 0, time.UTC)}}
	default:
		return nil, fmt.Errorf("no suite record carries %s: add a case that sets it "+
			"and nothing else versioned", field.Name)
	}
	return rec.Encode()
}

// suiteRepoRead is one unit repository's day on the suite's node: one reader,
// a person's token fetching it, stating it needs the fields named (nil leaves
// that to the encoder).
func suiteRepoRead(repo, opID string, needs []string) usage.Record {
	return usage.Record{
		RecordEnvelope: usage.RecordEnvelope{Needs: needs, OpID: opID, Writer: "suite-node",
			Subject: usage.Subject{Kind: usage.KindRepoRead, Node: "suite-node", Day: "2026-09-23",
				Repo: repo}},
		RepoReads: []usage.RepoRead{{PrincipalKind: "operator", Principal: "pat:7", Seat: "maya",
			Via: "git", Reads: 2, Bytes: 4096, LastAt: time.Date(2026, 9, 23, 9, 0, 0, 0, time.UTC)}},
	}
}

// suiteWrite is one flush of the domain's own [usage.Publisher] — the only
// writer this domain has — over a node whose store holds one seat's day, run
// as the suite's own node so the subject's node and the stamp's writer agree
// as they do in production.
func suiteWrite(ctx context.Context, pub *statelog.Publisher, estate store.ReplicatedReader) error {
	p, err := usage.NewPublisher(usage.PublisherDeps{
		Fleet: fleettime.New(func() time.Time { return time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC) }, nil),
		Store: oneSeatDay{}, Log: pub, Estate: estate, NodeID: statelogtest.SuiteWriter,
		Caught:      caught,
		Generations: unseen,
		Zone:        func() *time.Location { return time.UTC },
		Now:         func() time.Time { return time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC) },
		FireHistory: fireHistory, Records: intact(statelogtest.SuiteWriter),
	})
	if err != nil {
		return err
	}
	return p.Flush(ctx)
}

// oneSeatDay is a node's store holding one seat's spend, the same on every day
// it is asked about.
type oneSeatDay struct{}

func (oneSeatDay) UsageMark(context.Context, store.UsageWindow) (store.UsageMark, error) {
	return store.UsageMark{Events: 1, LastEvent: 1}, nil
}

// UsageRederive answers that no settle has changed an older day, and
// UsageWatermark that the node owes nothing older than the two days a tick
// fingerprints: the suite's write is one tick of those two days.
func (oneSeatDay) UsageRederive(context.Context) (store.UsageRederive, bool, error) {
	return store.UsageRederive{}, false, nil
}

func (oneSeatDay) ClearUsageRederive(context.Context, int64) (bool, error) { return false, nil }

func (oneSeatDay) UsageWatermark(context.Context) (time.Time, bool, error) {
	return time.Time{}, false, nil
}

func (oneSeatDay) SetUsageWatermark(context.Context, time.Time) error { return nil }

// UsageRepublished answers that the node never republished every day, and the
// suite's publisher never sees the fleet's generations, so it starts no pass.
func (oneSeatDay) UsageRepublished(context.Context) (store.UsageAnswered, bool, error) {
	return store.UsageAnswered{}, false, nil
}

func (oneSeatDay) SetUsageRepublished(context.Context, store.UsageAnswered) error { return nil }

// UsageOwed answers that the node keeps nothing for the log.
func (oneSeatDay) UsageOwed(context.Context, store.UsageOwed, int) ([]store.UsageOwed, error) {
	return nil, nil
}

func (oneSeatDay) SettleUsageOwed(context.Context, []store.UsageOwed) error { return nil }

// UsageFile answers that the node's file is in its first life.
func (oneSeatDay) UsageFile(context.Context) (store.UsageFile, error) {
	return store.UsageFile{Lives: []store.UsageLife{{Key: statelogtest.SuiteWriter}}}, nil
}

func (oneSeatDay) DecideUsageStarts(context.Context, string) error { return nil }

func (oneSeatDay) LowerUsageSince(context.Context, time.Time) error { return nil }

func (oneSeatDay) RaiseUsageEdition(context.Context, time.Time) (int64, error) { return 1, nil }

// UsageDayWindow, UsageDayContaining and PinUsageDay record no cut: every day
// is the company clock's own, which never moves here.
func (oneSeatDay) UsageDayWindow(context.Context, string) (store.UsageWindow, bool, error) {
	return store.UsageWindow{}, false, nil
}

func (oneSeatDay) UsageDayContaining(context.Context, time.Time) (string, store.UsageWindow, bool, error) {
	return "", store.UsageWindow{}, false, nil
}

func (oneSeatDay) PinUsageDay(_ context.Context, _ string, w store.UsageWindow) (store.UsageWindow, error) {
	return w, nil
}

func (oneSeatDay) UsageForDay(context.Context, store.UsageWindow) (store.UsageDay, error) {
	return store.UsageDay{Seats: []store.UsageSeat{{
		AgentID: "suite-seat", Handle: "dev", Role: "Dev",
		Tokens: []store.UsageTokens{{Phase: "execute", Model: "m", Input: 10,
			Output: 5, Total: 15, Calls: 1}},
		Turns: store.UsageTurns{Count: 1, Durations: []time.Duration{40 * time.Second}},
	}}}, nil
}

// encodeSuiteRecord builds one valid record for an object of any kind, stating it
// needs the fields named, one this build does not read included — which is what a
// newer peer publishes and this build has to retain. With none named, what it
// needs is the domain's own encoder's to state, which is the writer's path.
func encodeSuiteRecord(kind, id, opID string, needs []string) ([]byte, error) {
	subject := usage.Subject{Kind: usage.Kind(kind), Node: "suite-node", Day: "2026-09-23"}
	rec := usage.Record{
		RecordEnvelope: usage.RecordEnvelope{Needs: needs, OpID: opID, Writer: "suite-node"},
	}
	switch usage.Kind(kind) {
	case usage.KindSeat:
		subject.Seat = id
		rec.Handle, rec.Role = "dev-"+id, "Dev"
		rec.Tokens = []usage.Tokens{{Phase: "execute", Model: "m", Input: 10,
			Output: 5, Total: 15, Calls: 1}}
		rec.Turns = &usage.Turns{Count: 1}
		rec.Turns.Durations.Add(40 * time.Second)
		rec.Reads = []usage.Read{{PageID: "p-" + id, Backend: "native", Via: "search", Count: 2}}
	case usage.KindSchedule:
		subject.ScopeType, subject.ScopeID, subject.Schedule = "role", "Dev", id
		rec.Fires = []usage.Fire{{At: fleettime.StoredStarted(time.Date(2026, 9, 23, 9, 0, 0, 0, time.UTC)),
			Target: "dev", Outcome: "fired"}}
	case usage.KindPerson:
		subject.Person = id
		rec.Role = "Founder"
		rec.Tokens = []usage.Tokens{{Phase: "auxiliary", Worker: "assistant_title",
			Model: "m", Input: 40, Output: 2, Total: 42, Calls: 1}}
	case usage.KindRepoRead:
		return suiteRepoRead(id, opID, needs).Encode()
	case usage.KindMeters:
		// A NODE'S DAY IS THE OBJECT, so each id is a node of its own.
		subject.Node, rec.Writer = "suite-node-"+id, "suite-node-"+id
		rec.Meters = &usage.Meters{AgentRuns: 1, BusyMS: 40_000, InputTokens: 10, OutputTokens: 5,
			ToolCalls: 2}
	}
	rec.Subject = subject
	return rec.Encode()
}
