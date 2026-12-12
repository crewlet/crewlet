package config_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/delegated"
)

// A WRITE NARROWS DELEGATION ONLY BY REMOVING (ADR-0209): rules, kinds or
// escalation people, each rule kept in its place; turning it off takes nothing
// up, and a reorder, an addition, a panel's delegate removed (one then decides
// alone where two had to agree) or any other change while on does.
//
// Mutation: match rules by position, and removing the first rule reads as a
// change; skip the order, and a reorder reads as a narrowing.
func TestOnlyRemovingNarrowsDelegation(t *testing.T) {
	t.Parallel()
	rule := func(kinds []delegated.Kind, delegates, escalate []string) config.DelegatedRule {
		return config.DelegatedRule{Kinds: kinds, Delegates: delegates, EscalateTo: escalate}
	}
	merge := rule([]delegated.Kind{delegated.KindPRMerge, delegated.KindDeploy}, []string{"a", "b"},
		[]string{"ops", "eng"})
	ssh := rule([]delegated.Kind{delegated.KindSSHOperate}, []string{"c"}, []string{"ops"})
	company := func(enabled bool, rules ...config.DelegatedRule) *config.Company {
		return &config.Company{DelegatedDecisions: config.DelegatedDecisions{Enabled: enabled, Rules: rules}}
	}
	prior := company(true, merge, ssh)
	for _, c := range []struct {
		name  string
		next  *config.Company
		taken bool
	}{
		{"kept as it was", company(true, merge, ssh), false},
		{"turned off and reshaped", company(false, ssh, merge), false},
		{"the first rule removed", company(true, ssh), false},
		{"a kind and a person removed", company(true,
			rule([]delegated.Kind{delegated.KindPRMerge}, []string{"a", "b"}, []string{"ops"}), ssh), false},
		{"a panel's delegate removed", company(true,
			rule(merge.Kinds, []string{"a"}, merge.EscalateTo), ssh), true},
		{"the rules reordered", company(true, ssh, merge), true},
		{"a person added", company(true, merge,
			rule([]delegated.Kind{delegated.KindSSHOperate}, []string{"c"}, []string{"ops", "eng"})), true},
		{"a spot-check rate set", company(true, merge, config.DelegatedRule{Kinds: ssh.Kinds,
			Delegates: ssh.Delegates, EscalateTo: ssh.EscalateTo, SampleOneIn: 5}), true},
	} {
		if got := config.DelegationTakenUp(c.next, prior); got != c.taken {
			t.Errorf("%s: taken up = %t, want %t", c.name, got, c.taken)
		}
	}
	if !config.DelegationTakenUp(company(true, ssh), company(false, merge, ssh)) {
		t.Error("turning delegation on with fewer rules read as a narrowing")
	}
}
