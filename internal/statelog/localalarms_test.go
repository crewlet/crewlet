package statelog_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/objectives"
	"github.com/crewlet/crewlet/internal/statelog"
)

// ownMeasuresAlarming is a reading holding only what a node measures of itself
// (its store's volume and write-ahead log, its pool's waits, its objective
// meter's burns, its clock against the fleet's), each past its alarm, and that its own event log hasn't answered since.
func ownMeasuresAlarming() statelog.Reading {
	fast := objectives.BurnWindows()[0]
	return statelog.Reading{
		At:          reportAt,
		Unread:      map[statelog.Source]statelog.Unread{statelog.SourceSpend: {Kept: true, Since: reportAt.Add(-time.Hour)}},
		StoreVolume: "/var/lib/crewlet", StoreBytes: 10 << 30, FreeBytes: 1 << 30,
		WALBytes: 2 << 30, WALFile: "node.db",
		PoolWaitP95:    time.Second,
		BoxLineHarness: "claude-code", BoxLine: 2 << 30, BoxLineMost: 2737 << 20, BoxLineResumes: 180 << 20,
		BoxRoomHeld: 1, BoxRoomHeldSeat: "swe", BoxRoomHeldFor: time.Hour,
		BoxQuotaHeld: 1, BoxQuotaHeldSeat: "qa", BoxQuotaHeldFor: time.Hour,
		HoldsTurnedAway: 1, HoldsTurnedAwaySeat: "swe", HoldsTurnedAwayFor: 2 * time.Hour,
		SealedBoxWaits: 1, SealedBoxSeat: "swe", SealedBoxFor: time.Hour, SealedBoxWhy: "no answer",
		ReadingCounts: 3, ReadingCountsHeld: 180 << 20, ReadingBudget: 100 << 20,
		SpendUnread: 1, SpendUnreadUnknown: 1, SpendUnreadSeat: "swe", SpendUnreadAgo: time.Hour,
		FleetSettingsWaiting: []statelog.FleetSettingWaits{{Path: "stream.replicas", Want: "3 copies", Streams: 48, Done: 12,
			For: time.Hour, Waits: "node-c is away"}},
		FleetSettingsNotSet: []statelog.FleetSettingNotSet{{Path: "stream.replicas", File: "3 copies", Has: "1 copy", With: 48,
			Streams: 48, Set: "stream.replicas=3"}},
		ClockSkew: 2 * time.Hour, ClockSkewNodes: 3, ClockSkewApart: true, ClockSkewBound: time.Hour,
		ObjectiveBurns: []objectives.Burn{{Objective: objectives.SessionCarry, Window: fast,
			LongRate: 100, ShortRate: 100, LongBad: 10, LongEvents: 10}},
	}
}

// EVERY LOCAL RULE FIRES FROM THE NODE'S OWN MEASURES ALONE, both ways: what a
// node running no state log raises from its own measures is exactly the local
// kinds, the fifteen a seat-only node can meet, and the whole table raises no
// other kind from them. A rule marked local that read a log's or the fleet's
// inputs would never fire on such a node; a rule left unmarked would never be
// judged there.
//
// Mutation: clear the flag on volume_low or clock_skew, or mark apply_lag, and a
// check fails.
func TestEveryLocalRuleFiresFromTheNodesOwnMeasuresAlone(t *testing.T) {
	t.Parallel()
	want := []statelog.Kind{statelog.KindVolumeLow, statelog.KindWALLarge, statelog.KindPoolStarved,
		statelog.KindObjectiveBurn, statelog.KindBoxLineShort, statelog.KindBoxRoomHeld,
		statelog.KindBoxQuotaHeld, statelog.KindRunHoldTurnedAway, statelog.KindSealedBoxWaits,
		statelog.KindSpendUnread, statelog.KindAlarmsUnjudged, statelog.KindReadingCountsOver, statelog.KindClockSkew,
		statelog.KindFleetSettingWaits, statelog.KindFleetSettingNotSet}
	slices.Sort(want)
	local := slices.Sorted(slices.Values(statelog.LocalKinds()))
	if !slices.Equal(local, want) {
		t.Fatalf("the local kinds are %v, want %v", local, want)
	}
	r := ownMeasuresAlarming()
	raised := slices.Sorted(slices.Values(kindsOf(statelog.EvaluateLocal(r))))
	if !slices.Equal(raised, want) {
		t.Errorf("the node's own measures raise %v on its own table, want %v", raised, want)
	}
	whole := slices.Sorted(slices.Values(kindsOf(statelog.Evaluate(r))))
	if !slices.Equal(whole, want) {
		t.Errorf("the whole table raises %v from the node's own measures, want only %v", whole, want)
	}
	if got := statelog.EvaluateLocal(statelog.Reading{}); len(got) != 0 {
		t.Errorf("a node measuring nothing amiss raises %v", kindsOf(got))
	}
}

