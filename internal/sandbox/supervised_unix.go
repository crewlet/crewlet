//go:build linux || darwin

package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/crewlet/crewlet/internal/jobsupervisor"
	"github.com/crewlet/crewlet/internal/procgroup"
)

// supervised is argv started under box l's supervisor (go doc
// ./internal/jobsupervisor), which takes argv's place as the job's recorded
// process. It stays at the engine's OOM priority, argv raising its own
// ([oomFirst]): the kernel takes the job before what ends the job.
func supervised(l boxLayout, argv []string) []string {
	return jobsupervisor.Argv(SelfExe(), JobStopGrace, l.leftFile(), argv)
}

// supervisorStartWait is how long a supervisor has to say its job runs. One
// starts in about 40 ms; a start given up on is a run that fails, so this is for
// a host with hundreds of times less to spare, or a binary that never answers.
const supervisorStartWait = 30 * time.Second

// listen has proc, started as [supervised] says, report how its job starts.
func listen(proc *exec.Cmd) (*jobsupervisor.Report, error) { return jobsupervisor.Listen(proc) }

// detachedGap says what a kernel's refusal of a supervisor means for a run.
const detachedGap = "a process a run detaches is ended only when its box is kept or released: "

// supervisionGap is what a direct cell on this host cannot do for its jobs, ""
// for a host where it can do it all ([ProbeDirect]); an error is a host where no
// job starts.
func supervisionGap() (string, error) {
	gap, err := jobsupervisor.Probe(SelfExe(), supervisorStartWait)
	if gap != "" {
		gap = detachedGap + gap
	}
	return gap, err
}

// unsupervised is said once: what the kernel refuses one supervisor of this
// engine it refuses them all, for as long as the engine runs.
var unsupervised sync.Once

// logUnsupervised says that box id's job runs with gap, what its supervisor
// cannot do for it.
func logUnsupervised(id, gap string) {
	if gap == "" {
		return
	}
	unsupervised.Do(func() {
		localLog.Warn("local_sandbox_job_unsupervised", "sandbox_id", id, "detail", detachedGap+gap+
			"; so it is for every direct job of this engine, and it is said once")
	})
}

// supervisorSlack is what a supervisor is given past the grace it gives its
// job, to send SIGKILL and see the last of it gone: the kernel takes most
// processes within milliseconds. Past it the engine kills them itself and
// waits as long again for what is below the supervisor, then for the
// supervisor, the whole held to [JobKillWait].
const supervisorSlack = 2 * time.Second

// endSupervised ends the box's job through its supervisor: asked by SIGTERM, it
// gives every process below it [JobStopGrace], kills what is left, and exits.
// One that did not within [supervisorSlack] more is killed from here, what is
// below it first, and what that missed after ([endFreed]). False where no
// supervisor is running.
//
// ITS EXIT IS NOT THE JOB'S END: one that died, or misjudged what was left,
// exits beside a job still running. The engine reads the job's group itself,
// and ends what is left of it from here, in what is left of the grace.
func endSupervised(ctx context.Context, l boxLayout) bool {
	return endSupervisedBy(ctx, l, killBelow)
}

// endSupervisedBy is [endSupervised] with how it kills what is below the
// supervisor handed in.
func endSupervisedBy(ctx context.Context, l boxLayout,
	kill func(context.Context, boxLayout, time.Duration)) bool {

	supervisor, running := jobSupervisor(l)
	if !running {
		return false
	}
	asked := time.Now()
	// THE ONE PROCESS, NEVER ITS GROUP: the supervisor gives the job its
	// grace, and a signal to the group would reach the job beside it. Asked
	// before it is continued, so a paused one runs only to end its job.
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGCONT} {
		if err := supervisor.Signal(sig); err != nil && !errors.Is(err, procgroup.ErrEnded) {
			logSignal(sig.String(), supervisor.PID, err)
		}
	}
	waited, cancel := context.WithTimeout(ctx, JobStopGrace+supervisorSlack)
	defer cancel()
	if awaitEnded(waited, supervisor) {
		endWhatItLeft(ctx, l, asked)
		return true
	}
	beside, err := besideJob(l, supervisor)
	kill(ctx, l, supervisorSlack)
	signalLogged(l, "kill", procgroup.Kill)
	const left = JobKillWait - JobStopGrace - 2*supervisorSlack
	rest, cancelRest := context.WithTimeout(ctx, left)
	defer cancelRest()
	if err != nil {
		logUnended(l.id, fmt.Errorf("telling the job's processes from the box's others: %w", err))
	} else {
		endFreed(rest, l, beside, left)
	}
	awaitJobExit(rest, l)
	return true
}

