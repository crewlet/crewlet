package sandbox

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// A job in a `container` or `kubernetes` box is ended by a SWEEP of the box's
// processes, in one exec. A process can leave its job's process group and
// clear its environment, but it can change neither when the kernel started it
// nor whose child it is, so the sweep takes every process that
//
//   - started no earlier than the job's start ([jobGap]), and
//   - has a line of parents that reaches the box's pid 1, which takes in what
//     the job orphaned, through nothing but such processes.
//
// A line that leaves the box first is an exec of the engine's (its first
// process has no parent here), and one through a process older than the job is
// a setup command's: neither is the job's, nor is anything below it.

// ErrJobUnidentified is a kill ([Sandbox.KillJob]) that signalled nothing,
// because its box can tell no process as the job's: its start recorded nothing
// of it and its first process is gone, or the box shares its processes with
// something else and the job led no process group of its own. What is left of
// such a job runs until its box is reclaimed.
var ErrJobUnidentified = errors.New("sandbox: the box can tell none of its processes as the job's, " +
	"so nothing of it was signalled")

// The words the sweep answers in.
const (
	sweepUnidentified = "crewlet-sweep-unidentified"
	sweepLeft         = "crewlet-sweep-left"
)

// startLine opens [startReport]'s line.
const startLine = "crewlet-job"

// procWords sets `set -- $s` up with the kernel's words on pid $1 past its
// name: its state, its parent, its process group and, the twentieth, when it
// started, in clock ticks since boot. Empty where it is gone. Read to the last
// ") " of EVERY line, since a process names itself and may put either in it.
const procWords = `words() { s=; while IFS= read -r l || [ -n "$l" ]; do s="$s $l"; done < "/proc/$1/stat"; s=${s##*) }; } 2> /dev/null
`

// sweepBefore defines before, true where start $1 is earlier than $2. Starts
// are clock ticks since boot, past 2³¹ after 248 days at 100 a second, and
// mksh wraps at 2³¹, so it compares their digits, nine at a time.
const sweepBefore = `before() {
  [ ${#1} -eq ${#2} ] || { [ ${#1} -lt ${#2} ]; return; }
  if [ ${#1} -le 9 ]; then [ "$1" -lt "$2" ]; return; fi
  _h=${1%?????????} _k=${2%?????????}
  [ "$_h" = "$_k" ] || { [ ${#_h} -le 9 ] && [ ${#_k} -le 9 ] && [ "$_h" -lt "$_k" ]; return; }
  _l=${1#"$_h"} _m=${2#"$_k"}; [ ${#_l} -le 9 ] && [ ${#_m} -le 9 ] && [ "$_l" -lt "$_m" ]
}
`

// jobGap is what a start runs before it starts the job: forks, until one starts
// a clock tick later than the exec's shell did, and sets $1 to that tick, the
// job's start, a parameter [startJob] hides from the job, never a variable,
// which the job would inherit where the exec's environment named it. A sweep
// takes what started no earlier: every process already there started earlier,
// on the clock the sweep compares. The job's first process is no witness: this
// shell reaps one over at once before its words are read. A /proc it cannot
// read leaves $1 empty, as do 5,000 forks (a tick is 10 ms, a fork far less)
// of a stopped clock.
const jobGap = `set -- "$( { ` + procWords + sweepBefore + `words "$$"; set -- $s; z=${20:-}; i=0
case $z in *[!0-9]*) z=;; esac
while [ -n "$z" ] && [ "$i" -lt 5000 ]; do
  i=$((i+1)); : & words "$!"; wait "$!"; set -- $s; before "$z" "${20:-0}" && { echo "${20}"; break; }
done; } 2> /dev/null)"
`

