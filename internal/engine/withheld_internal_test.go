package engine

import (
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/delegated"
)

// setWithheld writes the withheld features and the plan page on the limits
// record as whatever runs the engine does, keeping every other limit.
func setWithheld(t *testing.T, fleet *coordmem.Fleet, page string, features ...coord.Feature) {
	t.Helper()
	l, _, err := fleet.OperatorLimits(t.Context())
	if err != nil {
		t.Fatalf("OperatorLimits: %v", err)
	}
	l.Withheld, l.PlanPage, l.SetAt = features, page, time.Now()
	if _, ok, err := fleet.SetOperatorLimits(t.Context(), l); err != nil || !ok {
		t.Fatalf("SetOperatorLimits = (%v, %v)", ok, err)
	}
}

// delegating turns delegated decisions on in e's running company: ssh_operate
// put to cto, escalated to ceo.
func delegating(e *Engine) {
	e.Company().Config.DelegatedDecisions = config.DelegatedDecisions{Enabled: true,
		Rules: []config.DelegatedRule{{Kinds: []delegated.Kind{delegated.KindSSHOperate},
			Delegates: []string{"cto"}, EscalateTo: []string{"ceo"}}}}
}

// EVERY NODE LEARNS WHAT THE COMPANY IS WITHHELD FROM THE RECORD'S WATCH, and
// a delegate decides nothing while approvals are withheld: two nodes read one
// record, each stops delegating when the host withholds approvals and starts
// again when it gives them back, and each refuses the audit log with a link to
// the plan page carrying what was asked.
//
// Mutation: drop the approvals check from the live rules, and a node delegates
// while they are withheld; adopt the features off anything but the watch, and
// the second node never learns.
func TestEveryNodeLearnsWhatTheCompanyIsWithheldAndDelegatesNothingWhileApprovalsAre(t *testing.T) {
	t.Parallel()
	fleet := coordmem.NewFleet()
	one, _ := holdingEngine(t, fleet)
	two, _ := holdingEngine(t, fleet)
	nodes := []*Engine{one, two}
	for _, e := range nodes {
		delegating(e)
		if _, _, _, ok := (delegatedRules{engine: e}).Rule(delegated.KindSSHOperate); !ok {
			t.Fatal("a company withholding nothing delegates nothing")
		}
	}
	const page = "https://console.example.com/companies/c1/plan"
	setWithheld(t, fleet, page, coord.FeatureApprovals, coord.FeatureAuditLog)
	waitFor(t, "both nodes to stop delegating", func() bool {
		for _, e := range nodes {
			if _, _, _, ok := (delegatedRules{engine: e}).Rule(delegated.KindSSHOperate); ok {
				return false
			}
		}
		return true
	})
	for _, e := range nodes {
		var withheld *coord.FeatureWithheldError
		if err := e.Withheld(coord.FeatureAuditLog); !errors.As(err, &withheld) ||
			withheld.PlanPage != page+"?want=audit_log" {
			t.Errorf("a node refuses the audit log with %v, want a link to the plan page", err)
		}
		if err := e.Withheld(coord.FeatureTeamBudgets); err != nil {
			t.Errorf("a feature not withheld = %v, want it allowed", err)
		}
	}
	setWithheld(t, fleet, page, coord.FeatureAuditLog)
	waitFor(t, "both nodes to delegate again", func() bool {
		for _, e := range nodes {
			if _, _, _, ok := (delegatedRules{engine: e}).Rule(delegated.KindSSHOperate); !ok {
				return false
			}
		}
		return true
	})
}

// A NODE THAT HAS NOT READ THE RECORD DELEGATES NOTHING AND SAYS SO: a use is
// unavailable rather than allowed, and a request goes to people, which is
// always safe, rather than to a delegate approvals may be withheld from.
//
// Mutation: read an unread copy as nothing withheld, and the rule is live.
func TestANodeThatHasNotReadTheRecordDelegatesNothing(t *testing.T) {
	t.Parallel()
	e, _ := engineOn(t)
	e.backends.Fleet = coordmem.NewFleet()
	delegating(e)
	if err := e.Withheld(coord.FeatureAuditLog); !errors.Is(err, coord.ErrUnavailable) {
		t.Errorf("a use before the record is read = %v, want it unavailable", err)
	}
	if _, _, _, ok := (delegatedRules{engine: e}).Rule(delegated.KindSSHOperate); ok {
		t.Error("a node that has not read the record delegated a request")
	}
}
