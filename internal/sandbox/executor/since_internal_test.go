package executor

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

// CREWLET_SINCE READS A STEP OF THE CLOCK AS NO TIME GONE BY: a reading behind
// the one it is asked from, which its six digits turn into nearly 10⁶, or
// past it by more than [sinceMostSeconds], reads 0 and restarts the wait from
// the reading now, so a wait it bounds neither ends at once nor runs on
// unbounded; within it, it reads the seconds gone by, across its six digits'
// wrap too, and leaves the wait's start alone.
//
// Mutation: echo the six digits' difference without its bound, and the
// stepped cases go red.
func TestCrewletSinceReadsAStepOfTheClockAsNoTimeGoneBy(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		now, from string
		want      int
		restarted bool
	}{
		"a second back":             {now: "499999", from: "500000", want: 0, restarted: true},
		"an hour back":              {now: "1700000000", from: "1700003600", want: 0, restarted: true},
		"back across the wrap":      {now: "1700999999", from: "1701000001", want: 0, restarted: true},
		"five seconds on":           {now: "500005", from: "500000", want: 5},
		"on across the wrap":        {now: "1701000003", from: "1700999998", want: 5},
		"at the most it reads":      {now: "586400", from: "500000", want: sinceMostSeconds},
		"a second past the most":    {now: "586401", from: "500000", want: 0, restarted: true},
		"a reading that is no time": {now: "", from: "500000", want: 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			script := sinceShell("echo "+c.now) + `f=` + c.from + `; crewlet_since f; echo "$ce $f"`
			out, errText, code := codexShell(t, t.TempDir(), script)
			start := c.from
			if c.restarted {
				start = c.now
			}
			if got, want := strings.TrimSpace(out), strconv.Itoa(c.want)+" "+start; code != 0 || got != want {
				t.Errorf("crewlet_since from %s at %q: %q (%d, %s), want %q (seconds, the wait's start)", c.from,
					c.now, got, code, errText, want)
			}
		})
	}
}

// A CLOCKED WAIT A STEP OF THE CLOCK PASSED STARTS AGAIN, AND ENDS: a 60 s
// wait from 500000 whose clock stepped two days on, or a second back, reads
// no time then and ends 60 s after the step; one only a second back has not.
//
// Mutation: read a step as 0 without restarting the wait, and the wait the
// clock stepped two days past never ends.
func TestAClockedWaitAStepOfTheClockPassedStartsAgainAndEnds(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		readings, want string
	}{
		"two days on, then 61 s":   {"672800 672861", "0 61 ended"},
		"a second back, then 60 s": {"499999 500059", "0 60 ended"},
		"a second back, then 1 s":  {"499999 500000", "0 1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			script := sinceShell("cat now") + `echo 500000 > now; f=$(cat now); seen=
for n in ` + c.readings + `; do echo "$n" > now; crewlet_since f; seen="$seen $ce"; done
[ "$ce" -ge 60 ] && seen="$seen ended"; echo $seen`
			out, errText, code := codexShell(t, t.TempDir(), script)
			if got := strings.TrimSpace(out); code != 0 || got != c.want {
				t.Errorf("a 60 s wait from 500000 read at %s: %q (%d, %s), want %q", c.readings, got, code, errText,
					c.want)
			}
		})
	}
}

// EVERY WAIT A BOX SCRIPT CLOCKS IS UNDER THE MOST CREWLET_SINCE READS: past
// [sinceMostSeconds] it reads 0, so a wait as long would never end.
//
// Mutation: lower sinceMostSeconds under a minute, and a case goes red.
func TestEveryWaitABoxScriptClocksIsUnderTheMostCrewletSinceReads(t *testing.T) {
	t.Parallel()
	oc, cx := openCodeRunTimes(), codexRunTimes()
	for name, d := range map[string]time.Duration{
		"OpenCode's listen": oc.listen, "OpenCode's MCP": oc.mcp, "OpenCode's login sync": oc.sync,
		"OpenCode's stop": oc.stop, "OpenCode's call": oc.call, "OpenCode's session call": oc.sessionCall,
		"Codex's listen": cx.listen, "Codex's stop": cx.stop,
	} {
		if d >= sinceMostSeconds*time.Second {
			t.Errorf("%s waits %v, not under the %d s crewlet_since reads at most", name, d, sinceMostSeconds)
		}
	}
}
