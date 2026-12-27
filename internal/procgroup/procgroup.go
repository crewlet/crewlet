// Package procgroup ends a child process TREE: by one signal to its group, and
// by finding what left the group.
//
// Every long-running child this engine starts is launched through something
// that forks: an MCP server behind `uvx` or `npx`, a harness behind a Node
// or Bun runtime, a sandbox command behind a shell. Signalling the process
// Go started reaches the launcher and nothing beneath it, so the real worker
// survives its parent, keeps the inherited stderr descriptor open, and goes
// on holding whatever it held.
//
// Putting the child in its own process group makes the whole tree addressable
// as one negative pid. It lives here rather than beside any one caller because two copies of a platform-conditional
// signal helper is how one of them quietly stops matching the other.
//
// The rest is the question a caller has to answer before it signals a pid it
// did not just start: is that group still the one it recorded? Pids are
// reused, so a pid read back from disk may lead a stranger's group, and the
// answer ([Leader]) is the pid together with its leader's start time as the
// kernel reports it. It is here for the same reason as the signals: the start
// time is read differently on every platform, and a second reader is a second
// definition of "the same process".
//
// And how ONE process the caller did not start is signalled: a pid the job
// itself wrote down — a run's script records its own, so that its end can be
// asked of it — reaches its process only while that process is a living member
// of the group the caller recorded ([Leader.SignalMember]), because the job
// could have written any pid of its user's there. On Linux the pid is held as a
// pidfd BEFORE it is checked, so a pid reissued in between reaches nobody.
//
// # What left the group
//
// A process that starts a session of its own is in no group its starter can
// signal, so a tree somebody else controls is LISTED instead: what descends from
// a process that its orphans are handed to ([Under], for internal/jobsupervisor),
// or what was started with a variable ([WithEnv], for what no living ancestor
// ties to it). Each listed process is a [Running], its pid AND its start time,
// checked as it is signalled, since a listing is old the moment it is read.
//
// A LISTING SETTLES. No platform copies its process table at one instant:
// Linux reads /proc entry by entry, and macOS's kern.proc takes the pids under
// a lock and fills each record after it. A process can fork and exit between
// the two, leaving a child no reading names. So the table is read again, until
// a reading adds nothing: a process born after that had a parent it holds. What
// any reading named is kept, as /proc's scan keeps what it read: a reading that
// lacks a pid says nothing of it ([settle]). So one that ended meanwhile is
// listed, with what its group and descent tie to it, until its signal or its
// reading finds it gone.
//
// [End] ends what a listing names: SIGTERM, a grace, SIGKILL. SIGTERM goes to
// the first listing alone, as one to a group goes to its members of that moment:
// what starts after it is the ending's own work, and has the grace. It lists
// again until two listings in a row are empty, for a tree that forks while it is
// read: one listing can miss a child born behind it, and one signal reaches no
// child born after it. A process it signalled is left until it has EXITED,
// whatever the listing says: one being taken down loses its environment first.
//
// A CHAIN, each process of it starting the next and exiting, is new to every
// listing and gone by its signal, so the kill lists again at once while one
// finds somebody new, and asks a child subreaper's own children first
// ([Children]), where the process running is, before it reads the whole table.
// Measured on two cores with 2,500 idle processes and six busy loops: 42 of 45
// chains outlasted half a second of whole listings alone, 7 of 45 with it.
// Sent in time, one SIGKILL ends the chain: the kernel fails a fork of a
// process that has one pending. Measured on Linux 7.0: of 200 processes forking
// without a pause, none had a child born after its kill had returned. A stopped
// process takes it, and so does one whose main thread has exited; a zombie has
// nothing left to run; one of another user refuses it.
//
// [End] is over at its bound, whatever is left. [EndUntil] is for a caller the
// kernel tells when what it waits on is gone (a wait's ECHILD: for a child
// subreaper nothing descends from it, for any other process its own children
// are gone). Before then empty listings do not end it, and neither does its
// bound, while it finds something new to end.
//
// SOMETHING CAN BE THERE FOR GOOD, so it leaves too. What took a SIGKILL starts
// nothing more, and is left once nothing new was found for the bound. What
// refuses one may start others for as long as it lives, so once one has refused
// for the bound its own hold nobody: those below it in a listing, and those that
// refuse too. What it starts through another that exits at once has no parent
// that says so, and looks like a chain, which does hold it. So beside one that
// refuses a chain has twelve bounds, a minute for a job, and is then left.
//
// /proc CAN HIDE A CHILD: mounted with hidepid, it has no record of another
// user's process, or of one that forbids reading it. The kernel lists it as a
// child all the same, so it is named by its pid alone ([Hidden]), signalled and
// left as any other. macOS's table is this user's alone and there is no such
// list, so there another user's process is left with no name.
//
// An environment is empty while a process replaces its program, too, so
// [WithEnv] reads it again until the execve is over: on Linux while the
// process's record says one is under way, on macOS, which records none, until
// a reading names the program and holds every argument: a torn one says the
// process is there, and only a reading that fails is asked whether it lives.
// Both kernels read the environment from the process's memory, where bash,
// importing it, writes a NUL over each variable's '=' for a moment: a name and
// its value as two words in a row are the variable too, so [WithEnv] takes
// only a non-empty value holding no '=' ([envEntry]).
//
// # What a group spent
//
// And one figure about a group: the CPU its members have spent ([GroupCPU]),
// read from the same process records, because a group signalled as one dies
// without its leader reaping the rest, and the leader's own usage then counts
// none of them.
//
// # What a tree uses
//
// A [Tally] says what everything started for one thing uses, by the environment
// it was started with as [WithEnv] finds it, and so whatever became of its group,
// its session or its parent. CPU is counted since each process began, with what
// each has waited for, so a tree's grows for as long as what ends in it is waited
// for in it. Memory is what the kernel cannot have back by dropping a copy of a
// file, by each process's share of what several hold, so a tree's is what ending
// it would give back.
//
// # What runs here
//
// [All] is every process that the machine shows this one, for whoever asks what it
// is busy with: what each is called and who it is, what it holds, and what it has
// had apart from what its children had, so that a rate is between two readings
// ([AllSpent] is the first). ONE LISTING, which doesn't settle: whoever ends
// processes can miss none, and what somebody reads may miss one that began or
// ended meanwhile. NEVER A COMMAND LINE, since its arguments can hold a secret.
// [Hides] is what the machine doesn't show.
package procgroup

