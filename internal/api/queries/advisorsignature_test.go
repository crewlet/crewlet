package queries_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/issuereport"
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
	signed := func(digest string) string {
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
	if first == moved {
		t.Errorf("findings of another digest left the signature at %q", first)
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
	signed := func(fingerprints ...string) string {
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
	signed := func(record *coord.NodeStatusRecord) string {
		t.Helper()
		backend := coordmemory.New()
		presentNodeAsWritten(t, backend, "node-a", record)
		s := errorSources(backend)
		s.Config = surface
		sig, err := s.AdvisorSignature(t.Context())
		if err != nil {
			t.Fatalf("signature: %v", err)
		}
		return sig
	}
	logged := func(lines int, recurring bool, names ...string) *coord.NodeStatusRecord {
		var out coord.NodeStatusRecord
		for _, name := range names {
			out.Errors = append(out.Errors, coord.NodeError{Name: name, Lines: lines, Recurring: recurring})
		}
		return &out
	}
	quiet, one := signed(logged(0, false)), signed(logged(7, true, "aa"))
	if one == quiet || one == signed(logged(7, true, "aa", "bb")) {
		t.Error("an error that began to come back, or that is over, left the signature as it was")
	}
	if one != signed(logged(90, true, "aa")) || quiet != signed(logged(1, false, "aa")) {
		t.Error("another line of an error moved the signature")
	}
	if signed(logged(7, true, "aa", "bb")) != signed(logged(7, true, "bb", "aa")) {
		t.Error("the same errors in another order are signed as others")
	}
	if signed(nil) == quiet {
		t.Error("a node that has said nothing is signed as one that logged nothing")
	}
	s := errorSources(coordmemory.New())
	s.Config, s.NodeStatuses = surface, unreadableRecords{}
	if sig, err := s.AdvisorSignature(t.Context()); err == nil {
		t.Errorf("a fleet that could not be read signed %q", sig)
	}
}
