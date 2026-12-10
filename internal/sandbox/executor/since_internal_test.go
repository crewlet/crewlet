package executor

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

// CREWLET_SINCE READS A CLOCK STEPPED BACK AS NO TIME GONE BY: a reading
// behind the one it is asked from, which its six digits turn into nearly 10⁶,
// reads 0, so a wait it bounds runs on rather than ends at once; forward, it
// reads the seconds gone by up to [sinceMostSeconds], across its six digits'
// wrap too.
//
// Mutation: echo the six digits' difference without its bound, and the
// stepped-back cases go red.
func TestCrewletSinceReadsAClockSteppedBackAsNoTimeGoneBy(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		now, from string
		want      int
	}{
		"a second back":             {now: "499999", from: "500000", want: 0},
		"an hour back":              {now: "1700000000", from: "1700003600", want: 0},
		"back across the wrap":      {now: "1700999999", from: "1701000001", want: 0},
		"five seconds on":           {now: "500005", from: "500000", want: 5},
		"on across the wrap":        {now: "1701000003", from: "1700999998", want: 5},
		"at the most it reads":      {now: "586400", from: "500000", want: sinceMostSeconds},
		"a second past the most":    {now: "586401", from: "500000", want: 0},
		"a reading that is no time": {now: "", from: "500000", want: 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			script := sinceShell("echo "+c.now) + `crewlet_since ` + c.from
			out, errText, code := codexShell(t, t.TempDir(), script)
			if got := strings.TrimSpace(out); code != 0 || got != strconv.Itoa(c.want) {
				t.Errorf("crewlet_since %s at %q: %q (%d, %s), want %d", c.from, c.now, got, code, errText, c.want)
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
