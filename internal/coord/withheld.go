package coord

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/words"
)

// FEATURES WHATEVER RUNS THE ENGINE WITHHOLDS (ADR-0209), written on the limits
// record beside the plan page a refusal links to, and refused wherever each is
// used. Every node reads them off the record's watch, as it reads the hold.

// Feature is one feature whatever runs the engine may withhold from the
// company, under the name a host's plan page reads from `want`.
type Feature string

// The features.
const (
	// FeatureApprovals is delegated decisions: agent seats deciding requests
	// in a person's place. Withheld, every request goes to people, as with
	// delegation off, the rules are kept, and a write may only remove rules,
	// kinds or escalation people, or turn delegation off.
	FeatureApprovals Feature = "approvals"
	// FeatureTeamBudgets is the token ceilings beneath the company's own: a
	// team's (`limits`, and a unit's `token_budget`), a seat's `token_budget`
	// and each person's (`assistant.token_budget`).
	// Withheld, one already set still holds, and none is added or changed.
	FeatureTeamBudgets Feature = "team_budgets"
	// FeatureAuditLog is the identity trail and the company trail of every
	// artifact. Withheld, every entry is still written, and neither is read;
	// the event log, the runtime audit's rows included, stays readable.
	FeatureAuditLog Feature = "audit_log"
	// FeatureAuditExport is the dashboard's download of the Audit screen's
	// rows. Withheld, nothing is downloaded.
	FeatureAuditExport Feature = "audit_export"
)

// Features is the closed set, in the order the record holds them.
var Features = []Feature{FeatureApprovals, FeatureTeamBudgets, FeatureAuditLog, FeatureAuditExport}

// Valid reports whether f is one of [Features].
func (f Feature) Valid() bool { return slices.Contains(Features, f) }

// WithheldUnreadRetrySeconds is how long a caller waits on a node that has
// not read the limits record yet: the health tick's five seconds, as a query
// answers a coordination store it could not reach.
const WithheldUnreadRetrySeconds = 5

// MaxPlanPageBytes bounds the plan page as stored ([TextBytes]). A host's page
// is its console's address and a company id, under a hundred bytes; a kibibyte
// leaves room for a long host and a query and keeps the record a small value.
const MaxPlanPageBytes = 1 << 10

// validateWithheld refuses a feature this engine cannot name, one named twice,
// or features out of the order of [Features], which every reader answers.
func validateWithheld(withheld []Feature) error {
	for i, f := range withheld {
		if !f.Valid() {
			return fmt.Errorf("%q is not %s", f, words.Or(Features))
		}
		if slices.Contains(withheld[:i], f) {
			return fmt.Errorf("%q is named twice", f)
		}
		if i > 0 && slices.Index(Features, f) < slices.Index(Features, withheld[i-1]) {
			return fmt.Errorf("%q comes before %q in the order of the features", f, withheld[i-1])
		}
	}
	return nil
}

// validatePlanPage refuses a plan page no member could be sent to: one past
// [MaxPlanPageBytes], not an https address, carrying user information or a
// fragment, or naming `want`, which the engine sets. Empty is none.
func validatePlanPage(page string) error {
	if page == "" {
		return nil
	}
	if n := TextBytes(page); n > MaxPlanPageBytes {
		return fmt.Errorf("takes %d bytes stored, and at most %d", n, MaxPlanPageBytes)
	}
	for i := range len(page) {
		if !uriByte(page[i]) {
			return errors.New("holds a character a URI may not (RFC 3986)")
		}
	}
	u, err := url.Parse(page)
	switch {
	case err != nil || u.Scheme != "https" || u.Opaque != "" || u.Host == "" || u.Hostname() == "":
		return errors.New("is not an https address")
	case u.User != nil:
		return errors.New("carries user information")
	case strings.Contains(page, "#"):
		return errors.New("carries a fragment, after which no query is read")
	case u.Query().Has("want"):
		return errors.New("names want, which the engine sets to what was asked")
	}
	return nil
}

// uriByte is what RFC 3986 allows in a URI: unreserved, reserved, and "%".
func uriByte(b byte) bool {
	switch {
	case 'a' <= b && b <= 'z', 'A' <= b && b <= 'Z', '0' <= b && b <= '9':
		return true
	}
	return strings.IndexByte("-._~:/?#[]@!$&'()*+,;=%", b) >= 0
}

// PlanLink is page with what was asked as its `want`, empty where no page is
// set: the address a refusal of f sends a member to.
func PlanLink(page string, f Feature) string {
	if page == "" {
		return ""
	}
	switch {
	case !strings.Contains(page, "?"):
		page += "?"
	case !strings.HasSuffix(page, "?") && !strings.HasSuffix(page, "&"):
		page += "&"
	}
	return page + "want=" + string(f)
}

// Withholding is what the record withholds, as every node holds it off the
// record's watch: the features, and the plan page a refusal links to.
type Withholding struct {
	Features []Feature
	PlanPage string
}

// Withholding is what l withholds.
func (l OperatorLimits) Withholding() Withholding {
	return Withholding{Features: slices.Clone(l.Withheld), PlanPage: l.PlanPage}
}

// Refuse is the refusal of a use of f, nil where f is not withheld.
func (w Withholding) Refuse(f Feature) error {
	if !slices.Contains(w.Features, f) {
		return nil
	}
	return &FeatureWithheldError{Feature: f, PlanPage: PlanLink(w.PlanPage, f)}
}

// FeatureWithheldError is a use of a feature whatever runs the engine
// withholds: refused `409 feature_withheld`, naming the feature, with the plan
// page to ask for it on. Nothing was done; a member cannot clear it, the host's
// write does.
type FeatureWithheldError struct {
	Feature Feature
	// PlanPage is the plan page with `want` set to Feature ([PlanLink]),
	// empty where none is set.
	PlanPage string
}

func (e *FeatureWithheldError) Error() string {
	return fmt.Sprintf("coord: %s is withheld from this company by whatever runs it", e.Feature)
}

// Detail is the refusal's machine-readable half, as every surface answers it:
// the feature, and the plan page where one is set.
func (e *FeatureWithheldError) Detail() map[string]any {
	detail := map[string]any{"feature": string(e.Feature)}
	if e.PlanPage != "" {
		detail["plan_page"] = e.PlanPage
	}
	return detail
}
