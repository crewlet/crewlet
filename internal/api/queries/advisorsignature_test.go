package queries_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor/duty"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/issuereport"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE ADVISOR'S SIGNATURE MOVES WITH AN INTEGRATION'S FINDINGS, READ BY THEIR
// DIGEST: the duty reads it every tick, so it reads each surface's status
// alone, which names its findings by SHA-256, and never the findings
// themselves. Findings that change change the signature; the same findings
// leave it as it was.
//
// Mutation: read the states with their findings (Reconciles) and hash them,
// or leave the digest out of the signature, and a check below fails.
func TestTheAdvisorSignatureMovesWithTheFindingsDigest(t *testing.T) {
	t.Parallel()
	surface, _ := configSurface(t, companyDoc)
	var withFindings atomic.Int32
	signed := func(digest string) duty.Signature {
		t.Helper()
		s := queries.Sources{FleetTime: fleettime.New(nil, nil), Config: surface,
			Reconciles: func(context.Context) []integration.State {
				withFindings.Add(1)
				return []integration.State{{Kind: integration.KindGitLab}}
			},
			ReconcileStatuses: func(context.Context) []integration.State {
				return []integration.State{{Kind: integration.KindGitLab,
					FindingsRecord: integration.FindingsRecord{Bytes: 40, SHA256: digest, Count: 1}}}
			}}
		sig, err := s.AdvisorSignature(t.Context())
		if err != nil {
			t.Fatalf("signature: %v", err)
		}
		return sig
	}
	first, again, moved := signed("aa"), signed("aa"), signed("bb")
	if first != again {
		t.Errorf("the same findings signed %q, then %q: want one signature", first, again)
	}
	if first.Setup == moved.Setup {
		t.Errorf("findings of another digest left the signature at %q", first)
	}
	if first.Engine != moved.Engine {
		t.Error("an integration's findings moved what the engine says of itself, which waits for its turn")
	}
	if n := withFindings.Load(); n != 0 {
		t.Errorf("the signature read the integrations with their findings %d times, want never", n)
	}
}

// untold is a reporter whose company has defects the project has not heard of.
type untold struct {
	queries.IssueReportReader
	fingerprints []string
	err          error
}

func (u untold) Untold(context.Context) ([]issuereport.Defect, error) {
	if u.err != nil {
		return nil, u.err
	}
	var out []issuereport.Defect
	for _, f := range u.fingerprints {
		fingerprint, held := strings.CutSuffix(f, " held")
		out = append(out, issuereport.Defect{Fingerprint: fingerprint, Held: held})
	}
	return out, nil
}

// A RUN STARTS EARLY FOR A NEW DEFECT of the engine's own, for one that is gone, and for
// one that turns out to be nobody's to read of in public. The order a node lists them in
// moves nothing, and a record that cannot be read is no signature at all: signed as no
// defect, it would start a run now and another once it reads.
//
// Mutations: leave the defects out of the signature; sign them as they were listed; leave
// out which are held; sign a failed read.
func TestANewDefectMovesTheAdvisorsSignature(t *testing.T) {
	t.Parallel()
	surface, _ := configSurface(t, companyDoc)
	signed := func(fingerprints ...string) duty.Signature {
		t.Helper()
		s := queries.Sources{FleetTime: fleettime.New(nil, nil), Config: surface,
			IssueReports: untold{fingerprints: fingerprints}}
		sig, err := s.AdvisorSignature(t.Context())
		if err != nil {
			t.Fatalf("signature: %v", err)
		}
		return sig
	}
	if signed("aa", "bb") != signed("bb", "aa") {
		t.Error("the same defects in another order are signed as others")
	}
	if one := signed("aa"); one == signed() || one == signed("aa", "bb") || one == signed("aa held") {
		t.Error("a defect that is new, gone, or now held left the signature as it was")
	}
	s := queries.Sources{FleetTime: fleettime.New(nil, nil), Config: surface,
		IssueReports: untold{err: errors.New("no quorum")}}
	if sig, err := s.AdvisorSignature(t.Context()); err == nil {
		t.Errorf("a record that could not be read signed %q", sig)
	}
}

// A RUN STARTS EARLY FOR AN ERROR THAT BEGINS TO COME BACK, and for one that is over,
// never for another line of it: a run a minute for as long as a fault lasts would find
// what the first did. One starts too once a live node says what it logged that had not,
// since a run before then left the errors unread for it. A fleet that cannot be read is no
// signature at all.
//
// Mutations: leave the errors out of the signature; sign how often each came; sign those
// that came up once; leave out who is silent; sign a failed read.
func TestAnErrorThatComesBackMovesTheAdvisorsSignature(t *testing.T) {
	t.Parallel()
	surface, _ := configSurface(t, companyDoc)
	quietAlarms := coord.NodeStatus{AlarmsEvaluated: true}
	sign := func(backend coord.Backend) duty.Signature {
		t.Helper()
		s := errorSources(backend)
		s.Config = surface
		sig, err := s.AdvisorSignature(t.Context())
		if err != nil {
			t.Fatalf("signature: %v", err)
		}
		return sig
	}
	signed := func(lines int, recurring bool, names ...string) duty.Signature {
		t.Helper()
		var errs []coord.NodeError
		for _, name := range names {
			errs = append(errs, coord.NodeError{Name: name, Lines: lines, Recurring: recurring})
		}
		backend := coordmemory.New()
		logOn(t, backend, "node-a", quietAlarms, errs...)
		return sign(backend)
	}
	quiet, one := signed(0, false), signed(7, true, "aa")
	if one == quiet || one == signed(7, true, "aa", "bb") {
		t.Error("an error that began to come back, or that is over, left the signature as it was")
	}
	if one != signed(90, true, "aa") || quiet != signed(1, false, "aa") {
		t.Error("another line of an error moved the signature")
	}
	if signed(7, true, "aa", "bb") != signed(7, true, "bb", "aa") {
		t.Error("the same errors in another order are signed as others")
	}
	silent := coordmemory.New()
	presentWith(t, silent, "node-a", quietAlarms)
	if sign(silent) == quiet {
		t.Error("a node that has not said what it logged is signed as one that logged nothing")
	}
	s := errorSources(coordmemory.New())
	s.Config, s.NodeStatuses = surface, unreadableRecords{}
	if sig, err := s.AdvisorSignature(t.Context()); err == nil {
		t.Errorf("a fleet that could not be read signed %q", sig)
	}
}

