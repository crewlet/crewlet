package coordtest

import (
	"context"
	"errors"

	"github.com/crewlet/crewlet/internal/coord"
)

// SetFloor writes row over whatever stands there, a damaged row too: how a test puts a
// domain's trim floor in place, which no trim may do ([coord.FloorRegister.PutFloor]).
// A write that another came before, as a running node's own trim, is made again.
func SetFloor(ctx context.Context, f coord.FloorRegister, row coord.TrimFloor) error {
	for {
		stands, _, err := f.Floor(ctx, row.Domain)
		if err != nil && !errors.Is(err, coord.ErrFloorUnreadable) {
			return err
		}
		row.Version = stands.Version
		if written, err := f.PutFloor(ctx, row); written || err != nil {
			return err
		}
	}
}
