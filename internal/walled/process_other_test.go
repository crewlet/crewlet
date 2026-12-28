//go:build !linux

package walled

import (
	"errors"
	"runtime"
	"strings"
	"testing"
)

// WHAT NEEDS THE WALLS IS NOT STARTED WHERE THERE ARE NONE, on either side, and nothing
// stands in for them.
func TestAPlatformWithoutTheWalls(t *testing.T) {
	p, err := Start(t.Context(), Command{Name: "echo", Memory: 256 << 20})
	if p != nil || !errors.Is(err, ErrNoLock) || !strings.Contains(err.Error(), "it needs Linux, and this is "+runtime.GOOS) {
		t.Errorf("a process here came to %v, want %v", err, ErrNoLock)
	}
	if asked := CanLock(); asked == nil || asked.Error() != err.Error() {
		t.Errorf("whoever only asks is told %v, and one that starts a process %v", asked, err)
	}
	if err := Run("echo", nil, nil); !errors.Is(err, ErrNoLock) {
		t.Errorf("running one here came to %v, want %v", err, ErrNoLock)
	}
	if err := StartAgain(Keep{Must: true}, nil); !errors.Is(err, ErrNoLock) {
		t.Errorf("starting again behind what there is not came to %v, want %v", err, ErrNoLock)
	}
	// One that goes on without Landlock where there is none goes on here.
	if err := StartAgain(Keep{}, nil); err != nil {
		t.Errorf("starting again without it came to %v", err)
	}

	// A caller that goes on all the same has a process that has ended.
	p = &Process{}
	if ch, err := p.Open(t.Context(), nil); ch != nil || !errors.Is(err, ErrNoLock) {
		t.Errorf("a channel to none came to %v, want %v", err, ErrNoLock)
	}
	<-p.Done()
	if err := p.Err(); !errors.Is(err, ErrNoLock) {
		t.Errorf("it ended with %v, want %v", err, ErrNoLock)
	}
	if err := errors.Join(p.Stop(t.Context()), p.Close()); err != nil {
		t.Errorf("ending none came to %v", err)
	}
}
