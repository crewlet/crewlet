package engine

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/org"
)

// scheduledNativeCompany is [nativeCleanupCompany] whose one seat keeps a
// schedule: a revision that arms the cron loop wherever it is applied.
const scheduledNativeCompany = nativeCleanupCompany + `    schedules:
      - name: standup
        cron: "30 9 * * *"
        task: "Post the standup thread"
`

// A COMPANY THAT STOPS FIRING ITS SCHEDULES LEAVES NO MARK, and one that keeps
// firing them keeps it. Mutation: leave it, and a node started after they are
// switched on again records every fire of the time between as missed; drop it on
// every apply, and an edit forgets the fires a node had not settled.
func TestSwitchingTheSchedulesOffDropsTheirMark(t *testing.T) {
	t.Parallel()
	e := newSandboxNode(t, nil)
	apply := func(enabled bool) {
		t.Helper()
		c, err := config.ParseCompany([]byte(scheduledNativeCompany))
		if err != nil {
			t.Fatalf("parse the company: %v", err)
		}
		if !enabled {
			c.Scheduling.Enabled = org.Off()
		}
		if _, _, err := e.Apply(t.Context(), c, time.Now()); err != nil {
			t.Fatalf("apply: %v", err)
		}
	}
	held := func() bool {
		t.Helper()
		m, err := e.backends.Fleet.FireMark(t.Context())
		if err != nil {
			t.Fatalf("read the mark: %v", err)
		}
		return !m.Through.IsZero()
	}
	apply(true)
	if _, moved, err := e.backends.Fleet.MoveFireMark(t.Context(),
		coord.FireMark{Through: time.Now().Add(-time.Minute)}); err != nil || !moved {
		t.Fatalf("write a mark: moved=%v, %v", moved, err)
	}
	if apply(true); !held() {
		t.Fatal("an apply that keeps the schedules on dropped their mark")
	}
	if apply(false); held() {
		t.Fatal("the schedules are off and how far they were settled is still on record")
	}
}
