package sandbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// kubeBox is one box of the kubernetes cell, driven by one exec per request
// (kube_exec.go). nodeNetwork is its pod's hostNetwork as the API server held
// it when the box was reached; readCap is as [directBox]'s.
type kubeBox struct {
	id          string
	boxes       *KubeBoxes
	nodeNetwork bool
	readCap     int
}

var _ Sandbox = (*kubeBox)(nil)

func (b *kubeBox) ID() string   { return b.id }
func (b *kubeBox) Home() string { return DefaultHome }

// SharesNodeNetwork reports whether the box's pod shares its node's network
// namespace, which a seat's browser never runs in (ADR-0196). A pod's spec
// cannot change, so the read that reached the box answers for its life.
func (b *kubeBox) SharesNodeNetwork() bool { return b.nodeNetwork }

// kubeJobFile records the running job as its start reported it, "start group
// pid" ([startReport]), in the box's state directory; a start that named none
// writes none, so no sweep reads the group or the pid as the job's start.
const kubeJobFile = KubeBoxStateDir + "/job"

// kubeSweep is a sweep of the recorded job, then; nothing where none is.
func kubeSweep(then string) string {
	return "if read -r since group first < " + shellword.Quote(kubeJobFile) + "; then (\n" +
		sweepScan + sweepReady + then + ") fi 2> /dev/null\n"
}

// kubeStart is the body of the exec that starts cmd as a pod's job, recording
// it in [kubeJobFile] as [startReport] reports it. THE LAST JOB'S RECORD GOES
// BEFORE THIS ONE STARTS, so a start failing part way leaves this job with
// none, never with that one's.
func kubeStart(cmd string) string {
	q := shellword.Quote
	return "rm -f " + q(kubeJobFile) + "; " + startJob("/bin/sh -c "+q(cmd)+" </dev/null >/dev/null 2>&1") +
		`; [ -z "$start" ] || echo "$start $g $p" > ` + q(kubeJobFile)
}

// StartBackground starts the job in the background of one exec and answers
// its pid; the exec returns at once, the job's streams on /dev/null so none
// holds it open, and the pod's pause process (sharing the pod's process
// namespace) takes the job as its shell exits, and reaps it.
func (b *kubeBox) StartBackground(ctx context.Context, cmd string, opts ExecOptions) (string, error) {
	if err := backgroundStdin(opts); err != nil {
		return "", err
	}
	body := kubeStart(cmd)
	ctx, cancel := context.WithTimeout(ctx, ControlTimeout)
	defer cancel()
	var stdout, stderr capture
	code, err := b.run(ctx, b.script(body, opts), nil, &stdout, &stderr)
	if err != nil {
		return "", fmt.Errorf("sandbox: kubernetes box %s could not start a background job: %w", b.id, err)
	}
	pid := trailingPID(stdout.String())
	if code != 0 || pid == "" {
		return "", fmt.Errorf("sandbox: kubernetes box %s could not start a background job (exit %d): %s", b.id,
			code, strings.TrimSpace(stderr.String()+" "+stdout.String()))
	}
	if _, ok := reportedStart(stdout.String()); !ok {
		log.WarnContext(ctx, "kubernetes_box_job_start_unrecorded", "sandbox_id", b.id, "pid", pid,
			"detail", "the box's exec named no start of the job, so its kill reads it off the job's first process")
	}
	log.InfoContext(ctx, "kubernetes_box_job_started", "sandbox_id", b.id, "pid", pid)
	return pid, nil
}

// Job implements [Sandbox]: the handle is a pid in the pod's own namespace,
// whose pause process reaps a finished job, so `kill -0` there answers it. A
// box that cannot be reached is an error, never a lost job: a box that is
// gone ran its job down with it, and says so as [ErrBoxGone].
func (b *kubeBox) Job(ctx context.Context, commandID string) (JobState, error) {
	running, err := probeByKill(ctx, b, commandID)
	switch {
	case err != nil:
		return "", err
	case running:
		return JobRunning, nil
	}
	return JobEnded, nil
}