// startReport is what a start prints after backgrounding the job in its exec,
// after [jobGap]: `crewlet-job <start> <group>` ([jobStart]) where the gap set
// a start, and the job's pid on a line of its own, last, leaving start, g and
// p set. The group is the one the job was born in, this shell's, 0 where the
// shell does not lead it, so that it may hold more than the job.
const startReport = `p=$!; start=$1; ` + procWords + `words "$$"; set -- $s; g=$3; [ "$g" = "$$" ] || g=0; ` +
	`[ -z "$start" ] || echo "` + startLine + ` $start $g"; echo "$p"`

// startJob is a start's script: [jobGap], job in the background, then
// [startReport]. The job is started by a function called with no arguments,
// so it sees none of the parameters the gap set; never by `{ set --; job; } &`,
// which bash and mksh run in a copy of this shell, so $! would name the copy.
func startJob(job string) string {
	return jobGap + "crewlet_job() { " + job + " & }; crewlet_job; " + startReport
}

// jobStart is what the box's sweep knows a job by: the tick its start reached
// ([jobGap]), and the process group its exec's shell led, 0 where none.
type jobStart struct{ start, group uint64 }

// reportedStart is what [startReport] printed, false where it printed no line
// naming a start.
func reportedStart(output string) (jobStart, bool) {
	for line := range strings.Lines(output) {
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[0] != startLine {
			continue
		}
		start, startErr := strconv.ParseUint(fields[1], 10, 64)
		group, groupErr := strconv.ParseUint(fields[2], 10, 64)
		return jobStart{start: start, group: group}, startErr == nil && groupErr == nil && start > 0
	}
	return jobStart{}, false
}

// sweepScan is the shell functions a sweep is made of, after a line setting
// since, group and first (the job's first pid), each a number or empty. init
// and outside are the parents a line ends at: the box's pid 1, and 0, the
// parent of one whose parent is outside the box. A scan lists /proc again
// until a listing names nobody new (five at most), as procgroup's listing
// settles: a process born while the table is read is in it. A line meeting a
// pid the listing lacks is TORN, and the listing is made again ([sweepReady]).
// A box whose sweeping exec has a line reaching pid 1 shares another's (an
// operator's `--pid host`), and takes the job's group alone. Starts are
// compared by [sweepBefore].
const sweepScan = `init=1; outside=0
` + procWords + sweepBefore + `line() { a=$1; while :; do
  eval "q=\$_p$a"
  [ "$q" = "$init" ] && { r=init; return; }
  [ "$q" = "$outside" ] && { r=outside; return; }
  eval "m=\${_n$q:-}"; [ "$m" = "$n" ] || { r=torn; return; }
  eval "t=\$_t$q"; before "$t" "$2" && { r=older; return; }
  a=$q
done; }
n=0
scan() {
  n=$((n+1)); all=; live=; torn=; _x=1; _y=0
  while [ -n "$_x" ] && [ "$_y" -lt 5 ]; do _x=; _y=$((_y+1))
    for d in /proc/[0-9]*; do
      p=${d##*/}; case $p in *[!0-9]*) continue;; esac
      eval "_v=\${_r$p:-}"; [ "$_v" = "$n" ] && continue
      eval "_r$p=$n"; _x=1; words "$p"; [ -n "$s" ] || continue
      set -- $s; eval "_n$p=$n _z$p=$1 _p$p=$2 _g$p=$3 _t$p=${20}"; all="$all $p"
    done
  done
  line "$$" 0; [ "$r" = torn ] && { torn=1; return; }; own=$r
  for p in $all; do
    eval "z=\$_z$p t=\$_t$p g=\$_g$p"
    case $p$z in "$init"[A-Za-z]|*[ZX]) continue;; esac
    before "$t" "$since" && continue
    if [ "$own" = init ]; then [ "$g" = "$group" ] && live="$live $p"; continue; fi
    line "$p" "$since"
    case $r in init) live="$live $p";; torn) torn=1;; esac
  done
}
more() { scan; [ -n "$live$torn" ]; }
tell() { for p in $live; do
  eval "t=\$_t$p m=\${_a$p:-}"; [ "$m" = "$t" ] && continue
  eval "_a$p=$t"; fresh=1
  for k; do kill "-$k" "$p"; done
done 2> /dev/null; }
case $since in ''|*[!0-9]*)
  words "$first"; set -- $s; since=${20:-}; group=${3:-0}; [ "$group" = "${4:-}" ] || group=0;;
esac
case $since$group in ''|*[!0-9]*) since=;; esac
`

