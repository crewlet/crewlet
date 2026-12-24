package harness

import (
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"

	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// errPlanSpent is the cause a run's context is cancelled with when the harness's
// own log said its plan is spent ([spentLog]).
var errPlanSpent = errors.New("the harness's log says its plan is spent")

// spentLog is the log one run's harness writes for it alone, and what a line of it
// has to be to end the run ([harnessprofile.LimitLog]).
type spentLog struct {
	path    string
	refusal *regexp.Regexp
	markers []harnessprofile.LimitMarker
}

// spentLogIn is p's log for a run in dir with the arguments that name it, or nil
// where p reads none.
func spentLogIn(p harnessprofile.Profile, dir string) (*spentLog, []string) {
	if p.LimitLog == nil {
		return nil, nil
	}
	refusal, err := regexp.Compile(p.LimitLog.Refusal)
	if err != nil { // refused as the profile loads
		return nil, nil
	}
	l := &spentLog{path: filepath.Join(dir, limitLogName), refusal: refusal, markers: p.LimitMarkers}
	args := make([]string, 0, len(p.LimitLog.Args))
	for _, arg := range p.LimitLog.Args {
		args = append(args, strings.ReplaceAll(arg, "{log_file}", l.path))
	}
	return l, args
}

// says reports whether line is the harness's word that its plan is spent: a
// refusal of its own request that carries a limit marker.
func (l *spentLog) says(line string) bool {
	if !l.refusal.MatchString(line) {
		return false
	}
	for _, m := range l.markers {
		if strings.Contains(line, m.Sentinel) {
			return true
		}
	}
	return false
}

// follow reads the log as it is written and calls stop once, at the first line that
// says so, which line then holds. end stops the reading; a nil log follows nothing.
func (l *spentLog) follow(stop func()) (line *atomic.Pointer[string], end func()) {
	line = &atomic.Pointer[string]{}
	if l == nil {
		return line, func() {}
	}
	done := make(chan struct{})
	wait := tailRecord(l.path, nil, func(s string) {
		if l.says(s) && line.CompareAndSwap(nil, &s) {
			stop()
		}
	}, done)
	return line, func() {
		close(done)
		wait()
	}
}

// spentPlan is the spent plan of a run that line of its harness's log ended, dated
// as one said on stderr is; false for a run no line of a log ended. Asked before
// the exit status, which is then the engine's signal and not the harness's word.
func (p *Provider) spentPlan(line string) (markerHit, bool) {
	if line == "" {
		return markerHit{}, false
	}
	hit, ok := classifyMarkers(p.profile, harnessOutput{stderr: line, failed: true, at: p.now(), zone: p.zone})
	hit.Source = sourceLog
	return hit, ok && hit.Kind == llm.KindRateLimit
}
