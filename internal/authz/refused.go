package authz

import (
	"fmt"

	"github.com/crewlet/crewlet/internal/iam"
)

// Refused is a refusal reached INSIDE a write, on another node's rows, which its
// caller's own node had admitted: [Decide]'s refusal, or a credential that is
// over there.
//
// Exported fields throughout, since the estate router's wire (internal/estate)
// rebuilds an error type from them.
type Refused struct {
	// Over reports that the caller's credential no longer stands for anybody on
	// those rows, and the fields below it are then empty.
	Over bool

	// Reason, Grants and Recency are the decision's ([Decision]).
	Reason  Reason
	Grants  []iam.Grant
	Recency iam.Recency

	// Rows is what those rows held, and Newer whether that is more than the
	// rows the caller was admitted on held. Where it is, the caller's own node
	// decides again on rows at least as new, and says why itself.
	Rows  iam.RowsAt
	Newer bool
}

// RefusedBy is d, a refusal, as an error.
func RefusedBy(d Decision) *Refused {
	return &Refused{Reason: d.Reason, Grants: d.Grants, Recency: d.Recency}
}

// Decision is the refusal as [Decide] made it, for [RefusalFields].
func (r *Refused) Decision() Decision {
	return Decision{Reason: r.Reason, Grants: r.Grants, Recency: r.Recency}
}

func (r *Refused) Error() string {
	if r.Over {
		return "authz: the caller's credential is over on the rows the change was decided on"
	}
	return fmt.Sprintf("authz: refused on the rows the change was decided on: %s", r.Reason)
}