// A NODE'S OWN TABLE JUDGES NO OTHER RULE, however its reading reads: a node
// running no state log leaves every log's and the fleet's inputs at zero, and
// were one set, judging it there would be a second node raising what its own
// node raises.
//
// Mutation: evaluate the whole table in EvaluateLocal, and a check fails.
func TestEvaluateLocalJudgesNoOtherRule(t *testing.T) {
	t.Parallel()
	r := statelog.Reading{
		ApplyLag: time.Hour, ObjectsMissing: 3, ExecutorResumesBlocked: 1,
		ExecutorResumeBlockedSeat: "swe", ExecutorResumeBlockedNode: "sat-1",
		ExecutorResumeBlockedKind: "disk_full", ExecutorResumeBlockedFor: time.Hour,
		ExecutorEndingsStuck: 1, ExecutorEndingStuckFor: time.Hour,
	}
	others := []statelog.Kind{statelog.KindApplyLag, statelog.KindObjectsMissing,
		statelog.KindExecutorResumeBlocked, statelog.KindExecutorEndingWaits}
	whole := kindsOf(statelog.Evaluate(r))
	for _, kind := range others {
		if !slices.Contains(whole, kind) {
			t.Fatalf("premise: the whole table raises %v, want %s among them", whole, kind)
		}
	}
	if got := statelog.EvaluateLocal(r); len(got) != 0 {
		t.Errorf("a node's own table raised %v from inputs only a data node holds", kindsOf(got))
	}
}

// SPEND_UNREAD STANDS ON A CUT FIGURE TOO: a node whose window holds only
// launches whose spend was read in part raises it, and its detail names the
// kinds, none unknown and each cut, since a cut figure counts against a seat's
// cap short as an unknown one does.
//
// Mutation: raise the alarm on unknown launches alone, or drop the kinds from
// its detail, and this goes red.
func TestSpendUnreadStandsOnACutFigure(t *testing.T) {
	t.Parallel()
	r := statelog.Reading{SpendUnread: 2, SpendUnreadUnknown: 0, SpendUnreadSeat: "swe",
		SpendUnreadHarness: "codex 0.172.0", SpendUnreadWhy: "its reason", SpendUnreadAgo: time.Hour}
	var found *statelog.Alarm
	for _, a := range statelog.EvaluateLocal(r) {
		if a.Kind == statelog.KindSpendUnread {
			found = &a
		}
	}
	switch {
	case found == nil:
		t.Fatal("two cut launches raise no spend_unread")
	case !strings.Contains(found.Detail, "0 unknown, 2 cut"):
		t.Errorf("spend_unread's detail %q does not name its kinds, 0 unknown and 2 cut", found.Detail)
	case !strings.Contains(found.Detail, "swe's on codex 0.172.0, ") || !strings.HasSuffix(found.Detail, " ago: its reason)"):
		t.Errorf("spend_unread's detail %q does not name the newest's release and reason", found.Detail)
	}
}
