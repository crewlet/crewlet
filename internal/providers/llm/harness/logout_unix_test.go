//go:build unix

package harness

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A LOGOUT WITH NO MARKERS HANDS THE OPERATOR'S STDERR ITSELF TO THE VENDOR.
// Watching it puts a pipe there instead, and a helper the logout left holding
// that pipe holds the logout to WaitDelay and fails it, though the vendor
// finished: so only a profile naming logout_failure_markers pays that, and
// Grok, the one that does, leaves nothing behind (its record).
//
// Mutation: watch every logout's stderr, and the logout with no markers fails.
func TestOnlyALogoutWithMarkersReadsItsStderrThroughAPipe(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		markers []string
		fails   bool
	}{
		"no markers: the operator's stderr, which nothing holds the logout on": {},
		"markers: a pipe, which a helper holding it fails the logout on": {
			markers: []string{"could not be confirmed"}, fails: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := loginProvider(t)
			home := t.TempDir()
			writeHostLogin(t, home, `{"token":"x"}`)
			if _, err := p.AdoptHostLogin(t.Context(), ownTime, home); err != nil {
				t.Fatalf("AdoptHostLogin: %v", err)
			}
			pidFile := filepath.Join(t.TempDir(), "holder.pid")
			p.profile.LogoutArgs = []string{"-test.run=TestFakeHarness"}
			p.profile.LogoutFailureMarkers = tc.markers
			// The holder leaves the harness's group: a logout runs in the suite's
			// own group (runInCredentialHome), which reaping the holder's would kill.
			p.env = fakeChildEnv(map[string]string{"FAKE_HOLD_STREAM": "stderr",
				"FAKE_HOLD_ESCAPE": "1", "FAKE_PIDFILE": pidFile})
			p.termGrace = witnessGrace
			holderOf(t, pidFile)
			stderr, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = stderr.Close() })

			err = p.Logout(t.Context(), &bytes.Buffer{}, stderr)
			switch {
			case !tc.fails && err != nil:
				t.Errorf("a logout that finished, its stderr left held, failed: %v", err)
			case tc.fails && (err == nil || !strings.Contains(err.Error(), "did not finish")):
				t.Errorf("Logout = %v, want the held pipe to read as a logout that did not finish", err)
			}
			if hasLogin(t, p.Workspace()) {
				t.Error("the login outlived the logout")
			}
		})
	}
}