import (
	"fmt"
	"os/exec"
	"time"
)

// Set puts cmd's child in its own process group, so [Terminate] and [Kill]
// reach everything it forks.
//
// Call it before Start. On a platform without process groups it does nothing,
// and the signalling functions say so rather than reporting a success they
// did not achieve.
func Set(cmd *exec.Cmd) { set(cmd) }

// Detach puts cmd's child in its own SESSION, which is [Set] plus two more
// properties a long-lived detached job needs:
//
//   - No controlling terminal, so a Ctrl-C in the operator's shell does not
//     reach into a running job.
//   - Reparenting to init if the engine dies, which is what lets a detached
//     executor survive a restart and be collected by the next engine.
//
// A session leader also leads its own process group, so everything [Kill],
// [Terminate], [Stop] and [Continue] do for a Set child works here too.
func Detach(cmd *exec.Cmd) { detach(cmd) }

// Stop suspends every process in the group led by pid (SIGSTOP).
//
// Uncatchable by design: it is the pause a sandbox takes while it waits for a
// human to answer a harness's question, and a job that could decline to
// pause would go on spending the seat's budget.
func Stop(pid int) error { return signal(pid, sigStop) }

// Continue resumes a group suspended by [Stop] (SIGCONT).
func Continue(pid int) error { return signal(pid, sigCont) }

// Exists reports whether the group led by pid has anything in it, zombies
// included.
//
// It is the signal-0 probe, so it answers exactly what a signal to the group
// would reach: a group whose only members have exited and wait to be reaped is
// still there. That is the question a caller asks when it wants to know that a
// process was REAPED rather than merely that it exited. A caller asking whether
// a job is still running asks [Leader.Current], which counts only members that
// can run and also checks that the group is still the one recorded: pids are
// reused, and this answers only whether something is there.
func Exists(pid int) bool { return exists(pid) }

// Terminate sends SIGTERM to the group led by pid, giving the tree a chance
// to flush and exit cleanly.
//
// "Nothing in the group" is not an error: it is the outcome the caller wanted.
func Terminate(pid int) error { return signal(pid, sigTerm) }

// GroupCPU is the CPU the members of the process group led by pid have spent
// so far: every member's user and system time, and that of every child each
// has waited for.
//
// Read it BEFORE signalling a group whose cost is counted: a leader killed
// with its group never reaps the children dying beside it (pack-objects,
// index-pack), so wait4 at its reap is the leader alone.
//
// Read from /proc on Linux by a scan. A record that cannot be read is reported
// beside the sum of every one that could, so the figure is only ever short:
// keep it as a floor. Elsewhere [errors.ErrUnsupported]: XNU's CPU needs
// libproc, and the engine builds without cgo.
func GroupCPU(pid int) (time.Duration, error) {
	if !addressable(pid) {
		return 0, fmt.Errorf("procgroup: pid %d is not a process group this package addresses", pid)
	}
	return groupCPU(pid)
}

// Kill sends SIGKILL to the group led by pid.
//
// Callers must have evidence the group is not already reaped: signalling a
// group whose leader has been waited on is the one way to reach a recycled
// pid. A caller holding the process it started has that evidence already; one
// holding a pid it read back has it only from [Leader.Current].
func Kill(pid int) error { return signal(pid, sigKill) }

// addressable reports whether kill(2) reads -pid as ONE process group.
//
// Two values do not, and both are refused rather than signalled. Zero and
// below would address the caller's own group, which is every process in the
// engine's session. One is the sharper case: kill(-1, sig) is the BROADCAST
// form, delivered to every process the caller has permission to signal, so a
// SIGKILL "to the group led by pid 1" takes down the engine, every executor
// and, on a workstation, the operator's whole login. No child this package
// addresses can be pid 1: init holds it for the life of the pid namespace,
// the engine's own included when it runs as a container's first process.
func addressable(pid int) bool { return pid > 1 }
