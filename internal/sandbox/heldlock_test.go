package sandbox

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/hostbox"
)

// NOBODY ASKED IS NO ANSWER: where the shared login's lock is held, or the launch is over
// first, whether an old place holds a copy of that login is not known, so the box is not
// marked for good, the place stays on its record, and the keep, which can ask, keeps it.
//
// Mutation: read a lock nobody got as another login.
func TestAHeldLockMarksNoBox(t *testing.T) {
	t.Parallel()
	const theShared = `{"token":"another-seats-refresh"}`
	for name, cut := range map[string]bool{"past every wait": false, "as the launch is cut": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				b := replacedLink(t, theShared)
				writeFile(t, b.shared, theShared)
				release, err := hostbox.LockCredentials(t.Context(), filepath.Dir(b.shared))
				if err != nil {
					t.Fatal(err)
				}
				ctx, end := context.WithCancel(t.Context())
				defer end()
				if cut {
					time.AfterFunc(200*time.Millisecond, end)
				}
				held, err := b.Sandbox.(loginHolder).HoldSeeded(ctx, b.files, testRules(b.files), wholeFiles(loginRel))
				release()
				if !cut && (err != nil || held.keptOut != "") {
					t.Fatalf("HoldSeeded: %+v, %v; want the launch to go on", held, err)
				}
				if err = b.layout.unmarked(); err != nil {
					t.Errorf("the box is marked: %v", err)
				}
				if record, err := seededLogins(b.layout); err != nil || record[loginRel].At != "dot.json" {
					t.Errorf("the box's record is %+v (%v), want the old place on it", record, err)
				}
				if _, err = b.local.KeepBox(t.Context(), b.ID(), nil, nil); err != nil {
					t.Fatalf("KeepBox: %v", err)
				}
				if inHome(b, "dot.json") || inHome(b, loginRel) {
					t.Error("the kept box holds a login")
				}
			})
		})
	}
}
