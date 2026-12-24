package executor

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// WHAT A RUN PUTS IN A HARNESS'S DIRECTORY THAT LIES OUT OF ITS BOX'S HOME, for its
// harness to find there, has a name of the run's own, since another box's run may use
// the same directory: a file no other run writes, so nothing is held or put back
// ([holdHomeAt]). Its box removes it by the record of it, as the run ends and before
// every launch. One whose box never launches again is told by its time, which the
// run's script renews as it does its staging's ([stagingRecord], [heldRefresh]):
// untouched for a lease, it is a dead run's and the next look removes it. THE PRICE is a
// shared hold's ([heldLeaseReapKept]): a run whose machine slept past the lease may
// lose it.

// leased is such a file: record, the file of the work directory naming it, whose name
// ends in [stagingRecord]; dir, the harness's directory it is in; and names, the glob
// of every run's there, which no file of a person's matches.
type leased struct{ record, dir, names string }

// write records the file name in l.dir and then writes content there, so a launch
// killed in between leaves nothing unnamed.
func (l leased) write(ctx context.Context, box sandbox.Sandbox, name string, content []byte) error {
	at := l.dir + "/" + name
	if err := box.WriteFile(ctx, l.record, []byte(at)); err != nil {
		return fmt.Errorf("executor: recording the run's %s: %w", at, err)
	}
	if err := box.WriteFile(ctx, at, content); err != nil {
		return fmt.Errorf("executor: writing the run's %s: %w", at, err)
	}
	return nil
}

// release is the shell removing the box's own file, where its record names one of
// l.names in l.dir, since the run could write the record too; the record; and every
// other whose lease lapsed, now being read where the first of them is met ([heldNow]).
// A time that cannot be read removes nothing.
func (l leased) release() string {
	q := shellword.Quote
	return strings.NewReplacer("RECORD", q(l.record), "DIR", q(l.dir), "NAMES", l.names,
		"NOW", heldNow(q(l.dir)+"/.crewlet-now.$$"), "TIME", heldTime(`"$lsf"`), "AGE", heldAge,
		"LAPSE", strconv.Itoa(heldLapseSeconds)).Replace(
		`( if [ -f RECORD ] && [ ! -L RECORD ]; then lsr=$(cat RECORD); for lsf in DIR/NAMES; do ` +
			`[ "$lsf" != "$lsr" ] || rm -f "$lsf"; done; fi; rm -rf RECORD; hrw=; for lsf in DIR/NAMES; do ` +
			`[ -f "$lsf" ] && [ ! -L "$lsf" ] || continue; [ -n "$hrw" ] || { NOW; }; TIME; AGE; ` +
			`[ "$hrg" -lt LAPSE ] || rm -f "$lsf"; done; : )`)
}
