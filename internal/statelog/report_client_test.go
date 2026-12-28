package statelog_test

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/statelog"
)

// The retention report's closed sets, which the dashboard copies, match the
// engine's both ways (internal/clientsource): an engine value the dashboard's
// union lacks falls to a renderer's default arm (an unknown trim floor state
// reads as "no conclusion yet"), and a dashboard value the engine never sends is
// a branch nothing reaches.
func TestTheDashboardKnowsEveryRetentionReportState(t *testing.T) {
	t.Parallel()
	for _, gate := range []struct {
		declaration string
		engine      []string
	}{
		{"RetentionTrimFloorState", stringsOf(statelog.TrimFloorStates())},
		{"RetentionGenerationState", stringsOf(statelog.GenerationStates())},
		{"RetentionIdentityCause", stringsOf(statelog.IdentityCauses())},
		{"RetentionRowsStanding", stringsOf(statelog.RowsStandings())},
		{"RetentionTermName", stringsOf(statelog.TermNames)},
	} {
		client, err := clientsource.Union(clientsource.Tree(t), gate.declaration)
		if err != nil {
			t.Fatal(err)
		}
		if len(client) == 0 {
			t.Fatalf("%s names nothing, so this gate certifies nothing", gate.declaration)
		}
		for _, v := range gate.engine {
			if !slices.Contains(client, v) {
				t.Errorf("the engine sends %q and the dashboard's %s does not name it "+
					"(it names %v)", v, gate.declaration, client)
			}
		}
		for _, v := range client {
			if !slices.Contains(gate.engine, v) {
				t.Errorf("the dashboard names %q, which the engine never sends (%v)",
					v, gate.engine)
			}
		}
	}
}

// The snapshot floor's donor count is the engine's: Settings › Retention tells
// an operator to reach "M donors", so a drifted copy names the wrong number.
func TestTheDashboardCountsTheDonorsTheSnapshotFloorRequires(t *testing.T) {
	t.Parallel()
	raw, err := clientsource.Scalar(clientsource.Tree(t), "SNAPSHOT_DONORS_REQUIRED")
	if err != nil {
		t.Fatal(err)
	}
	if client, err := strconv.Atoi(raw); err != nil || client != statelog.SnapshotDonorsRequired {
		t.Errorf("the dashboard requires %q snapshot donors and the engine %d: change "+
			"SNAPSHOT_DONORS_REQUIRED in dashboard/src/contract/retention.ts to the engine's figure",
			raw, statelog.SnapshotDonorsRequired)
	}
}

// THE SPANS A PAGE PROMISES ARE THE ENGINE'S: how long an alarm stands before it reaches an
// Inbox, and how long it stays clear before its finding closes.
//
// Mutation: change either on one side.
func TestTheDashboardSaysTheAlarmsOwnSpans(t *testing.T) {
	t.Parallel()
	for name, engine := range map[string]time.Duration{
		"NOTICE_AFTER_MINUTES": statelog.DeferralGrace,
		"CLOSES_AFTER_MINUTES": statelog.RelapseWindow,
	} {
		raw, err := clientsource.Scalar(clientsource.Tree(t), name)
		if err != nil {
			t.Fatal(err)
		}
		if client, err := strconv.Atoi(raw); err != nil || time.Duration(client)*time.Minute != engine {
			t.Errorf("%s is %s in dashboard/src/contract/alarms.ts and %v in the engine, whose figure it is",
				name, raw, engine)
		}
	}
}

// THE DASHBOARD SAYS MORE BESIDE TWO ALARMS, WHICH IT KNOWS BY THEIR KIND: how a node is removed
// beside the one that may ask for it, and whose file it is beside the one over a node's file.
//
// Mutation: rename either kind on one side.
func TestTheDashboardKnowsTheAlarmsItActsOn(t *testing.T) {
	t.Parallel()
	source := clientsource.Tree(t)
	for name, kind := range map[string]statelog.Kind{
		"NODE_GONE_ALARM":             statelog.KindNodeGone,
		"FLEET_SETTING_NOT_SET_ALARM": statelog.KindFleetSettingNotSet,
	} {
		if client, err := clientsource.Scalar(source, name); err != nil {
			t.Error(err)
		} else if statelog.Kind(client) != kind {
			t.Errorf("%s is %q in dashboard/src/contract/alarms.ts and %q in the engine, whose kind it is",
				name, client, kind)
		}
	}
}

// stringsOf is a named-string enum's values as plain strings.
func stringsOf[T ~string](values []T) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		out = append(out, string(v))
	}
	return out
}