// A RUN STARTS EARLY FOR AN ALARM THAT STAYS, and for one that is over, never for one that
// comes and goes: one that has just cleared is signed as it stood. One that may not stay
// moves nothing, nor does an error an alarm explains, which is the alarm's to find, nor a
// spent plan, whose alarm no finding goes by. It is the engine's half that moves, which a
// run waits for its turn on, and never the setup's.
//
// Mutations: leave the alarms out of the signature; sign one before it stays, or since
// when it stands; drop one as it clears; sign an error an alarm explains, or a model's
// alarm; move the setup's half.
func TestAnAlarmThatStaysMovesTheAdvisorsSignature(t *testing.T) {
	t.Parallel()
	surface, _ := configSurface(t, companyDoc)
	since := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	const low = string(statelog.KindVolumeLow)
	var runs coord.AlarmRuns
	signed := func(status *coord.NodeStatus, logged ...string) duty.Signature {
		t.Helper()
		backend := coordmemory.New()
		var meta map[string]any
		if status != nil {
			status.AlarmsEvaluated = true
			meta = map[string]any{coord.StatusKey: status.Meta()}
		}
		presence, _, err := backend.TryAcquire(t.Context(), coord.NodeResource("data-0"),
			coord.AcquireOptions{Owner: "data-0:1", TTL: time.Minute, Meta: meta})
		if err != nil || presence == nil {
			t.Fatalf("claim data-0's presence: %v, %v", presence, err)
		}
		record := coord.NodeStatusRecord{Node: "data-0", Epoch: presence.Epoch}
		for _, name := range logged {
			record.Errors = append(record.Errors, coord.NodeError{Name: name, Lines: 9, Recurring: true})
		}
		if err := coordtest.PutNodeStatus(t.Context(), recordsOf(backend), record); err != nil {
			t.Fatal(err)
		}
		s := errorSources(backend)
		s.Config, s.AlarmRuns = surface, func() *coord.AlarmRuns { return &runs }
		sig, err := s.AdvisorSignature(t.Context())
		if err != nil {
			t.Fatalf("signature: %v", err)
		}
		return sig
	}
	about := func(kind statelog.Kind, name string, stands, settled bool) duty.Signature {
		t.Helper()
		runs.Runs = []coord.AlarmRun{{Kind: string(kind), Entry: name, Since: since, Stands: stands, Settled: settled}}
		defer func() { runs.Runs = nil }()
		return signed(&coord.NodeStatus{})
	}
	server := func(name string, stands, settled bool) duty.Signature {
		t.Helper()
		return about(statelog.KindMCPServerFailing, name, stands, settled)
	}
	marked := func(kind string, at time.Time, settled bool) *coord.NodeStatus {
		return &coord.NodeStatus{Alarms: []coord.AlarmMark{{Kind: kind, Since: at, Settled: settled}}}
	}
	cleared := func(settled bool) *coord.NodeStatus {
		return &coord.NodeStatus{AlarmsLapsed: []coord.AlarmLapse{{Kind: low, Settled: settled}}}
	}
	quiet, stays := signed(&coord.NodeStatus{}), signed(marked(low, since, true))
	if stays.Engine == quiet.Engine || stays.Setup != quiet.Setup {
		t.Errorf("an alarm that stays is signed %q, and none %q; want the engine's half alone moved", stays, quiet)
	}
	for name, tc := range map[string]struct {
		got, want duty.Signature
	}{
		"one that may not stay":             {signed(marked(low, since, false)), quiet},
		"one raised at another time":        {signed(marked(low, since.Add(time.Hour), true)), stays},
		"one that has just cleared":         {signed(cleared(true)), stays},
		"one that is over":                  {signed(cleared(false)), quiet},
		"a spent plan":                      {about(statelog.KindLLMLimit, "claude", true, true), quiet},
		"an error it explains":              {signed(marked(low, since, true), "backup_failed"), stays},
		"an error it explained till lately": {signed(cleared(false), "backup_failed"), quiet},
		"a tool server's that may not stay": {server("linear", true, false), quiet},
		"a tool server's just cleared":      {server("linear", false, true), server("linear", true, true)},
	} {
		if tc.got != tc.want {
			t.Errorf("%s is signed %q, want %q", name, tc.got, tc.want)
		}
	}
	if signed(&coord.NodeStatus{}, "backup_failed") == quiet {
		t.Error("premise: an error nothing explains left the signature as it was")
	}
	if one := server("linear", true, true); one == quiet || one == server("github", true, true) {
		t.Error("a tool server that stays down is signed as none, or as another")
	}
	if signed(nil).Engine == quiet.Engine {
		t.Error("a node that has not said which alarms it has is signed as one with none")
	}
}
