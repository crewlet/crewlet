package harness

import (
	"context"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/redact"
)

// executorRelease holds the harness a direct box runs, this host's own, to its
// runner's floor and probe (harnessprofile.Executor's Floor and ProbeArgs),
// version being what this host's harness printed. A container box runs its
// image's harness, which the run's own script holds to the floor at each
// run, so there it is a line and never a problem. Nothing for an entry no
// executor chain holds, a harness with no runner, or a runner stating neither.
func (p *Provider) executorRelease(ctx context.Context, opts DiagnoseOptions, version string) (line, problem string) {
	runner, ok := harnessprofile.ExecutorOf(p.harness)
	if !ok || (runner.Floor == "" && len(runner.ProbeArgs) == 0) || len(opts.ExecutorSeats) == 0 ||
		!slices.Contains(opts.ExecutorHarnesses, p.harness) {
		return "", ""
	}
	if opts.Cell != directCell {
		return fmt.Sprintf("release: a box's own %s is held to %s at each run", p.profile.Binary,
			orNone(runner.Floor)), ""
	}
	if version == "" {
		// The version check already says why none was read.
		return "", ""
	}
	if runner.Floor != "" && harnessprofile.Release(version) == "" {
		return "release: " + version, fmt.Sprintf("this host's %s printed %q, which names no release its "+
			"executor runner reads (a bare MAJOR.MINOR.PATCH, never a pre-release), so every run would be "+
			"refused: a direct box runs this host's own, so install a release at or past %s before a seat "+
			"launches on providers.llm.%s", p.profile.Binary, version, runner.Floor, p.key)
	}
	if runner.Floor != "" && !harnessprofile.ReleaseAtLeast(version, runner.Floor) {
		return "release: " + version, fmt.Sprintf("this host's %s is %s, and its executor runner drives %s "+
			"or later: a direct box runs this host's own, so upgrade it before a seat launches on "+
			"providers.llm.%s", p.profile.Binary, version, runner.Floor, p.key)
	}
	if len(runner.ProbeArgs) > 0 {
		limit := p.startLimit(probeTimeout)
		res, err := p.probe(ctx, runner.ProbeArgs, limit)
		said := string(p.profile.Binary) + " " + strings.Join(runner.ProbeArgs, " ")
		if err != nil {
			return "release: " + version, fmt.Sprintf("`%s` could not be started: %v", said, err)
		}
		switch failed := probeFailed(res, limit); {
		case failed != "" && runner.ProbeCause != "":
			return "release: " + version, "`" + said + "` " + failed + probeMeans(res, p.binaryPath(), p.key, runner.ProbeCause)
		case failed != "":
			return "release: " + version, fmt.Sprintf("`%s` %s: this host's %s lacks what its "+
				"executor runner starts, so a direct box's runs on providers.llm.%s would fail; install a "+
				"release at or past %s", said, failed, p.profile.Binary, p.key, orNone(runner.Floor))
		}
	}
	if runner.Floor != "" && !harnessprofile.ReleaseAtLeast(runner.Floor, version) {
		return fmt.Sprintf("release: %s, newer than the runner's %s: it runs", version, runner.Floor), ""
	}
	return fmt.Sprintf("release: %s, the runner's %s", version, orNone(runner.Floor)), ""
}

// probeMeans is what follows how a probe failed ([probeFailed]) where its
// profile states the likely cause. THE PROGRAM BY ITS PATH: the doctor's PATH is its
// shell's, a run's the engine's or a configured one, so the two may find different
// ones. ONE OUT OF ITS TIME REFUSED NOTHING, as the right program on a slow host may
// be, so of it only the likely cause is said.
func probeMeans(res *rawResult, path, key, cause string) string {
	so := "would be refused"
	if res.timedOut {
		so = "may be refused, which this could not tell"
	}
	return fmt.Sprintf(" (asked of %s, the one this command finds; it said: %s), so a direct box's runs on "+
		"providers.llm.%s %s: %s", path, lastLines(res.stderr, probeSaidLines), key, so, cause)
}

// probeFailed is how a probe given limit failed, or "" for one that ended well.
// ONE THAT RAN OUT OF ITS TIME FAILED TOO, and is said so: a virtual environment's
// own hermes took up to 8.9 s to refuse, its launcher 0.32 s at most to answer in
// a home it had prepared (measured).
func probeFailed(res *rawResult, limit time.Duration) string {
	switch {
	case res.timedOut:
		return fmt.Sprintf("did not finish within %s", limit)
	case res.unfinished() != "":
		return "did not finish: " + res.unfinished()
	case res.exitCode != 0:
		return fmt.Sprintf("exited %d", res.exitCode)
	}
	return ""
}

// probeSaidLines is how many of a failed probe's last lines its problem quotes:
// Hermes's whole refusal of a command it does not know, or a traceback's error.
const probeSaidLines = 3

// lastLines is text's last n lines that are not blank, as one, scrubbed of
// anything shaped like a credential.
func lastLines(text string, n int) string {
	var lines []string
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return "nothing"
	}
	return redact.Secrets(strings.Join(lines[max(0, len(lines)-n):], " "))
}

// binaryPath is the program this process finds for the harness, its name where
// none is found.
func (p *Provider) binaryPath() string {
	if path, err := exec.LookPath(string(p.profile.Binary)); err == nil {
		return path
	}
	return string(p.profile.Binary)
}

// startLimit is how long a start that has limit in a home the harness knows may
// take in one it may never have started in ([harnessprofile.Profile.PrepareArgs]).
// Cut short there it would never end: each start would begin the home again.
func (p *Provider) startLimit(limit time.Duration) time.Duration {
	if len(p.profile.PrepareArgs) == 0 {
		return limit
	}
	return limit + harnessprofile.PrepareWait
}

// probe runs the harness with args in the probe's own home ([Provider.probeEnv]),
// to its end or limit.
//
// THROUGH run, like every other child here: cmd.Output waits for the output
// pipes to reach EOF, and a harness's forked helper inherits them, so a helper
// holding a pipe open kept Wait blocked past the limit.
func (p *Provider) probe(ctx context.Context, args []string, limit time.Duration) (*rawResult, error) {
	// MADE WHEN IT IS MISSING: the doctor may be the first command to run
	// the harness from this state_dir at all.
	captures, err := p.ws.capturesDir()
	if err != nil {
		return nil, err
	}
	return run(ctx, invocation{
		binary: p.profile.Binary, args: args,
		// THE SAME ALLOWLISTED ENVIRONMENT A REAL CALL GETS. Omitting it
		// does not run the probe with no environment — it runs it with
		// the ENGINE's, see [Provider.probeEnv].
		env: p.probeEnv(), timeout: limit,
		grace: p.termGrace, outDir: captures, setting: p.stateSetting(), hooks: p.hooks, janitor: &p.janitor,
	})
}