// besideJob is every process of the box that is not of the job supervisor
// holds: marked as the box's ([BoxMarkVar]) and not below it, such as the
// server a setup step left for the run.
func besideJob(l boxLayout, supervisor procgroup.Running) (map[procgroup.Running]bool, error) {
	marked, err := markedIn(l)
	if err != nil {
		return nil, err
	}
	below, err := procgroup.Under(supervisor)
	if err != nil {
		return nil, err
	}
	beside := map[procgroup.Running]bool{}
	for _, p := range marked {
		if p != supervisor && !slices.Contains(below, p) {
			beside[p] = true
		}
	}
	return beside, nil
}

// endFreed ends what was still below a supervisor killed from here. A chain
// whose every process starts the next and exits can slip past each listing, and
// with its supervisor gone it is nobody's child: found by the box's mark, now
// rather than at the box's keep or release, which would leave it running beside
// the box's next job. beside, and what that starts, is left ([besideJob]).
func endFreed(ctx context.Context, l boxLayout, beside map[procgroup.Running]bool, wait time.Duration) {
	logUnended(l.id, procgroup.End(ctx, func() ([]procgroup.Running, error) {
		marked, err := markedIn(l)
		if err != nil {
			return nil, err
		}
		// AFTER the marked are listed, so one that something beside the job
		// started before that is known as its own.
		for p := range maps.Clone(beside) {
			started, err := procgroup.Under(p)
			if err != nil {
				return nil, err
			}
			for _, child := range started {
				beside[child] = true
			}
		}
		return slices.DeleteFunc(marked, func(p procgroup.Running) bool { return beside[p] }), nil
	}, 0, wait))
}

// markedIn is every process running that was started in the box ([BoxMarkVar]).
func markedIn(l boxLayout) ([]procgroup.Running, error) {
	return procgroup.WithEnv(BoxMarkVar + "=" + l.id)
}

// jobSupervisor is the box's recorded job process while it is running.
func jobSupervisor(l boxLayout) (procgroup.Running, bool) {
	leader, found, err := readJobRecord(l)
	if err != nil || !found {
		// An unreadable record is said by the group's own signal, which is
		// withheld for it ([signalJob]).
		return procgroup.Running{}, false
	}
	supervisor := procgroup.Running(leader)
	running, err := supervisor.Alive()
	return supervisor, err == nil && running
}

// endWhatItLeft ends the job's group where the supervisor asked at asked has
// ended and the group has not, in what is left of the job's grace ([endGroup]).
//
// NO STRANGER'S GROUP: with its leader gone, the group's id is read and every
// signal sent as an unsupervised job's are ([signalJob]), current only while a
// living member still carries the id, which no kernel hands out meanwhile, and
// read again before each signal ([procgroup.Leader.Current] names the residual).
func endWhatItLeft(ctx context.Context, l boxLayout, asked time.Time) {
	if _, left, err := jobGroup(l); err != nil || left {
		endGroup(ctx, l, asked)
	}
}

