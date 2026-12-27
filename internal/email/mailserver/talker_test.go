package mailserver

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/walled"
)

// WHOEVER KNOWS HOW TO END THE PROCESS HAS THIS MACHINE START FEWER, the more often he does it.
// The first end costs nobody a wait, and one that comes a day later is a first one again.
func TestTheNextProcessWaitsLonger(t *testing.T) {
	at := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	var p pause
	for n, c := range []struct {
		lived, waits time.Duration
	}{
		{0, 0}, {time.Second, firstPause}, {time.Second, 2 * firstPause}, {longestPause, 4 * firstPause}, {0, 8 * firstPause}, {0, 16 * firstPause},
		{0, 32 * firstPause}, {0, longestPause}, {0, longestPause}, {longestPause + 1, 0}, {0, firstPause},
	} {
		p.until = at
		p.ended(c.lived, at)
		if want := at.Add(c.waits); !p.until.Equal(want) {
			t.Errorf("behind end %d, of one that lived for %s, the next may start at %s, want %s", n+1, c.lived, p.until, want)
		}
	}
}

// WHOSE DOING IT IS THAT A TALK IS CUT decides whether everybody else's ends with it.
func TestWhoseDoingItIsThatATalkIsCut(t *testing.T) {
	over, leave := context.WithCancelCause(t.Context())
	leave(errHasGone)
	why := errors.New("no descriptor is left")
	asking, answered := newCourse(), newCourse()
	connect := talking{What: askedConnect}
	for c, code := range map[*course]int{asking: waits, answered: 250} {
		if _, err := c.goes(said{connect, code, false}); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		ctx    context.Context
		course *course
		heard  error
		want   error // nil for a lie
	}{
		"it says nothing for too long":      {t.Context(), answered, errLate, nil},
		"nor does it say goodbye":           {over, answered, errLate, errHasGone},
		"the door says nothing":             {t.Context(), asking, errDoorIs, errDoorIs},
		"it leaves without its answer":      {t.Context(), asking, io.EOF, nil},
		"it goes silent":                    {t.Context(), answered, io.ErrUnexpectedEOF, nil},
		"it crashes":                        {t.Context(), answered, walled.ErrStopped, walled.ErrStopped},
		"something is wrong with this side": {t.Context(), answered, why, why},
	} {
		err := (&conversation{course: course{last: c.course.last, waits: c.course.waits}}).cameTo(c.ctx, c.heard)
		var bad lie
		if errors.As(err, &bad) != (c.want == nil) || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("%s: it is %v, want %v", name, err, c.want)
		}
	}
	if err := (&conversation{course: course{last: askedConnect}}).cameTo(t.Context(), io.EOF); err != nil {
		t.Errorf("one that is over is %v", err)
	}
	for c, want := range map[*course]error{asking: errDoorIs, answered: errLate} {
		if err := c.late(); !errors.Is(err, want) {
			t.Errorf("a talk that is late is %v, want %v", err, want)
		}
	}
}
