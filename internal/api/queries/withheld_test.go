package queries_test

import (
	"errors"
	"testing"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/iam"
)

// withholding is a Withheld source that withholds features, with a plan page.
func withholding(features ...coord.Feature) func(coord.Feature) error {
	held := coord.Withholding{Features: features, PlanPage: "https://console.example.com/plan"}
	return held.Refuse
}

// THE COMPANY TRAIL OF EVERY ARTIFACT IS THE AUDIT LOG'S, refused while it is
// withheld with the plan page carrying what was asked, and answered once it is
// given back.
//
// Mutation: drop the trail's withheld check, and the administrator reads it.
func TestTheArtifactTrailIsRefusedWhileTheAuditLogIsWithheld(t *testing.T) {
	t.Parallel()
	r := queries.NewRegistry()
	queries.Register(r, queries.Sources{Artifacts: artifactsSeam(&artifactsEstate{}),
		Withheld: withholding(coord.FeatureAuditLog)})
	_, err := r.Answer(seated(t, "ada", iam.GrantAdmin), "artifact_trail", nil)
	var refused *coord.FeatureWithheldError
	if !errors.As(err, &refused) || refused.Feature != coord.FeatureAuditLog ||
		refused.PlanPage != "https://console.example.com/plan?want=audit_log" {
		t.Fatalf("the trail while the audit log is withheld: %v, want it refused with the plan link", err)
	}
	r = queries.NewRegistry()
	queries.Register(r, queries.Sources{Artifacts: artifactsSeam(&artifactsEstate{}),
		Withheld: withholding(coord.FeatureAuditExport)})
	if _, err := r.Answer(seated(t, "ada", iam.GrantAdmin), "artifact_trail", nil); err != nil {
		t.Errorf("the trail while only the export is withheld: %v, want it answered", err)
	}
}

// A MEMBER LEARNS WHAT THE COMPANY IS WITHHELD BESIDE THE NOTICES, each with
// the plan page carrying it as `want`, so a screen offering one says so before
// it is used; none withheld is an empty list.
//
// Mutation: leave the plan link off, and the member has nowhere to ask.
func TestAMemberLearnsWhatTheCompanyIsWithheldBesideTheNotices(t *testing.T) {
	t.Parallel()
	fleet := coordmemory.NewFleet()
	empty := answer(t, queries.Sources{OperatorLimits: fleet}, "operator_notices", nil).(queries.OperatorNotices)
	if empty.Withheld == nil || len(empty.Withheld) != 0 {
		t.Errorf("a company withholding nothing is told %#v, want an empty list", empty.Withheld)
	}
	if _, ok, err := fleet.SetOperatorLimits(t.Context(), coord.OperatorLimits{SetAt: pinned,
		Withheld: []coord.Feature{coord.FeatureApprovals, coord.FeatureAuditLog},
		PlanPage: "https://console.example.com/plan"}); err != nil || !ok {
		t.Fatalf("premise: SetOperatorLimits = (%v, %v)", ok, err)
	}
	got := answer(t, queries.Sources{OperatorLimits: fleet}, "operator_notices", nil).(queries.OperatorNotices)
	want := []queries.WithheldFeature{
		{Feature: coord.FeatureApprovals, PlanPage: "https://console.example.com/plan?want=approvals"},
		{Feature: coord.FeatureAuditLog, PlanPage: "https://console.example.com/plan?want=audit_log"},
	}
	if len(got.Withheld) != len(want) || got.Withheld[0] != want[0] || got.Withheld[1] != want[1] {
		t.Errorf("a member is told %+v, want %+v", got.Withheld, want)
	}
}
