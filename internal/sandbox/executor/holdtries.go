package executor

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// holdAsker is a harness whose run's script asks the engine what to do with the
// work its main agent leaves running ([sandbox.HoldAsker]). OPTIONAL: the run of
// one without it is ended by the runner's own rule.
type holdAsker interface{ asksHold() }

// HoldURL is the file holding the job's hold route, read by what asks at it and
// put on no command line: it names the run's token.
func (p Paths) HoldURL() string { return p.WorkDir() + "/hold-url" }

// HoldURLFresh is [Paths.HoldURL] under the job's other bridge token
// ([sandbox.RunRequest.FreshWiring]).
func (p Paths) HoldURLFresh() string { return p.WorkDir() + "/hold-url-fresh" }

// holdEnv is the variable the note helper reads the hold route from, set in its
// environment alone, as [codexNotesEnv]: the route names the run's token.
const holdEnv = "CREWLET_HOLD_URL"

// HoldTries is the box's record of its reports to the hold route: one line,
// written whole beside it and moved over it after each try, whatever that was
// answered, and as a note reaches the agent — `LAST AWAY ANSWERED RESTED GIVEN`,
// the last try's [holdClock] reading, that of the last try the engine turned
// away (`-` for none), the HTTP status the last was answered (0 for no answer),
// the reading of the last made with the main agent at rest, a turn's beat never
// (`-` for none), and the newest note put in front of the agent (0 for none).
// No file is no try.
func (p Paths) HoldTries() string { return p.WorkDir() + "/hold-tries" }

// holdFiles is what a job's hold leaves in its box, cleared before the next: an
// earlier job's tries would be read as this one's.
func (p Paths) holdFiles() []string {
	return []string{p.HoldURL(), p.HoldURLFresh(), p.HoldTries(), p.HoldTries() + ".next", p.HoldSaid(), p.HoldSaid() + holdTurnsSuffix,
		p.HoldBeat(), p.HoldEnded(), p.HoldAsking(), p.AgyTranscriptStart()}
}

// holdTurnsSuffix names what a Stop hook keeps of its run's turns, beside
// [Paths.HoldSaid] (internal/notehelper's hookTurnsFile): an earlier job's would
// date this one's work.
const holdTurnsSuffix = ".turns"

// holdEndedTemps is what a Stop hook killed while it marked the run's end
// leaves beside the mark (internal/notehelper's markEnded), cleared before the
// next job as [Paths.holdFiles] are; relative to the work directory, which the
// clear quotes.
const holdEndedTemps = ".hold-ended-*"

// holdClock prints the seconds [Paths.HoldTries] is timed by: since the box's
// start, which no step of its clock moves, or its clock where it keeps no such
// count (macOS). What writes the record reads the same, by the same rule.
const holdClock = `{ cut -d ' ' -f 1 /proc/uptime 2> /dev/null || date +%s; }`

// AsksHold is [sandbox.HoldAsker]: whether the harness's script asks.
func (r *Runner) AsksHold() bool {
	_, ok := r.harness.(holdAsker)
	return ok
}

// HoldTries is [sandbox.HoldAsker], read off [Paths.HoldTries]. THE RECORD FIRST,
// THEN THE CLOCK, so a try made between the two is not read as one to come.
func (r *Runner) HoldTries(ctx context.Context, box sandbox.Sandbox, _ sandbox.RunHandle) (sandbox.HoldTries, error) {
	box = homeFiles(box)
	file := shellword.Quote(PathsFor(box).HoldTries())
	res, err := box.Exec(ctx, fmt.Sprintf(`if [ -e %[1]s ]; then cat %[1]s || exit 1; fi; echo; %[2]s`, file, holdClock),
		sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return sandbox.HoldTries{}, fmt.Errorf("executor: reading when the box last reported: %w", err)
	}
	return parseHoldTries(res.Stdout)
}

// parseHoldTries reads the record's line and then the clock's.
func parseHoldTries(out string) (sandbox.HoldTries, error) {
	record, clock, _ := strings.Cut(out, "\n")
	clock = strings.TrimSpace(clock)
	now, err := holdSeconds(clock)
	if err != nil {
		return sandbox.HoldTries{}, fmt.Errorf("executor: the box's clock reads %q: %w", clock, err)
	}
	fields := strings.Fields(record)
	if len(fields) == 0 {
		return sandbox.HoldTries{}, nil
	}
	if len(fields) != 5 {
		return sandbox.HoldTries{}, fmt.Errorf("executor: the box's record of its reports is %q, not five fields", record)
	}
	ago := func(field string) (*time.Duration, error) {
		at, ferr := holdSeconds(field)
		if ferr != nil {
			return nil, fmt.Errorf("executor: the box's record of its reports is %q: %w", record, ferr)
		}
		return new(time.Duration((now - at) * float64(time.Second))), nil
	}
	var tries sandbox.HoldTries
	if tries.Last, err = ago(fields[0]); err != nil {
		return sandbox.HoldTries{}, err
	}
	if fields[1] != "-" {
		if tries.TurnedAway, err = ago(fields[1]); err != nil {
			return sandbox.HoldTries{}, err
		}
	}
	if tries.Answered, err = strconv.Atoi(fields[2]); err != nil {
		return sandbox.HoldTries{}, fmt.Errorf("executor: the box's record of its reports is %q: %w", record, err)
	}
	if fields[3] != "-" {
		if tries.Rested, err = ago(fields[3]); err != nil {
			return sandbox.HoldTries{}, err
		}
	}
	if tries.Given, err = strconv.Atoi(fields[4]); err != nil || tries.Given < 0 {
		return sandbox.HoldTries{}, fmt.Errorf("executor: the box's record of its reports is %q: no note's number",
			record)
	}
	return tries, nil
}

// holdSeconds is a [holdClock] reading. Bounded, so no difference of two is past
// what a duration holds: the box writes both.
func holdSeconds(s string) (float64, error) {
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, err
	}
	if math.IsNaN(v) || v < 0 || v > math.MaxUint32 {
		return 0, fmt.Errorf("%v is no count of seconds", v)
	}
	return v, nil
}
