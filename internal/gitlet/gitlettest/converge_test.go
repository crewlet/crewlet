package gitlettest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// levels is a fleet of one data node whose Level a case answers.
type levels struct {
	Fleet
	level func(context.Context) error
	asked int
}

func (l *levels) DataNodes() []string { return []string{"dn-1"} }

func (l *levels) Level(ctx context.Context, _ string) error {
	l.asked++
	return l.level(ctx)
}

// behind is a check's read refused as one cache reports it.
func behind() error {
	return fmt.Errorf("dn-1's cache of web: sync: %w", &statelog.Refused{
		Code: statelog.RefuseBehind, Level: statelog.ReadLinearizable, Detail: "this node has not reached 999"})
}

// A read refused because a data node is behind compared nothing, so the check
// is made again once the node has caught up, and says what it then finds
// (#3305: it failed the case before as "the caches are not the rows").
func TestACheckRefusedBehindIsMadeAgain(t *testing.T) {
	differ := errors.New("packs differ")
	for name, found := range map[string]error{"and passes": nil, "and finds a cache that differs": differ} {
		t.Run(name, func(t *testing.T) {
			f := &levels{level: func(context.Context) error { return nil }}
			checks := 0
			err := caughtUp(t.Context(), f, func() error {
				if checks++; checks < 3 {
					return behind()
				}
				return found
			})
			if !errors.Is(err, found) || checks != 3 || f.asked != 2 {
				t.Fatalf("the check answered %v after %d checks and %d waits, want %v after 3 and 2",
					err, checks, f.asked, found)
			}
		})
	}
}

// A cache that differs fails at once, a read refused beside it or not: made
// again, the check could pass over a difference healed meanwhile.
func TestACacheThatDiffersIsNeverCheckedAgain(t *testing.T) {
	differ := errors.New("packs differ")
	f := &levels{level: func(context.Context) error { return nil }}
	checks := 0
	err := caughtUp(t.Context(), f, func() error {
		if checks++; checks > 1 {
			return nil
		}
		return compared([]error{behind(), differ})
	})
	if !errors.Is(err, differ) || checks != 1 {
		t.Fatalf("the check answered %v after %d checks, want the difference after one", err, checks)
	}
}

// A data node that stands still ends the check within its bound, named as a
// standstill with what the node reached, and so does one whose reads are
// refused although it reached the log's end.
func TestADataNodeThatStandsStillIsNamed(t *testing.T) {
	// No divisor of the bound: a look that ended with it could count either side.
	const look = 7 * time.Second
	for _, c := range []struct {
		name, want string
		level      func(context.Context) error
		took       time.Duration
	}{
		{"short of the end", "dn-1 reached 998 of the log's 1000", func(ctx context.Context) error {
			<-ctx.Done()
			return fmt.Errorf("dn-1 reached 998 of the log's 1000: %w", ctx.Err())
		}, catchUpBound},
		{"at the end", "every data node applies the code log's end", func(context.Context) error {
			time.Sleep(look) //fixedwait:simulated a look at the nodes that takes this long
			return nil
		}, catchUpBound.Truncate(look) + look},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				err := caughtUp(t.Context(), &levels{level: c.level}, behind)
				if err == nil || !strings.Contains(err.Error(), c.want) || !refusedBehind(err) {
					t.Fatalf("the check answered %v, want %q and the refused read", err, c.want)
				}
				if took := time.Since(began); took != c.took {
					t.Errorf("the check ended after %s, want %s, the first look past its bound of %s", took, c.took, catchUpBound)
				}
			})
		})
	}
}