// EndJob implements [Sandbox]: script is a pid in the pod's namespace,
// signalled there ([endByKill]).
func (b *kubeBox) EndJob(ctx context.Context, _ string, script int) error {
	return endByKill(ctx, b, script)
}

// KillJob implements [Sandbox] in the pod, by one sweep of it (sweep.go), by
// what its start recorded where that is this job's.
func (b *kubeBox) KillJob(ctx context.Context, commandID string) error {
	pid, err := strconv.Atoi(commandID)
	if err != nil || pid <= 1 {
		return fmt.Errorf("sandbox: kubernetes box %s: job handle %q is not a process id", b.id, commandID)
	}
	first := strconv.Itoa(pid)
	script := "since=; { read -r since group first < " + shellword.Quote(kubeJobFile) + "; } 2> /dev/null\n" +
		"[ \"${first:-}\" = " + first + " ] || { since=; group=; first=" + first + "; }\n" +
		sweepScan + sweepReady + sweepEnd
	res, err := b.Exec(ctx, script, ExecOptions{Cwd: DefaultHome})
	if err != nil {
		return fmt.Errorf("sandbox: kubernetes box %s: ending its job: %w", b.id, err)
	}
	return swept(b.id, pid, res)
}

// kubePause stops every process of the recorded job, and kubeResume continues
// them; a box with no job recorded has nothing to stop.
var (
	kubePause  = sync.OnceValue(func() string { return kubeSweep(sweepTell("STOP")) + "exit 0" })
	kubeResume = sync.OnceValue(func() string { return kubeSweep(sweepTell("CONT")) + "exit 0" })
)

// Pause stops the box's job where it stands, its pod and files kept, so its
// room in the namespace's quota stays held; [KubeBoxes.Connect] continues it.
func (b *kubeBox) Pause(ctx context.Context) error {
	err := b.control(ctx, "pause its job", kubePause())
	return err
}

// Touch implements [Sandbox]: nothing, since nothing in a kubernetes box ends
// it for going untouched (the meter's sweep judges its node instead).
func (b *kubeBox) Touch(context.Context) error { return nil }

// Close deletes the box's pod, its processes ending with it.
func (b *kubeBox) Close(ctx context.Context) error { return b.boxes.Kill(ctx, b.id) }

// inHome is path in the box, which must lie under its home, as a container
// box's ([containerBox.homeRel]).
func (b *kubeBox) inHome(p string) (string, error) {
	rel, inside := hostbox.InHome(DefaultHome, p)
	if !inside {
		return "", fmt.Errorf("sandbox: %q is not a file under the kubernetes box's home %s, the only place "+
			"the engine reads or writes a box's files; name it relative to the home (\".npmrc\", "+
			"\".local/bin/tool\"), or have a setup command write it under \"$HOME\"", p, DefaultHome)
	}
	return path.Join(DefaultHome, rel), nil
}

// scripted is a box's files reached by scripts run in it, one exec each, its
// stdin and stdout streamed (kube_read.go): a kubernetes box's home
// ([kubeBox.files]), and what a kubernetes or container box reaches beyond
// its home ([beyondWalk]). name is the box as an error names it; run execs a
// script; walk is how its scripts walk a path, and said the refusal a walk
// says ([kubeBox.waySaid], [beyondSaid]); readCap is the box's whole-read cap.
type scripted struct {
	id, name string
	run      func(ctx context.Context, script string, stdin io.Reader, stdout, stderr io.Writer) (int, error)
	walk     scriptWalk
	said     func(p, said string, write bool) error
	readCap  int
}

// files is the box's home as its scripts reach it.
func (b *kubeBox) files() scripted {
	return scripted{id: b.id, name: "kubernetes box " + b.id, run: b.runHome, walk: kubeWalk, said: b.waySaid,
		readCap: b.readCap}
}

// runHome runs script from the box's home ([kubeBox.run]).
func (b *kubeBox) runHome(ctx context.Context, script string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	return b.run(ctx, b.script(script, ExecOptions{Cwd: DefaultHome}), stdin, stdout, stderr)
}

