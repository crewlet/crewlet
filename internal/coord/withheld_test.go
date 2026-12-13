package coord_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// A PLAN PAGE NO MEMBER COULD BE SENT TO IS REFUSED before anything is stored:
// another scheme, user information, a fragment, a `want` the engine sets, a
// character no URI holds, or one past its bound as stored.
//
// Mutation: drop any arm of the plan page's check, and its case is stored.
func TestALimitsRecordRefusesAPlanPageNoMemberCouldBeSentTo(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	for _, good := range []string{"", "https://console.example.com/companies/c1/plan",
		"https://console.example.com:8443/plan?company=c1"} {
		if err := (coord.OperatorLimits{SetAt: at, PlanPage: good}).Validate(); err != nil {
			t.Errorf("plan page %q = %v, want it held", good, err)
		}
	}
	for _, bad := range []string{"http://console.example.com/plan", "https:///plan",
		"https://ana@console.example.com/plan", "https://console.example.com/plan#top",
		"https://console.example.com/plan?want=approvals", "https://console.example.com/pl an",
		"javascript:alert(1)", "https://console.example.com/" + strings.Repeat("a", coord.MaxPlanPageBytes)} {
		err := (coord.OperatorLimits{SetAt: at, PlanPage: bad}).Validate()
		if !errors.Is(err, coord.ErrInvalidOperatorLimits) || !strings.Contains(err.Error(), "plan_page") {
			t.Errorf("plan page %q = %v, want it refused naming plan_page", bad, err)
		}
	}
}

// A WITHHELD FEATURE IS ONE THIS ENGINE NAMES, ONCE, IN THE ORDER OF THE
// FEATURES: a name it cannot enforce would read as withheld and refuse
// nothing, and every reader answers the record in that order.
//
// Mutation: drop the duplicate or the order check, and its case is stored.
func TestALimitsRecordWithholdsOnlyFeaturesItNamesOnce(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	if err := (coord.OperatorLimits{SetAt: at, Withheld: coord.Features}).Validate(); err != nil {
		t.Fatalf("every feature withheld = %v, want it held", err)
	}
	for _, bad := range [][]coord.Feature{{"sso"}, {coord.FeatureAuditLog, coord.FeatureAuditLog}, {""},
		{coord.FeatureAuditExport, coord.FeatureApprovals}} {
		if err := (coord.OperatorLimits{SetAt: at, Withheld: bad}).Validate(); !errors.Is(err,
			coord.ErrInvalidOperatorLimits) {
			t.Errorf("withheld %q = %v, want it refused", bad, err)
		}
	}
}

// A REFUSAL LINKS TO THE PLAN PAGE WITH WHAT WAS ASKED, whatever query the page
// already carries, and to nothing where no page is set; a feature not withheld
// is not refused.
//
// Mutation: link without `want`, or join it with a second `?`, and a case fails.
func TestAWithheldFeaturesRefusalLinksToThePlanPageWithWhatWasAsked(t *testing.T) {
	t.Parallel()
	for page, want := range map[string]string{
		"https://console.example.com/plan":           "https://console.example.com/plan?want=audit_log",
		"https://console.example.com/plan?":          "https://console.example.com/plan?want=audit_log",
		"https://console.example.com/plan?company=7": "https://console.example.com/plan?company=7&want=audit_log",
		"": "",
	} {
		limits := coord.OperatorLimits{Withheld: []coord.Feature{coord.FeatureAuditLog}, PlanPage: page}
		var withheld *coord.FeatureWithheldError
		if err := limits.Withholding().Refuse(coord.FeatureAuditLog); !errors.As(err, &withheld) ||
			withheld.Feature != coord.FeatureAuditLog || withheld.PlanPage != want {
			t.Errorf("the refusal under plan page %q = %v, want one linking %q", page, err, want)
		}
		if err := limits.Withholding().Refuse(coord.FeatureApprovals); err != nil {
			t.Errorf("a feature not withheld = %v, want it allowed", err)
		}
	}
	detail := (&coord.FeatureWithheldError{Feature: coord.FeatureApprovals}).Detail()
	if _, linked := detail["plan_page"]; linked || detail["feature"] != "approvals" {
		t.Errorf("a refusal with no plan page carries %v, want the feature alone", detail)
	}
}
