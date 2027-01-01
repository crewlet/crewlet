package jetstream

import (
	"context"
	"testing"
)

// NOBODY ASKS A RESTORE'S MEMBER HOW ITS STREAMS ARE, which nats-server answers from what it writes as it restores them: nothing compares
// its copies, answers for them as another member leaves, or looks for those that it no longer writes. A member of any other kind does all three.
//
// Mutations: start them in a restore too; start them for no member.
func TestNobodyAsksARestoresMemberHowItsStreamsAre(t *testing.T) {
	t.Parallel()
	other := loneMember(t).embedded
	restored := startedAlone(t, "restored", func(ctx context.Context, cfg Config) (*Coordination, error) {
		return OpenRestoreMember(ctx, cfg, true)
	}, (*Coordination).Close)
	for name, tc := range map[string]struct {
		is   *embeddedServer
		asks bool
	}{"a member": {other, true}, "a restore's": {restored.owned, false}} {
		if !tc.is.metaGroup {
			t.Fatalf("the premise: %s is in no group", name)
		}
		if copies, stops, steps := tc.is.copies != nil, tc.is.stopped != nil, tc.is.steps != nil; copies != tc.asks || stops != tc.asks || steps != tc.asks {
			t.Errorf("%s: its copies are compared: %t, its writes looked after: %t, it answers for them: %t, want %t", name, copies, stops, steps, tc.asks)
		}
	}
}
