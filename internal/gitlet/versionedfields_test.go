package gitlet_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/gitlet"
)

// A CODE RECORD VERSION IS CLOSED THE MOMENT A BUILD READS IT, on the tracker's
// rule (internal/worklet's TestAClosedRecordVersionGainsNoField): every version
// the table has held is listed with exactly its fields, and a row joining a
// closed version fails, because a build that already reads that version would
// apply the record without the field.
//
// Mutation: a field joining version 2 — a fifth row at gitlet.WorkingForVersion
// — red.
//
// The versions are keyed by their constants, so two record pieces that claim
// one version do not compile together.
func TestAClosedCodeRecordVersionGainsNoField(t *testing.T) {
	t.Parallel()
	closed := map[int][]string{
		gitlet.WorkingForVersion: {"ChangeRouting.WorkingFor", "Mutation.WorkingFor",
			"PushEntry.Routing.WorkingFor", "PushEntry.WorkingFor"},
		gitlet.OwnedPathsVersion: {"MatchedOwner.Paths", "OwnerAsk.Paths", "OwnerAsk.PathsOmitted",
			"Revise.MeasuredAt"},
		gitlet.ViewedVersion:      {"RecordEnvelope.Op viewed", "RecordEnvelope.Op viewed_key"},
		gitlet.OfferedVersion:     {"PushEntry.Offered"},
		gitlet.CheckCountsVersion: {"CheckFinished.LogLines", "CheckFinished.TailCut", "CheckFinished.Tests"},
		gitlet.TestedInVersion:    {"Ejection.TestedIn"},
		gitlet.GateChecksVersion: {"CheckFinished.Required", "CheckStarted.Required",
			"Ejection.Reason checks_undefined"},
		gitlet.RevertsVersion:      {"ChangeOption.Reverts"},
		gitlet.CommentEditsVersion: {"RecordEnvelope.Op comment_delete", "RecordEnvelope.Op comment_edit"},
		gitlet.CarrierGrantsVersion: {"ChangeRouting.WorkingFor.Grants", "Mutation.WorkingFor.Grants",
			"PushEntry.Routing.WorkingFor.Grants", "PushEntry.WorkingFor.Grants"},
	}
	got := map[int][]string{}
	for _, field := range (gitlet.Domain{}).RecordFields() {
		got[field.Since] = append(got[field.Since], field.Name)
	}
	for version, want := range closed {
		fields := slices.Sorted(slices.Values(got[version]))
		if !slices.Equal(fields, want) {
			t.Errorf("record version %d holds %v and was closed holding %v; a field joining it is applied "+
				"without that field by every build that already reads %d, so stamp it at %d", version, fields,
				want, version, gitlet.RecordVersion+1)
		}
	}
	for version := range got {
		if _, known := closed[version]; !known {
			t.Errorf("record version %d is not listed as closed: list it with its fields, so the next field "+
				"cannot join it", version)
		}
	}
}