// awaitEnded waits for p to end, at most until ctx does: whether it has.
func awaitEnded(ctx context.Context, p procgroup.Running) bool {
	tick := time.NewTicker(exitPollInterval)
	defer tick.Stop()
	for {
		if running, err := p.Alive(); err == nil && !running {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-tick.C:
		}
	}
}

// killBelow kills every process below the box's supervisor, which is left:
// SIGKILL alone, nothing of the job continued, and up to wait for them to go.
func killBelow(ctx context.Context, l boxLayout, wait time.Duration) {
	if supervisor, running := jobSupervisor(l); running {
		endBelow(ctx, l.id, supervisor, wait)
	}
}

// killBelowPID is [killBelow] for a supervisor its caller holds unreaped, so
// that pid is still its own as it is named.
func killBelowPID(ctx context.Context, id string, pid int, wait time.Duration) {
	supervisor, err := procgroup.Identify(pid)
	if err != nil {
		logUnended(id, err)
		return
	}
	endBelow(ctx, id, procgroup.Running(supervisor), wait)
}

// endBelow kills what is below supervisor, listed under its identity: one that
// exits on the way lists nothing more, though its pid is reissued.
func endBelow(ctx context.Context, id string, supervisor procgroup.Running, wait time.Duration) {
	logUnended(id, procgroup.End(ctx, func() ([]procgroup.Running, error) { return procgroup.Under(supervisor) }, 0, wait))
}

// signalBelow sends sig to every process below the box's supervisor that left
// its group, which a signal to the group does not reach. Listed until a listing
// names nobody new, since a running process forks.
func signalBelow(l boxLayout, what string, sig syscall.Signal) {
	supervisor, running := jobSupervisor(l)
	if !running {
		return
	}
	told := map[procgroup.Running]bool{}
	for fresh := true; fresh; {
		below, err := procgroup.Under(supervisor)
		if err != nil {
			logUnended(l.id, err)
			return
		}
		fresh = false
		for _, p := range below {
			if told[p] {
				continue
			}
			fresh, told[p] = true, true
			if err := p.Signal(sig); err != nil && !errors.Is(err, procgroup.ErrEnded) {
				logSignal(what, p.PID, err)
			}
		}
	}
}

// endMarked ends every process still running that was started in the box
// ([BoxMarkVar]), given grace between SIGTERM and SIGKILL, or no SIGTERM at
// zero: what a setup step left behind, and what a job did that killed its own
// supervisor. Called where the box's work is over, at its keep and its release:
// a setup step may start a server on purpose, for the run that follows.
func endMarked(ctx context.Context, l boxLayout, grace time.Duration) {
	logUnended(l.id, procgroup.End(ctx, func() ([]procgroup.Running, error) { return markedIn(l) },
		grace, JobStopGrace))
}

// logLeft says what the supervisor of the box's job exited beside, which it
// wrote to [boxLayout.leftFile], and removes that. NAMED, NEVER ACTED ON: a
// direct job can write there too, so nothing is signalled by it, and its words
// are printed as [procgroup.NameLeft] prints a stranger's.
func logLeft(l boxLayout) {
	raw, err := readRecord(l, leftRecord)
	if absent(err) {
		return
	}
	var left []procgroup.Left
	if err == nil {
		err = json.Unmarshal(raw, &left)
	}
	switch {
	case err != nil:
		err = fmt.Errorf("what the job's supervisor left running could not be read: %w", err)
	case len(left) == 0:
		err = errors.New("the job's supervisor left a process that no listing named")
	default:
		err = fmt.Errorf("the job's supervisor left %d processes it could not end (%s)", len(left), procgroup.NameLeft(left))
	}
	logUnended(l.id, errors.Join(err, removeRecord(l, leftRecord)))
}

// logUnended says that a box's processes could not all be ended, nil nothing.
func logUnended(id string, err error) {
	if err == nil {
		return
	}
	localLog.Warn("local_sandbox_processes_left", "sandbox_id", id, "error", err.Error(),
		"detail", "processes started in this box may still be running on the engine host")
}
