package engineparent

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"syscall"
	"testing"
)

// A PARENT READS WHAT IT KNOWS OF AN ENGINE OF ANOTHER RELEASE and passes over the
// rest: a restart runs whatever is installed by then, below the parent that was there
// before it.
//
// Mutation: stop at the first line it doesn't know or at one too long, or read the rest
// of a long one as a line of its own.
func TestAParentPassesOverWhatItDoesNotKnow(t *testing.T) {
	t.Parallel()
	long := `{"said":"` + strings.Repeat("x", 3*reportMost) + `"}`
	again := report{Again: true}
	for name, c := range map[string]struct {
		said string
		want report
	}{
		"nothing":                     {"", report{}},
		"a line of a later engine's":  {`{"later":{"of":"it"}}` + "\n", report{}},
		"no report at all":            {"panic: this\n", report{}},
		"a restart after them":        {`{"later":1}` + "\npanic\n" + `{"again":true}` + "\n", again},
		"a restart with more to it":   {`{"again":true,"later":"x"}` + "\n", again},
		"a restart after a long line": {long + "\n" + `{"again":true}` + "\n", again},
		"a restart before a long one": {`{"again":true}` + "\n" + long, again},
		"a long line ending as one":   {strings.Repeat("x", reportMost) + `{"again":true}` + "\n", report{}},
		"a restart started otherwise": {`{"again":true,"args":["-a","b"]}` + "\n", report{Again: true, Args: []string{"-a", "b"}}},
	} {
		if got := hear(strings.NewReader(c.said)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: the engine asked for %+v, want %+v", name, got, c.want)
		}
	}
}

// A STOP THAT CAME WHILE NO ENGINE RAN IS HEARD before the next would be started, and
// being asked for goroutines then is no stop.
//
// Mutation: look only at what came while an engine ran, or take any signal for a stop.
func TestAStopBetweenTwoEnginesIsHeard(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		asked []os.Signal
		want  bool
	}{
		"nothing":                  {nil, false},
		"a stop":                   {[]os.Signal{syscall.SIGTERM}, true},
		"goroutines":               {[]os.Signal{syscall.SIGQUIT}, false},
		"goroutines, and then one": {[]os.Signal{syscall.SIGQUIT, syscall.SIGINT}, true},
	} {
		n := &node{asked: make(chan os.Signal, 4)}
		for _, s := range c.asked {
			n.asked <- s
		}
		if got := n.toStop(); got != c.want {
			t.Errorf("%s: to stop = %t, want %t", name, got, c.want)
		}
	}
}

// AN ENGINE THAT DUMPED CORE ENDS THE NODE BY A STATUS: the same signal raised here
// would dump this process beside it, and the one somebody opens may be the wrong one.
//
// Mutation: end by whatever signal the engine did.
func TestAnEngineThatDumpedCoreEndsTheNodeByAStatus(t *testing.T) {
	t.Parallel()
	ended, ok := errors.AsType[*Ended](endAs(syscall.WaitStatus(syscall.SIGABRT)))
	if !ok || ended.Status != 128+int(syscall.SIGABRT) {
		t.Errorf("ended %+v, want status %d", ended, 128+int(syscall.SIGABRT))
	}
}

// AN ENGINE THAT CAN'T BE STARTED IS AN ERROR THAT NAMES THE PROGRAM, and no node
// that waits for one.
//
// Mutation: go on waiting for an engine that never was.
func TestAProgramThatIsNotThereIsNamed(t *testing.T) {
	t.Parallel()
	n := &node{program: "/no/such/crewlet", args: []string{Command}, asked: make(chan os.Signal, 4)}
	if _, _, err := n.once(); err == nil || !strings.Contains(err.Error(), n.program) {
		t.Errorf("starting it answered %v, want an error naming %s", err, n.program)
	}
}