// sweepReady is the start of every sweep that must find the job: it answers
// [sweepUnidentified] where nothing names it, or where a line of parents stays
// torn (a /proc mounted with hidepid). A box that shares its processes
// names the job by its group alone, and 0 and 1 are none of its own.
const sweepReady = `unknown() { echo ` + sweepUnidentified + `; exit 0; }
[ -n "$since" ] || unknown
scan; while [ -n "$torn" ] && [ "$n" -lt 20 ]; do scan; done
[ -z "$torn" ] || unknown
[ "$own" != init ] || case $group in 0|1) unknown;; esac
`

// sweepEnd ends what [sweepReady] found, as [Sandbox.KillJob] promises: each
// process asked once (SIGTERM, and SIGCONT, since a stopped one never runs to
// handle it), [JobStopGrace], then SIGKILL to what is left, and up to
// [JobStopGrace] for the kernel to take it. What starts after the asking is the
// ending's own work and is not asked, as [procgroup.End] says. LISTED AGAIN EACH
// TIME, so it is found for the kill, whose first twenty follow each other at
// once, to overtake a job that keeps forking. What is still there it names
// ([sweepLeft]), and a listing still torn leaves it unidentified.
var sweepEnd = fmt.Sprintf(`tell TERM CONT; i=0; while more && [ "$i" -lt %[1]d ]; do sleep 0.1; i=$((i+1)); done
i=0; while more && [ "$i" -lt $((20+%[1]d)) ]; do
  for p in $live; do kill -KILL "$p"; done 2> /dev/null
  [ "$i" -lt 20 ] || sleep 0.1; i=$((i+1))
done
if [ -n "$live" ]; then echo "%[2]s$live"; elif [ -n "$torn" ]; then unknown; fi
`, int(JobStopGrace/(100*time.Millisecond)), sweepLeft)

// sweepTell sends sig once to each process the sweep finds, listing again
// until it finds no other: a job stopped or continued where it stands.
func sweepTell(sig string) string {
	return "fresh=1; while [ -n \"$fresh\" ] && [ \"$n\" -lt 40 ]; do fresh=; scan; tell " + sig +
		"; [ -z \"$torn\" ] || fresh=1; done\n"
}

// sweepKnown is the line that tells a sweep what the engine recorded of the
// job whose first process is pid: nothing where job is the zero value, and the
// sweep reads the same words off that process if it still runs.
func sweepKnown(job jobStart, pid int) string {
	first := strconv.Itoa(pid)
	if job.start == 0 {
		return "since=; group=; first=" + first + "\n"
	}
	return fmt.Sprintf("since=%d; group=%d; first=%s\n", job.start, job.group, first)
}

// swept reads a sweep's answer for the box id: nil where nothing of the job is
// left.
func swept(id string, pid int, res ExecResult) error {
	last := lastLine(res.Stdout)
	left, unended := strings.CutPrefix(last, sweepLeft)
	switch {
	case last == sweepUnidentified:
		return fmt.Errorf("sandbox %s: job %d: %w", id, pid, ErrJobUnidentified)
	case unended:
		return fmt.Errorf("sandbox %s: processes of job %d outlived SIGKILL: pids%s", id, pid, left)
	case res.ExitCode != 0:
		return fmt.Errorf("sandbox %s: ending job %d failed with exit %d: %s", id, pid, res.ExitCode,
			strings.TrimSpace(res.Stderr))
	}
	return nil
}
