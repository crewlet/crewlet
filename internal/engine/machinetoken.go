package engine

import (
	"context"

	"github.com/crewlet/crewlet/internal/iam/credential"
)

// MachineToken is the row a presented machine token (a personal access or
// service account token) is checked against by the request guard's third
// credential arm, as internal/iam/credential's table reads it, from this node's
// rows or a data node's ([callerRows]). An error is the unknown arm: no
// directory answers [errNoDirectory], never a "no such token" empty row, a 401
// to a pipeline whose token is fine.
func (e *Engine) MachineToken(ctx context.Context, presented credential.Token) (
	credential.TokenRow, error) {

	rows, ok := e.callerRows(ctx)
	if !ok {
		return credential.TokenRow{}, errNoDirectory
	}
	return rows.machineToken(ctx, presented)
}
