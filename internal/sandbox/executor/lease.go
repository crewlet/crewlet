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
// untouched for a lease, it is a dead run's, and the next launch of that harness over
// the directory removes it ([leased.look]).

// leaseSecondLookSeconds is how long after its first look a launch looks again at a
// file whose lease lapsed. A run whose machine slept renews within the first second it
// is awake ([heldRefresh]); five leave a busy one room, and only a launch that finds a
// dead run's file waits them.
const leaseSecondLookSeconds = 5

// leased is such a file, or a directory: record, the file of the work directory naming
// it, whose name ends in [stagingRecord]; dir, the harness's directory it is in; and
// names, the glob of every run's there, which no file of a person's matches.
type leased struct{ record, dir, names string }

// claim records name in l.dir as the run's, before the launch writes it, so one killed
// in between leaves nothing unnamed.
func (l leased) claim(ctx context.Context, box sandbox.Sandbox, name string) error {
	if err := box.WriteFile(ctx, l.record, []byte(l.dir+"/"+name)); err != nil {
		return fmt.Errorf("executor: recording the run's %s/%s: %w", l.dir, name, err)
	}
	return nil
}

// write claims the file name in l.dir and writes content there.
func (l leased) write(ctx context.Context, box sandbox.Sandbox, name string, content []byte) error {
	if err := l.claim(ctx, box, name); err != nil {
		return err
	}
	if err := box.WriteFile(ctx, l.dir+"/"+name, content); err != nil {
		return fmt.Errorf("executor: writing the run's %s/%s: %w", l.dir, name, err)
	}
	return nil
}

// release is the shell removing the box's own file, where its record names one of
// l.names in l.dir, since the run could write the record too, and the record.
func (l leased) release() string {
	return strings.NewReplacer("RECORD", shellword.Quote(l.record), "DIR", shellword.Quote(l.dir), "NAMES", l.names).Replace(
		`( if [ -f RECORD ] && [ ! -L RECORD ]; then lsr=$(cat RECORD); for lsf in DIR/NAMES; do ` +
			`[ "$lsf" != "$lsr" ] || rm -f "$lsf"; done; fi; rm -rf RECORD )`)
}

// look is the shell running gone, given the path as $1, on every run's file in l.dir whose
// lease lapsed, now read
// where the first is met ([heldNow]); a time that cannot be read removes nothing. IT
// LOOKS TWICE ([leaseSecondLookSeconds]) and takes what lapsed at both: where one
// machine's runs slept past the lease and wake together, a launch may look before the
// live run's next touch. A run stopped alone past the lease (a paused container) loses
// its file.
func (l leased) look(gone string) string {
	dir := shellword.Quote(l.dir)
	return strings.NewReplacer("DIR", dir, "NAMES", l.names, "NOW", heldNow(dir+"/.crewlet-now.$$"),
		"TIME", heldTime(`"$lsf"`), "AGE", heldAge, "LAPSE", strconv.Itoa(heldLapseSeconds),
		"AGAIN", strconv.Itoa(leaseSecondLookSeconds), "GONE", gone).Replace(
		`( lapsed() { hrw=; for lsf in DIR/NAMES; do [ -e "$lsf" ] && [ ! -L "$lsf" ] || continue; ` +
			`[ -n "$hrw" ] || { NOW; }; TIME; AGE; [ "$hrg" -lt "$1" ] || "$2" "$lsf"; done; }; ` +
			`lsfound() { lsd=1; }; lsgone() { GONE; }; lsd=; lapsed LAPSE lsfound; ` +
			`[ -z "$lsd" ] || ! sleep AGAIN || lapsed $((LAPSE + AGAIN)) lsgone; : )`)
}

// lookOver removes the dead runs' files from l.dir ([leased.look]).
func (l leased) lookOver(ctx context.Context, box sandbox.Sandbox) error {
	return execOK(ctx, box, l.look(`rm -rf "$1"`), "looking over "+l.dir+" for what dead runs left")
}