// capture runs script, bounded by [ControlTimeout], and is what it said; a
// non-zero exit is an error saying why.
func (b scripted) capture(ctx context.Context, script string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, ControlTimeout)
	defer cancel()
	var stdout, stderr capture
	code, err := b.run(ctx, script, nil, &stdout, &stderr)
	switch {
	case err != nil:
		return "", err
	case code != 0:
		return "", fmt.Errorf("exit %d: %s", code, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

// The words a read's first line says of its file.
const (
	kubeAbsent     = "crewlet-absent"
	kubeNotRegular = "crewlet-notregular"
	kubeDenied     = "crewlet-denied"
	kubeFile       = "crewlet-file"
)

// kubeKind sets k to what $p is, without following a link at it.
const kubeKind = `if [ -L "$p" ]; then k=link; elif [ -d "$p" ]; then k=directory; elif [ -p "$p" ]; then k=fifo; ` +
	`elif [ -S "$p" ]; then k=socket; elif [ -c "$p" ]; then k=char; elif [ -b "$p" ]; then k=block; else k=other; fi`

// kubeKinds are [kubeKind]'s words as a [NotRegularFileError] says them.
var kubeKinds = map[string]string{
	"file": "a regular file", "link": kindSymlink, "directory": "a directory", "fifo": "a named pipe", "socket": "a socket",
	"char": "a character device", "block": "a block device", "dangling": kindDangling,
}

// The words a write's script answers in: kubeStaged is followed by the
// staged size and the staged file's path, kubeMoved says the way to a staged
// write's file no longer leads beside its staged file.
const (
	kubeWritten = "crewlet-written"
	kubeStaged  = "crewlet-staged"
	kubeClaimed = "crewlet-claimed"
	kubeMoved   = "crewlet-moved"
)

// The words a script says, first, of a path whose way it refused ([kubeWay]):
// kubeNotDirOnWay is followed by the kind ([kubeKinds]) and the component,
// kubeClosedOnWay by the directory the box's user may not search.
const (
	kubeOutside     = "crewlet-outside"
	kubeLoops       = "crewlet-loops"
	kubeNotDirOnWay = "crewlet-notdir"
	kubeClosedOnWay = "crewlet-closed"
)

// The words a write beyond the home says, first, of a directory the box's
// user cannot write or a file it may not replace ([beyondEnterWrite]), each
// followed by the path.
const (
	kubeUnwritable = "crewlet-unwritable"
	kubeReadOnly   = "crewlet-readonly"
)

// boxLinkHops is how many links a box follows on a file's way before it
// refuses it as a loop: os.Root's own bound, under which the local boxes walk,
// so the kubernetes script ([kubeWay]) and the twin refuse where they do.
const boxLinkHops = 8

// boxLinkPast is a shell pattern for one hop past [boxLinkHops]: the script
// counts hops as dots, never as a number.
const boxLinkPast = "?????????"

// kubeWay walks $p's directories beneath the home as a local box's root walks
// them ([os.Root]): a relative link that stays in the home is followed; one
// that is absolute or climbs above the home, even on its way back, is refused
// as leading out, and past [boxLinkHops] as a loop; anything but a directory
// on the way is refused as what it is, as [notDirOnWay] refuses it, a
// directory the box's user may not search as closed, as the root refuses it,
// and for a write ($x set) a link leading to nothing ([kindDangling]), named
// once the walk through it meets what is not there. p is left the path
// walked, its last element as asked, which the same exec then looks at.
const kubeWay = `h='` + DefaultHome + `' w='` + DefaultHome + `' n= l=
case $p in "$h"/*) ;; *) echo ` + kubeOutside + `; exit 0 ;; esac
r=${p#"$h"/}
while :; do
	case $r in */*) ;; *) break ;; esac
	c=${r%%/*}
	r=${r#*/}
	case $c in
	'' | .) ;;
	..)
		if [ "$w" = "$h" ]; then echo ` + kubeOutside + `; exit 0; fi
		w=${w%/*} ;;
	*)
		if [ -L "$w/$c" ]; then
			n=$n.
			case $n in ` + boxLinkPast + `*) echo ` + kubeLoops + `; exit 0 ;; esac
			q=$(readlink "$w/$c" && echo .) || exit 1
			q=${q%??}
			case $q in /*) echo ` + kubeOutside + `; exit 0 ;; esac
			if [ -n "$x" ] && [ -z "$l" ] && [ ! -e "$w/$c" ]; then l=$w/$c; fi
			r=$q/$r
		elif [ -e "$w/$c" ] && [ ! -d "$w/$c" ]; then
			p=$w/$c
			if [ -f "$p" ]; then k=file; else ` + kubeKind + `; fi
			echo "` + kubeNotDirOnWay + ` $k $p"
			exit 0
		elif [ -d "$w/$c" ] && [ ! -x "$w/$c" ]; then
			echo "` + kubeClosedOnWay + ` $w/$c"
			exit 0
		elif [ -n "$l" ] && [ ! -e "$w/$c" ]; then
			echo "` + kubeNotDirOnWay + ` dangling $l"
			exit 0
		else
			w=$w/$c
		fi ;;
	esac
done
p=$w/$r
`

// notDirSaid is the refusal a script said of a path's way with
// [kubeNotDirOnWay]: the kind and the component, as said.
func notDirSaid(said string, write bool) *NotRegularFileError {
	kind, at, _ := strings.Cut(said, " ")
	return &NotRegularFileError{Path: at, Kind: kubeKindNamed(kind), Write: write, OnTheWay: true}
}

// kubeKindNamed is a [kubeKind] word as a [NotRegularFileError] says it.
func kubeKindNamed(k string) string {
	if named, ok := kubeKinds[k]; ok {
		return named
	}
	return "something other than a file"
}

// waySaid is the refusal of p a script said of its way ([kubeWay]) in its
// line said, for a write or a read, or nil where said refuses no way.
func (b *kubeBox) waySaid(p, said string, write bool) error {
	word, value, _ := strings.Cut(said, " ")
	switch word {
	case kubeOutside, kubeLoops:
		return b.wayRefused(p, word)
	case kubeNotDirOnWay:
		return notDirSaid(value, write)
	case kubeClosedOnWay:
		return &PathRefusedError{Path: p, Refusal: PathDenied, err: fmt.Errorf("sandbox: kubernetes box %s may "+
			"not reach %s: %s on its way is closed to the box's user by its permissions", b.id, p, value)}
	}
	return nil
}

// wayRefused is the refusal of p whose way a script refused with word.
func (b *kubeBox) wayRefused(p, word string) error {
	if word == kubeLoops {
		return &PathRefusedError{Path: p, Refusal: PathLoops, err: fmt.Errorf("sandbox: kubernetes box %s: the "+
			"way to %s goes through more than %d links, so it was not followed", b.id, p, boxLinkHops)}
	}
	return &PathRefusedError{Path: p, Refusal: PathOutside, err: fmt.Errorf("sandbox: kubernetes box %s: %s",
		b.id, wayOutWords(p, DefaultHome))}
}

// kubeHeld is the script lines that hold the directory entered to be the one
// walked ([kubeWay]), refusing a link swapped in on the way since as leading
// out, and leave p the file's last element, so nothing walks the way again.
// That element's own test and use are one exec, and the engine's access runs
// as the run's uid, so a swap of it gains the run nothing it lacks.
const kubeHeld = `[ "$(pwd -P)" = "$(cd -P -- "$h" && pwd -P)${w#"$h"}" ] || { echo ` + kubeOutside + `; exit 0; }
p=$r
`

// kubeEnterRead enters the walked directory for a read ([kubeHeld]): one
// that is not there holds no file.
const kubeEnterRead = `cd -P -- "$w" 2> /dev/null || { echo ` + kubeAbsent + `; exit 0; }
` + kubeHeld

// kubeEnterWrite makes and enters the walked directory for a write
// ([kubeHeld]).
const kubeEnterWrite = `mkdir -p -- "$w" && cd -P -- "$w" || exit 1
` + kubeHeld

// kubeWalk is the script lines that walk p ([kubeWay]) for a write or a read
// and enter its directory, p left its last element.
func kubeWalk(p string, write bool) string {
	if write {
		return "p=" + shellword.Quote(p) + " x=1\n" + kubeWay + kubeEnterWrite
	}
	return "p=" + shellword.Quote(p) + " x=\n" + kubeWay + kubeEnterRead
}

// beyondWay walks $p's directories from the root as the kernel walks them,
// and as the person's harness reaches its file: every link followed, an
// absolute one from the root, a relative one from where it stands, a ".."
// from where the walk stands; past [homeLinkHops] links a loop. The rest is
// [kubeWay]'s: anything but a directory on the way refused as what it is, and
// a directory the box's user may not search as closed. A link leading to
// nothing is followed, and a write makes what it names. w is the walked
// directory, "" for the root, and p its file. It runs where [HomeFiles]
// follows a home file's link out of the home, which the box's own contract
// never reaches.
const beyondWay = `w= n=
case $p in /*) ;; *) echo ` + kubeOutside + `; exit 0 ;; esac
r=${p#/}
while :; do
	case $r in */*) ;; *) break ;; esac
	c=${r%%/*}
	r=${r#*/}
	case $c in
	'' | .) ;;
	..) w=${w%/*} ;;
	*)
		if [ -L "$w/$c" ]; then
			n=$n.
			case $n in ` + homeLinkPast + `*) echo ` + kubeLoops + `; exit 0 ;; esac
			q=$(readlink "$w/$c" && echo .) || exit 1
			q=${q%??}
			case $q in /*) w= ;; esac
			r=$q/$r
		elif [ -e "$w/$c" ] && [ ! -d "$w/$c" ]; then
			p=$w/$c
			if [ -f "$p" ]; then k=file; else ` + kubeKind + `; fi
			echo "` + kubeNotDirOnWay + ` $k $p"
			exit 0
		elif [ -d "$w/$c" ] && [ ! -x "$w/$c" ]; then
			echo "` + kubeClosedOnWay + ` $w/$c"
			exit 0
		else
			w=$w/$c
		fi ;;
	esac
done
p=$w/$r
`

// beyondEnterRead enters the walked directory for a read beyond the home:
// one that is not there holds no file. A link swapped in on the way since
// is followed, as the walk follows one.
const beyondEnterRead = `cd -P -- "${w:-/}" 2> /dev/null || { echo ` + kubeAbsent + `; exit 0; }
p=$r
`

// beyondEnterWrite makes and enters the walked directory for a write beyond
// the home, refusing one the box's user cannot write, where a write stages,
// and a file there it cannot write, which a write would replace though the
// person made it read-only (a /nix/store file): each said by name.
const beyondEnterWrite = `mkdir -p -- "${w:-/}" 2> /dev/null
if ! cd -P -- "${w:-/}" 2> /dev/null || [ ! -w . ]; then
	echo "` + kubeUnwritable + ` ${w:-/}"
	exit 0
fi
if [ -e "$r" ] && [ ! -w "$r" ]; then echo "` + kubeReadOnly + ` $w/$r"; exit 0; fi
p=$r
`

// beyondWalk is the script lines that walk p from the root ([beyondWay]) for
// a write or a read and enter its directory, p left its last element.
func beyondWalk(p string, write bool) string {
	if write {
		return "p=" + shellword.Quote(p) + "\n" + beyondWay + beyondEnterWrite
	}
	return "p=" + shellword.Quote(p) + "\n" + beyondWay + beyondEnterRead
}

// beyondSaid is the refusal of p, beyond box's home, that a script said of
// its way ([beyondWay], [beyondEnterWrite]) in its line said, or nil where
// said refuses nothing.
func beyondSaid(box string) func(p, said string, write bool) error {
	return func(p, said string, write bool) error {
		word, value, _ := strings.Cut(said, " ")
		switch word {
		case kubeLoops:
			return beyondLoops(box, p)
		case kubeNotDirOnWay:
			return notDirSaid(value, write)
		case kubeClosedOnWay:
			return &PathRefusedError{Path: p, Refusal: PathDenied, err: fmt.Errorf("sandbox: box %s may not "+
				"reach %s: %s on its way is closed to the box's user by its permissions", box, p, value)}
		case kubeUnwritable:
			return beyondUnwritable(box, p, value)
		case kubeReadOnly:
			return beyondReadOnly(box, value)
		case kubeOutside:
			return fmt.Errorf("sandbox: box %s was asked to reach %q, which is no absolute path", box, p)
		}
		return nil
	}
}

// scriptWalk is the script lines that walk a path for a write or a read and
// enter its directory, p left its last element: [kubeWalk] in a kubernetes
// box's home, [beyondWalk] beyond any box's home.
type scriptWalk func(p string, write bool) string

// kubeWalked is the script lines that walk abs for a write by walk and name
// the file to stage it as, stage's name beside it, as $t.
func kubeWalked(walk scriptWalk, abs, stage string) string {
	return walk(abs, true) + `t=` + shellword.Quote(path.Base(stage)) + "\n"
}

// kubeRegular is the script line that refuses to replace anything at $p but
// a regular file, saying what it is instead.
const kubeRegular = `if [ -L "$p" ] || { [ -e "$p" ] && [ ! -f "$p" ]; }; then ` + kubeKind +
	`; echo "` + kubeNotRegular + ` $k"; exit 0; fi` + "\n"

// staging is the script lines that stage stdin beside the walked $p as $t, under the
// box's own file mode, removed on any exit until the script clears the trap.
// $t is created exclusively, as a local box creates its stage: a name taken
// (another writer's stage, a link, a pipe) fails the write and stays. The
// claim is said, so only a stage the script made is ever removed after it.
// noclobber may still open a non-regular file, or a link to one, planted
// between `[ -e ]` and the shell's stat; the planter is the run's own user,
// so it gains nothing.
func staging(abs, stage string) string { return stagingBy(kubeWalk, abs, stage) }

// stagingBy is [staging] of abs walked by walk.
func stagingBy(walk scriptWalk, abs, stage string) string {
	return kubeWalked(walk, abs, stage) + kubeRegular + "umask 077\n" +
		`if [ -e "$t" ] || [ -L "$t" ] || ! ( set -C; : > "$t" ); then echo "$t is taken" >&2; exit 1; fi` +
		"\ntrap 'rm -f -- \"$t\"' EXIT\necho \"" + kubeClaimed + " $w/$t\"\ncat > \"$t\" || exit 1\n" +
		kubeStagedSize + "\n"
}

// kubeStagedSize sets s to the size of the staged $t, its digits alone (a
// wc may pad them). A write compares it with what it sent AS TEXT
// ([kubeSizeIs]), never as a number: a box's sh may be mksh, whose integers
// wrap at 2³¹, so a staged file of 4 GiB and ten bytes would read as ten.
const kubeStagedSize = `s=$(wc -c < "$t") || exit 1; s=${s##*[!0-9]}`

// kubeSizeIs is the shell test that the staged size s is n bytes.
func kubeSizeIs(n int64) string { return `[ "$s" = ` + strconv.FormatInt(n, 10) + ` ]` }

// kubeWriting is WriteFile's script: content of n bytes staged beside abs as
// stage, held to its length and renamed over a regular file or nothing.
func kubeWriting(abs, stage string, n int64) string { return writingBy(kubeWalk, abs, stage, n) }

// writingBy is [kubeWriting] of abs walked by walk.
func writingBy(walk scriptWalk, abs, stage string, n int64) string {
	return stagingBy(walk, abs, stage) + `if ! ` + kubeSizeIs(n) + `; then echo "short $s" >&2; exit 1; fi` + "\n" +
		kubeRegular + `mv -f -- "$t" "$p" || exit 1` + "\necho " + kubeWritten + "\n"
}

// kubeLanding is WriteStream's second script: the file staged at staged, as
// the first named it, n bytes as the engine sent it, renamed over a regular
// file or nothing beside it. It is removed on any other exit, a refused walk
// included, since its path is held before the walk.
func kubeLanding(abs, staged string, n int64) string { return landingBy(kubeWalk, abs, staged, n) }

// landingBy is [kubeLanding] of abs walked by walk.
func landingBy(walk scriptWalk, abs, staged string, n int64) string {
	return "t=" + shellword.Quote(staged) + "\ntrap 'rm -f -- \"$t\"' EXIT\n" + walk(abs, true) +
		`[ "$t" = "$w/${t##*/}" ] || { echo ` + kubeMoved + `; exit 0; }` + "\nt=${t##*/}\n" + kubeStagedSize +
		"; if ! " + kubeSizeIs(n) + `; then echo "short $s" >&2; exit 1; fi` + "\n" + kubeRegular +
		`mv -f -- "$t" "$p" || exit 1` + "\necho " + kubeWritten + "\n"
}

// kubeStagedAt is the staged file a WriteStream's first script named on its
// kubeStaged or kubeClaimed line, and whether it named one: a script that
// said neither never made its stage, and what stands at that name (a taken
// one, another writer's) is not the write's to remove.
func kubeStagedAt(said, stage string) (string, bool) {
	at, claimed := strings.CutPrefix(said, kubeClaimed+" ")
	if rest, ok := strings.CutPrefix(said, kubeStaged+" "); ok {
		_, at, claimed = strings.Cut(rest, " ")
	}
	if claimed && path.IsAbs(at) && path.Base(at) == path.Base(stage) {
		return at, true
	}
	return stage, false
}

// kubeStagedPrefix starts the name a pod's write stages under ([kubeStage]).
const kubeStagedPrefix = ".crewlet-write-"

// kubeStage is a fresh name to stage a write of abs under, beside it.
func kubeStage(abs string) (string, error) {
	var id [8]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", fmt.Errorf("sandbox: drawing a staged file's name: %w", err)
	}
	return path.Join(path.Dir(abs), kubeStagedPrefix+hex.EncodeToString(id[:])), nil
}

// WriteFile implements [Sandbox] in one exec: content staged beside the path,
// held to its length, and renamed over a regular file or nothing.
func (b *kubeBox) WriteFile(ctx context.Context, p string, content []byte) error {
	abs, err := b.inHome(p)
	if err != nil {
		return err
	}
	stage, err := kubeStage(abs)
	if err != nil {
		return err
	}
	return b.files().writeFile(ctx, p, abs, stage, content)
}

// WriteFileStaged is [kubeBox.WriteFile] through the staged file stage, a
// name beside p its caller recorded ([HomeFiles]).
func (b *kubeBox) WriteFileStaged(ctx context.Context, p string, content []byte, stage string) error {
	abs, at, err := b.stagedIn(p, stage)
	if err != nil {
		return err
	}
	return b.files().writeFile(ctx, p, abs, at, content)
}

// stagedIn is p and stage, a name beside it, in the home.
func (b *kubeBox) stagedIn(p, stage string) (string, string, error) {
	abs, err := b.inHome(p)
	if err != nil {
		return "", "", err
	}
	at, err := b.inHome(stage)
	if err != nil {
		return "", "", err
	}
	return abs, at, stagedBeside(p, abs, at)
}

// writeFile is p, walked as abs, written whole through the staged file stage.
func (b scripted) writeFile(ctx context.Context, p, abs, stage string, content []byte) error {
	_, err := b.write(ctx, p, writingBy(b.walk, abs, stage, int64(len(content))), bytes.NewReader(content))
	return err
}

// write runs a write's script with payload on stdin, answering the line it
// said last, and its refusal of a file that is not regular, or its failure.
func (b scripted) write(ctx context.Context, p, script string, payload io.Reader) (string, error) {
	var stdout, stderr capture
	code, err := b.run(ctx, script, payload, &stdout, &stderr)
	if err != nil {
		return "", fmt.Errorf("sandbox: %s could not write %s: %w", b.name, p, err)
	}
	said := lastLine(stdout.String())
	if refused := b.said(p, said, true); refused != nil {
		return said, refused
	}
	switch word, value, _ := strings.Cut(said, " "); word {
	case kubeNotRegular:
		return said, &NotRegularFileError{Path: p, Kind: kubeKindNamed(value), Write: true}
	case kubeMoved:
		return said, fmt.Errorf("sandbox: %s: the way to %s changed between staging its write "+
			"and landing it, so the write was not landed", b.name, p)
	}
	if code != 0 || (said != kubeWritten && !strings.HasPrefix(said, kubeStaged+" ")) {
		return said, fmt.Errorf("sandbox: %s could not write %s (exit %d): %s", b.name, p, code,
			strings.TrimSpace(stderr.String()))
	}
	return said, nil
}

// WriteStream implements [Sandbox] in two execs: the first stages content
// and says its size; the second renames it into place only once content
// read to a clean end and the box staged every byte of it, and removes it
// otherwise, so a source that failed part way leaves the file as it was.
func (b *kubeBox) WriteStream(ctx context.Context, p string, content io.Reader) error {
	abs, err := b.inHome(p)
	if err != nil {
		return err
	}
	stage, err := kubeStage(abs)
	if err != nil {
		return err
	}
	return b.files().writeStream(ctx, p, abs, stage, content)
}

// WriteStreamStaged is [kubeBox.WriteStream] through the staged file stage.
func (b *kubeBox) WriteStreamStaged(ctx context.Context, p string, content io.Reader, stage string) error {
	abs, at, err := b.stagedIn(p, stage)
	if err != nil {
		return err
	}
	return b.files().writeStream(ctx, p, abs, at, content)
}

// writeStream is p, walked as abs, streamed through the staged file stage.
func (b scripted) writeStream(ctx context.Context, p, abs, stage string, content io.Reader) error {
	source := &kubeCounted{held: &heldReader{r: readUnder(ctx, content)}}
	said, staged := b.write(ctx, p, stagingBy(b.walk, abs, stage)+"trap - EXIT\necho \""+kubeStaged+" $s $w/$t\"\n",
		source)
	source.held.release()
	at, made := kubeStagedAt(said, stage)
	unstage := func() {
		if !made {
			return
		}
		if _, err := b.capture(context.WithoutCancel(ctx), "rm -f -- "+shellword.Quote(at)); err != nil {
			log.WarnContext(ctx, "kubernetes_box_stage_not_removed", "sandbox_id", b.id, "error", err.Error())
		}
	}
	if failed := source.held.failed.Load(); failed != nil {
		unstage()
		return &contentUnread{err: *failed}
	}
	if staged != nil {
		unstage()
		return staged
	}
	n, ended := source.read()
	if !ended {
		unstage()
		return fmt.Errorf("sandbox: %s staged %s before its content ended", b.name, p)
	}
	_, err := b.write(context.WithoutCancel(ctx), p, landingBy(b.walk, abs, at, n), nil)
	return err
}

// kubeCounted counts what a write's content yields, and whether it ended.
type kubeCounted struct {
	held *heldReader
	mu   sync.Mutex
	n    int64
	eof  bool
}

func (c *kubeCounted) Read(p []byte) (int, error) {
	n, err := c.held.Read(p)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n += int64(n)
	c.eof = c.eof || errors.Is(err, io.EOF)
	return n, err
}

// read is how much the content yielded, and whether it ended.
func (c *kubeCounted) read() (int64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n, c.eof
}

// heldReader reads its source only until released, and never closes it: an
// exec's stream may go on reading its stdin after the write returns. failed
// keeps the source's own error, so a write whose content failed is never
// blamed on the box ([kubeBox.WriteStream]).
type heldReader struct {
	mu       sync.Mutex
	r        io.Reader
	released bool
	failed   atomic.Pointer[error]
}

func (h *heldReader) Read(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.released {
		return 0, errors.New("sandbox: the write already returned")
	}
	n, err := h.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		h.failed.CompareAndSwap(nil, &err)
	}
	return n, err
}

func (h *heldReader) release() {
	h.mu.Lock()
	h.released = true
	h.mu.Unlock()
}

// errContentUnread is a write whose own content failed to read: the engine's
// failure, which no wait on the box clears.
var errContentUnread = errors.New("sandbox: the content to write could not be read")

// contentUnread is [errContentUnread], wrapping the source's own error so a
// caller still finds it (its cancel among them); its text is the engine's
// closed words alone.
type contentUnread struct{ err error }

func (e *contentUnread) Error() string   { return errContentUnread.Error() }
func (e *contentUnread) Unwrap() []error { return []error{errContentUnread, e.err} }
