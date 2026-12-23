package personpush

import (
	"context"

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// MayRaise reports whether p may raise the token limit of the agent seat handle
// in unit, or the company's own where handle is "": an administrator any, and a
// lead those of the seats they lead. A spent limit is told to nobody else.
//
// DECIDED AS THE WRITE IS (internal/api/configapi), at a read's proof
// ([authz.WithCheck]): one whose step-up has lapsed may still raise it, and is
// asked for a fresh one when they do. An error is a chart this node cannot read
// yet, never a "no".
func MayRaise(ctx context.Context, p iam.Principal, handle, unit string, chart authz.Chart,
	clock fleettime.Clock) (bool, error) {

	ctx = authz.WithCheck(ctx)
	company := authz.Decide(ctx, p, authz.ActionConfigWrite, authz.Object{Kind: authz.KindCompany},
		authz.NoChart{}, clock)
	if company.Allowed || handle == "" {
		return company.Allowed, company.Err
	}
	seat := authz.Decide(ctx, p, authz.ActionOrgWrite,
		authz.Object{Kind: authz.KindUnit, ID: handle, Container: unit}, chart, clock)
	return seat.Allowed, seat.Err
}
