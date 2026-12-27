package sandbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/hostbox"
)

// HomeFiles is a box whose file contract follows the links of the person's
// home files wherever they lead, as the harness reading them does (a dotfiles
// checkout, a /nix/store file): on the engine host at the person's risk, in a
// box within what the box holds. Only a refused access is resolved, in the
// box. A target in the home is tried through the contract, so a link swapped
// in after the resolve is refused; one beyond it is reached as the box's own
// processes reach it ([beyondHome]); one in the work directory (cleared before
// every launch) is refused. A write lands by a staged rename beside the
// target, the link kept, its stage recorded first for [HomeFiles.ClearStaged].
// A stream is read once, so its path is asked first by a read of nothing.
type HomeFiles struct {
	Sandbox
	staged stagedWrites
	beyond beyondHome
	// work is the engine's own directory, relative to the home: never resolved.
	work string

	mu sync.Mutex
	// targets is where each home path's links led when a read last resolved
	// them: read from for the wrapper's life ([HomeFiles.target]).
	targets map[string]homeTarget
	// writing holds every home write, so a clear of staged leftovers
	// ([HomeFiles.ClearStaged]) never takes this wrapper's write under way.
	writing sync.Mutex
}

// stagedWrites is a box whose writes stage under a name the caller gives, so
// the caller records the name before the file exists: a home file's write by
// WriteFileStaged and WriteStreamStaged, and the box's own WriteFile, which
// replaces a file whatever its mode, by ReplaceFileStaged. A box that wraps
// another forwards all three, or a write through it would skip its own WriteFile.
type stagedWrites interface {
	ReplaceFileStaged(ctx context.Context, p string, content []byte, stage string) error
	WriteFileStaged(ctx context.Context, p string, content []byte, stage string) error
	WriteStreamStaged(ctx context.Context, p string, content io.Reader, stage string) error
}

// landingBox is a box whose files beyond its home may outlive the run in it: it
// records where a credential's write lands there, and the digest of what it
// writes, before the write, out of the run's reach, for its keep and its end to
// empty ([containerBox.recordLanding]). settle, nil for nothing recorded, is
// told how the write ended.
type landingBox interface {
	recordLanding(at string, content []byte, credential bool) (settle func(wrote error), err error)
}

// beyondHome is a box that reaches a file beyond its home as its own
// processes do ([HomeFiles]), which its file contract never does: p absolute,
// a write staged beside it under the name stage. A box that wraps another
// forwards all five, as it forwards its staged writes ([stagedWrites]).
type beyondHome interface {
	OpenWholeOutside(ctx context.Context, p string) (io.ReadCloser, int64, error)
	OpenFileOutside(ctx context.Context, p string) (io.ReadCloser, error)
	OpenTailOutside(ctx context.Context, p string, n int64) (io.ReadCloser, int64, error)
	OpenRangeOutside(ctx context.Context, p string, off, n int64) (io.ReadCloser, int64, error)
	WriteOutsideStaged(ctx context.Context, p string, content io.Reader, stage string) error
}

// homeTarget is where a home path's links lead: at relative to the home, or
// absolute where beyond it.
type homeTarget struct {
	at     string
	beyond bool
}

// NewHomeFiles is box's file contract for its home files, workDir (the
// engine's own directory, under the home) excepted. Its records of staged
// writes outlive it, and who clears them, when, is [HomeFiles.ClearStaged]'s.
func NewHomeFiles(box Sandbox, workDir string) (*HomeFiles, error) {
	work, inside := hostbox.InHome(box.Home(), workDir)
	if !inside {
		return nil, fmt.Errorf("sandbox: the work directory %q is not under the box's home %s: name the "+
			"directory the engine keeps its own files in, under the home", workDir, box.Home())
	}
	staged, ok := box.(stagedWrites)
	if !ok {
		return nil, fmt.Errorf("sandbox: a %T stages no write under a name its caller gives (ReplaceFileStaged, "+
			"WriteFileStaged, WriteStreamStaged), so its home files' writes could not be recorded: forward all "+
			"three to the box it wraps, as its WriteFile and WriteStream", box)
	}
	beyond, ok := box.(beyondHome)
	if !ok {
		return nil, fmt.Errorf("sandbox: a %T reaches no file beyond its home (OpenWholeOutside, "+
			"OpenFileOutside, OpenTailOutside, OpenRangeOutside, WriteOutsideStaged), so a home file's link out "+
			"of the home could not be followed: forward all five to the box it wraps", box)
	}
	return &HomeFiles{Sandbox: box, staged: staged, beyond: beyond, work: path.Clean(work),
		targets: map[string]homeTarget{}}, nil
}

// Inner is the box a [HomeFiles] wraps, box itself for any other: a box's
// optional traits (its engine host's alias, its pod's network, its kernel,
// its platform) are asked of the box that has them, which the wrapper, holding
// the [Sandbox] methods alone, would answer as none.
func Inner(box Sandbox) Sandbox {
	for {
		h, ok := box.(*HomeFiles)
		if !ok {
			return box
		}
		box = h.Sandbox
	}
}

// homeLinkHops is the most links a resolution follows, every one on the way
// counted, as the kernel counts a lookup's: Linux's SYMLOOP_MAX, so a chain
// the kernel would follow is, and one it refuses is refused.
// homeLinkHopsDarwin is macOS's, which a direct box there resolves under.
const (
	homeLinkHops       = 40
	homeLinkHopsDarwin = 32
)

// homeLinkPast and homeLinkPastDarwin are [homeResolveScript] counts of hops,
// one character each, past [homeLinkHops] and [homeLinkHopsDarwin]: patterns,
// so the count is never a number a shell of 32-bit integers reads
// (boxscripttest).
const (
	homeLinkPast       = "?????????????????????????????????????????"
	homeLinkPastDarwin = "?????????????????????????????????"
)

// The environment a [homeResolveScript] is handed, and its answers.
const (
	homeAskedVar = "CREWLET_HOME_FILE"
	homeDirVar   = "CREWLET_HOME_DIR"
	homeWorkVar  = "CREWLET_WORK_DIR"
	homeResolved = "crewlet-resolved"
	homeLoops    = "crewlet-loops"
	homeNewline  = "crewlet-newline"
)

// The answers of a [homeWritableScript].
const (
	homeWritable   = "crewlet-writable"
	homeNotRegular = "crewlet-not-regular"
	homeNoWrite    = "crewlet-read-only"
	homeDirClosed  = "crewlet-dir-closed"
)

// A home write's staged file and its record ([HomeFiles.recorded]): the
// stage's name beside the file, the records' directory in the work directory,
// and the variables [homeDropScript] and [homeClearScript] are handed.
const (
	homeStagedPrefix = ".crewlet-home-"
	homeRecordsDir   = "home-staged"
	homeRecordVar    = "CREWLET_STAGED_RECORD"
	homeRecordsVar   = "CREWLET_STAGED_RECORDS"
	homeRecordsAt    = "CREWLET_STAGED_RECORDS_AT"
	homeCleared      = "crewlet-cleared"
)

// homeResolveScript resolves $CREWLET_HOME_FILE in the box a component at a
// time, as the kernel does: a link followed by plain readlink (GNU coreutils
// and BusyBox both have it) and counted, every one on the way, against the
// system's limit ([homeLinkHops]); from the first element not there on, the
// rest appended. A link target holding a newline is refused by name, since
// the answer is lines. It prints the home, the work directory and the file,
// each resolved, one a line; the engine judges them. ONE CONSTANT, so the
// twin answers it by name ([FakeSandbox.Exec]).
const homeResolveScript = `case $(uname -s 2> /dev/null) in
Darwin) past='` + homeLinkPastDarwin + `' ;;
*) past='` + homeLinkPast + `' ;;
esac
real() {
	_w= _q=${1#/} _rest=
	while [ -n "$_q" ]; do
		case $_q in */*) _c=${_q%%/*} _q=${_q#*/} ;; *) _c=$_q _q= ;; esac
		case $_c in '' | .) continue ;; esac
		if [ -n "$_rest" ]; then _rest=$_rest/$_c; continue; fi
		case $_c in ..) _w=${_w%/*}; continue ;; esac
		if [ -L "$_w/$_c" ]; then
			n=$n.
			case $n in $past*) printf '%s\n' ` + homeLoops + `; exit 0 ;; esac
			_t=$(readlink "$_w/$_c" && echo .) || exit 1
			_t=${_t%??}
			case $_t in *'
'*) printf '%s\n' ` + homeNewline + `; exit 0 ;; esac
			case $_t in /*) _w= ;; esac
			_q=${_t#/}${_q:+/$_q}
		elif [ -d "$_w/$_c" ]; then
			_w=$_w/$_c
		else
			_rest=/$_c
		fi
	done
	r=$_w$_rest
}
n=; real "$` + homeAskedVar + `"; f=$r
n=; real "$` + homeDirVar + `"; h=$r
n=; real "$` + homeWorkVar + `"; w=$r
printf '%s\n' ` + homeResolved + ` "${h:-/}" "${w:-/}" "${f:-/}"
`

// homeDropScript removes $CREWLET_STAGED_RECORD, the record of a write that
// returned ([HomeFiles.recorded]). A link a run put on its way leads the
// removal to a name drawn at random, which nothing else bears.
const homeDropScript = `rm -f -- "$` + homeRecordVar + `"`

// homeClearScript removes the staged files the records in
// $CREWLET_STAGED_RECORDS name, each absolute or relative to the home, then
// the records and what a killed record write staged among them
// ([HomeFiles.ClearStaged]). The records' directory is entered only where it
// physically is $CREWLET_STAGED_RECORDS_AT under the home, so a link a run put
// there leads no removal elsewhere; a stage is removed only under its own
// name, a regular file, from within its directory once that is physically
// out of the work directory, whose files are the engine's own. A stage beyond
// the home is one a home file's link led a write to; the run that could plant
// a record naming another file there runs as the user the removal runs as, so
// it could remove that file itself.
const homeClearScript = `h=$(cd -P -- "$` + homeDirVar + `" && pwd -P && echo .) || exit 1
h=${h%??}
cd -P -- "$` + homeRecordsVar + `" 2> /dev/null || { printf '%s\n' ` + homeCleared + `; exit 0; }
[ "$(pwd -P)" = "$h/$` + homeRecordsAt + `" ] || { printf '%s\n' ` + kubeOutside + `; exit 0; }
w=$h/${` + homeRecordsAt + `%/*}
for r in *; do
	if [ ! -f "$r" ] || [ -L "$r" ]; then continue; fi
	s=$(cat -- "$r" && echo .) || exit 1
	s=${s%.} b=${s##*/}
	case $b in
	` + homeStagedPrefix + `?*)
		case $s in /*) d=${s%/*} ;; */*) d=$h/${s%/*} ;; *) d=$h ;; esac
		( cd -P -- "$d/" 2> /dev/null || exit 0
		p=$(pwd -P && echo .) || exit 1
		case ${p%??}/ in "$w"/*) exit 0 ;; esac
		if [ -f "./$b" ] && [ ! -L "./$b" ]; then rm -f -- "./$b"; fi ) || exit 1 ;;
	esac
	rm -f -- "$r" || exit 1
done
for r in .[!.]* ..?*; do
	if [ -f "$r" ] && [ ! -L "$r" ]; then rm -f -- "$r" || exit 1; fi
done
cd .. && rmdir -- "${` + homeRecordsVar + `##*/}" 2> /dev/null
printf '%s\n' ` + homeCleared + `
`

// homeWritableScript judges $CREWLET_HOME_FILE, a home file's resolved path,
// as a write through its links would land: a file there that is no regular
// one, one whose mode grants no write, or a directory to stage in the box's
// user may not write (closed, or on a read-only filesystem) is said by its
// word, else [homeWritable] ([HomeFiles.Writable]). ONE CONSTANT, so the twin
// answers it by name ([FakeSandbox.Exec]).
const homeWritableScript = `f=$` + homeAskedVar + `
if [ -e "$f" ] || [ -L "$f" ]; then
	if [ ! -f "$f" ] || [ -L "$f" ]; then printf '%s\n' ` + homeNotRegular + `; exit 0; fi
	if [ -z "$(find "$f" -prune \( -perm -0200 -o -perm -0020 -o -perm -0002 \) -print)" ]; then
		printf '%s\n' ` + homeNoWrite + `; exit 0
	fi
fi
d=${f%/*}
while [ -n "$d" ] && [ ! -d "$d" ]; do
	if [ -e "$d" ] || [ -L "$d" ]; then printf '%s\n' ` + homeNotRegular + `; exit 0; fi
	d=${d%/*}
done
[ -w "${d:-/}" ] || { printf '%s %s\n' ` + homeDirClosed + ` "${d:-/}"; exit 0; }
printf '%s\n' ` + homeWritable + `
`

// Writable refuses p, a home file, where a write through its links would be
// refused: a loop, a link into the engine's own directory, or what
// [homeWritableScript] finds. A launch asks it of a home file it writes
// before it holds it, so one it could not write is refused with nothing held.
func (h *HomeFiles) Writable(ctx context.Context, p string) error {
	refused, _, err := h.judged(ctx, p)
	return errors.Join(err, refused)
}

// Holdable is [HomeFiles.Writable] for a launch that may write nothing to p:
// one closed to writes, by its mode or its directory, is no reason, since it
// can be held and, unchanged, needs no putting back.
func (h *HomeFiles) Holdable(ctx context.Context, p string) error {
	refused, closed, err := h.judged(ctx, p)
	if closed {
		return nil
	}
	return errors.Join(err, refused)
}

// judged asks the box about a write to p, a home file, through its links: why
// it would be refused, nil for not at all, and whether for being closed to
// writes; err where that could not be told.
func (h *HomeFiles) judged(ctx context.Context, p string) (refused error, closed bool, err error) {
	rel, ok := h.linkable(p)
	if !ok {
		return nil, false, nil
	}
	target, err := h.resolve(ctx, p, rel, &PathRefusedError{Path: p, Refusal: PathDenied,
		err: fmt.Errorf("sandbox: box %s could not tell where %s leads", h.ID(), p)}, true)
	if err != nil {
		return nil, false, err
	}
	at := target.at
	if !target.beyond {
		at = h.spell(at)
	}
	ctx, cancel := context.WithTimeout(ctx, ControlTimeout)
	defer cancel()
	res, err := h.ask(ctx, homeWritableScript, map[string]string{homeAskedVar: at})
	if err != nil {
		return nil, false, fmt.Errorf("sandbox: box %s could not tell whether %s can be written: %w", h.ID(), p, err)
	}
	said := lastLine(res.Stdout)
	word, dir, _ := strings.Cut(said, " ")
	switch {
	case res.ExitCode == 0 && said == homeWritable:
		return nil, false, nil
	case word == homeNotRegular:
		return &NotRegularFileError{Path: at, Kind: "no regular file", Write: true}, false, nil
	case word == homeNoWrite:
		return readOnlyRefused(h.ID(), at), true, nil
	case word == homeDirClosed && dir != "":
		return beyondUnwritable(h.ID(), at, dir), true, nil
	}
	return nil, false, fmt.Errorf("sandbox: box %s could not tell whether %s can be written (exit %d): %s", h.ID(), p,
		res.ExitCode, strings.TrimSpace(res.Stderr))
}

// ask runs script, one of this file's, in the box. ONE THAT RAN OUT OF TIME IS NO
// ANSWER, and an error saying so ([unanswered]): none of these scripts exits so by
// itself, and read as a refusal it would give up a box whose cell hangs.
func (h *HomeFiles) ask(ctx context.Context, script string, env map[string]string) (ExecResult, error) {
	res, err := h.Exec(ctx, script, ExecOptions{Env: env})
	if err == nil && res.ExitCode == exitTimedOut {
		err = unanswered(ctx, fmt.Errorf("it did not answer: %s", strings.TrimSpace(res.Stderr)))
	}
	return res, err
}

// linkRefused is whether err is a refusal a link may have caused: one the
// contract gave for what a path is or where it leads.
func linkRefused(err error) bool {
	var notRegular *NotRegularFileError
	var refused *PathRefusedError
	return errors.As(err, &notRegular) || errors.As(err, &refused)
}

// linkable is p relative to the home, where it names a home file: under the
// home and out of the work directory.
func (h *HomeFiles) linkable(p string) (string, bool) {
	rel, inside := hostbox.InHome(h.Home(), p)
	if !inside {
		return "", false
	}
	rel = path.Clean(rel)
	return rel, !beneathOrAt(h.work, rel)
}

// beneathOrAt is whether rel is dir or beneath it, both relative or both absolute.
func beneathOrAt(dir, rel string) bool {
	return rel == dir || strings.HasPrefix(rel, strings.TrimSuffix(dir, "/")+"/")
}

// spell is rel, relative to the home, as the box's home spells it.
func (h *HomeFiles) spell(rel string) string { return path.Join(h.Home(), rel) }

// homeAccess is access of p, and where p is a home file the contract refused
// for what is on its way, access once more where its links lead: through the
// contract in the home, by beyond out of it ([homeTarget]). A target cached
// from an earlier resolution and refused is resolved again once.
func homeAccess[T any](ctx context.Context, h *HomeFiles, p string, write bool,
	access, beyond func(string) (T, error)) (T, error) {
	var none T
	rel, ok := h.linkable(p)
	got, err := access(p)
	if !ok || !linkRefused(err) {
		return got, err
	}
	refused := err
	target, cached, err := h.target(ctx, p, rel, refused, write)
	switch {
	case err != nil:
		return none, err
	case target == (homeTarget{at: rel}):
		return none, refused
	}
	got, err = homeReach(h, p, target, access, beyond)
	if !cached || !linkRefused(err) {
		return got, err
	}
	again, err := h.resolve(ctx, p, rel, refused, write)
	switch {
	case err != nil:
		return none, err
	case again == (homeTarget{at: rel}):
		return none, refused
	case again == target:
		return got, err
	}
	return homeReach(h, p, again, access, beyond)
}

// homeReach is access of target, p's links followed: through the contract in the
// home, by beyond out of it, its failure naming the link either way, which is
// the path its caller asked for.
func homeReach[T any](h *HomeFiles, p string, target homeTarget,
	access, beyond func(string) (T, error)) (T, error) {
	if !target.beyond {
		at := h.spell(target.at)
		got, err := access(at)
		if err != nil && at != p {
			return got, fmt.Errorf("sandbox: %s is a link to %s: %w", p, at, err)
		}
		return got, err
	}
	got, err := beyond(target.at)
	if err != nil {
		return got, fmt.Errorf("sandbox: %s is a link to %s: %w", p, target.at, err)
	}
	return got, nil
}

// target is where rel's links lead: for a read, where they led when a read
// last resolved them, which a read takes up while the box accepts it there,
// so a link re-pointed since whose old target is still a file is read from the
// old target for the wrapper's life; its caller bounds that by giving a
// wrapper one launch or one collection. A write resolves afresh each time:
// what it replaces is the file the link names now.
func (h *HomeFiles) target(ctx context.Context, p, rel string, refused error, write bool) (homeTarget, bool, error) {
	if !write {
		h.mu.Lock()
		held, ok := h.targets[rel]
		h.mu.Unlock()
		if ok {
			return held, true, nil
		}
	}
	got, err := h.resolve(ctx, p, rel, refused, write)
	return got, false, err
}

// resolve asks the box where rel's links lead ([homeResolveScript]), for a
// read caching the answer ([HomeFiles.target]). A target in the work
// directory, or a loop, is refused; a box whose script failed leaves the
// access refused as it was, saying why.
func (h *HomeFiles) resolve(ctx context.Context, p, rel string, refused error, write bool) (homeTarget, error) {
	if !write {
		h.mu.Lock()
		delete(h.targets, rel)
		h.mu.Unlock()
	}
	env := map[string]string{homeAskedVar: h.spell(rel), homeDirVar: h.Home(), homeWorkVar: h.spell(h.work)}
	for _, asked := range env {
		if strings.Contains(asked, "\n") {
			return homeTarget{}, &PathRefusedError{Path: p, Refusal: PathDenied, err: fmt.Errorf("sandbox: %q "+
				"holds a newline, which the engine follows no link through: rename it", asked)}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, ControlTimeout)
	defer cancel()
	res, err := h.ask(ctx, homeResolveScript, env)
	if err != nil {
		return homeTarget{}, fmt.Errorf("sandbox: box %s could not resolve the links of %s: %w", h.ID(), p, err)
	}
	said, ok := homeAnswer(res.Stdout)
	switch {
	case ok && len(said) == 1 && said[0] == homeLoops:
		return homeTarget{}, &PathRefusedError{Path: p, Refusal: PathLoops, err: fmt.Errorf("sandbox: %s leads "+
			"through more links than the box's system follows (%d on Linux, %d on macOS), or round to one it "+
			"passed, so the engine did not follow it: point the link at the file itself", h.spell(rel),
			homeLinkHops, homeLinkHopsDarwin)}
	case ok && len(said) == 1 && said[0] == homeNewline:
		return homeTarget{}, &PathRefusedError{Path: p, Refusal: PathDenied, err: fmt.Errorf("sandbox: %s leads "+
			"through a link whose target holds a newline, which the engine follows no link through: point the "+
			"link at a path without one", h.spell(rel))}
	case !ok || res.ExitCode != 0 || len(said) != 4 || said[0] != homeResolved:
		return homeTarget{}, fmt.Errorf("%w (box %s could not resolve where it leads, exit %d: %s)", refused,
			h.ID(), res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	target, err := h.judge(p, rel, refused, said[1], said[2], said[3])
	if err != nil {
		return homeTarget{}, err
	}
	if target != (homeTarget{at: rel}) && !write {
		h.mu.Lock()
		h.targets[rel] = target
		h.mu.Unlock()
	}
	return target, nil
}

// homeAnswer is the lines of a [homeResolveScript]'s answer, from its first
// word on.
func homeAnswer(out string) ([]string, bool) {
	lines := strings.Split(out, "\n")
	for i, line := range lines {
		if line == homeResolved || line == homeLoops || line == homeNewline {
			said := lines[i:]
			if said[len(said)-1] != "" {
				return nil, false
			}
			return said[:len(said)-1], true
		}
	}
	return nil, false
}

// judge is file, where rel's links led as the box resolved it, which home
// and work are as resolved: relative to the home in it, absolute beyond it,
// and refused in the work directory. An answer that is not a resolved path
// (relative, or spelled with a "..", which only a path the box could not
// resolve keeps) leaves the access refused as it was.
func (h *HomeFiles) judge(p, rel string, refused error, home, work, file string) (homeTarget, error) {
	if !path.IsAbs(home) || !path.IsAbs(work) || !path.IsAbs(file) || strings.Contains("/"+file+"/", "/../") {
		return homeTarget{}, fmt.Errorf("%w (box %s resolved where it leads as %q, %q and %q, which are no "+
			"resolved paths)", refused, h.ID(), file, home, work)
	}
	file = path.Clean(file)
	target, inHome := strings.CutPrefix(file, strings.TrimSuffix(home, "/")+"/")
	if beneathOrAt(path.Clean(work), file) || (inHome && beneathOrAt(h.work, target)) {
		return homeTarget{}, &PathRefusedError{Path: p, Refusal: PathEngineDir, err: fmt.Errorf("sandbox: %s is "+
			"a link into ~/%s, the engine's own directory, which the engine clears before every launch and keeps "+
			"its own records in, so a file there would be deleted or collide with one of them: keep the file "+
			"anywhere else and point the link at it", h.spell(rel), h.work)}
	}
	if !inHome {
		return homeTarget{at: file, beyond: true}, nil
	}
	return homeTarget{at: target}, nil
}

// WriteFile implements [Sandbox] through the home file's links, its stage
// recorded ([HomeFiles.recorded]).
func (h *HomeFiles) WriteFile(ctx context.Context, p string, content []byte) error {
	if _, ok := h.linkable(p); !ok {
		return h.Sandbox.WriteFile(ctx, p, content)
	}
	h.writing.Lock()
	defer h.writing.Unlock()
	return h.writeFile(ctx, p, content, nil)
}

// WriteWithin is [HomeFiles.WriteFile] of a file that lies in the home: one its links
// lead out of it to is left as it is, with an [outsideHomeError]. Judged by the write
// itself, where it would follow the link, so none put there since is followed.
func (h *HomeFiles) WriteWithin(ctx context.Context, p string, content []byte) error {
	h.writing.Lock()
	defer h.writing.Unlock()
	return h.writeFile(ctx, p, content, func(at string) (func(error), error) {
		return nil, &outsideHomeError{at: at}
	})
}

// outsideHomeError is a home file whose links lead out of the home, to at.
type outsideHomeError struct{ at string }

func (e *outsideHomeError) Error() string {
	return e.at + " is outside the box's home, so the engine leaves it as it is"
}

// replace is [ReplaceHomeFile] of p, its stage recorded as every home write's
// is, so an engine killed before the rename leaves no value where nothing
// clears it. A link's refusal is [HomeFiles.writeFile]'s to follow, and a
// credential's landing beyond the home the box's to record ([landingBox]).
func (h *HomeFiles) replace(ctx context.Context, p string, content []byte, credential bool) error {
	if _, ok := h.linkable(p); !ok {
		return h.Sandbox.WriteFile(ctx, p, content)
	}
	h.writing.Lock()
	defer h.writing.Unlock()
	if err := h.recorded(ctx, p, false, func(stage string) error {
		return h.staged.ReplaceFileStaged(ctx, p, content, stage)
	}); !linkRefused(err) {
		return err
	}
	var landing func(at string) (func(error), error)
	if box, lands := Inner(h).(landingBox); lands {
		landing = func(at string) (func(error), error) { return box.recordLanding(at, content, credential) }
	}
	return h.writeFile(ctx, p, content, landing)
}

// writeFile is [HomeFiles.WriteFile] with the wrapper's writes held. landing,
// nil for none, is told the path beyond the home p's links lead to BEFORE the
// write, and answers what is told how the write ended, nil for nobody.
func (h *HomeFiles) writeFile(ctx context.Context, p string, content []byte, landing func(string) (func(error), error)) error {
	_, err := homeAccess(ctx, h, p, true, func(at string) (struct{}, error) {
		return struct{}{}, h.recorded(ctx, at, false, func(stage string) error {
			return h.staged.WriteFileStaged(ctx, at, content, stage)
		})
	}, func(at string) (struct{}, error) {
		var settle func(error)
		if landing != nil {
			var err error
			if settle, err = landing(at); err != nil {
				return struct{}{}, err
			}
		}
		err := h.recorded(ctx, at, true, func(stage string) error {
			return h.beyond.WriteOutsideStaged(ctx, at, bytes.NewReader(content), stage)
		})
		if settle != nil {
			settle(err)
		}
		return struct{}{}, err
	})
	return err
}

// WriteStream implements [Sandbox] through the home file's links. Its content
// is read once, and a refused write may have read some of it, so the path is
// asked first by a read of nothing, and resolved where that is refused or
// finds nothing: a read finds nothing through a link leading to nothing, which
// a write's way refuses ([kindDangling]).
func (h *HomeFiles) WriteStream(ctx context.Context, p string, content io.Reader) error {
	rel, ok := h.linkable(p)
	if !ok {
		return h.Sandbox.WriteStream(ctx, p, content)
	}
	h.writing.Lock()
	defer h.writing.Unlock()
	r, _, err := h.Sandbox.OpenRange(ctx, p, 0, 0)
	absent := false
	if r != nil {
		id, _ := IdentityOf(r)
		absent = id.Absent
		_ = r.Close()
	}
	if !absent && !linkRefused(err) {
		return h.stream(ctx, p, content)
	}
	if err == nil {
		err = fmt.Errorf("sandbox: %s was not written: nothing is there yet", h.spell(rel))
	}
	target, err := h.resolve(ctx, p, rel, err, true)
	switch {
	case err != nil:
		return err
	case target == (homeTarget{at: rel}):
		return h.stream(ctx, p, content)
	}
	_, err = homeReach(h, p, target, func(at string) (struct{}, error) {
		return struct{}{}, h.stream(ctx, at, content)
	}, func(at string) (struct{}, error) {
		return struct{}{}, h.recorded(ctx, at, true, func(stage string) error {
			return h.beyond.WriteOutsideStaged(ctx, at, content, stage)
		})
	})
	return err
}

// stream is content streamed to at, its stage recorded ([HomeFiles.recorded]).
func (h *HomeFiles) stream(ctx context.Context, at string, content io.Reader) error {
	return h.recorded(ctx, at, false, func(stage string) error {
		return h.staged.WriteStreamStaged(ctx, at, content, stage)
	})
}

// recorded is write, a write of at (beyond the home where beyond is set)
// through the staged name it is handed, that name recorded before the file
// exists, relative to the home in it and absolute beyond it, and the record
// dropped once the write lands. Each costs one record write and one exec
// beyond the write itself. A write killed before its rename never returns,
// and one that failed may leave its stage (a backend's removal is best
// effort): both keep the record for [HomeFiles.ClearStaged], which passes
// over a name nothing stands at: one a failed drop leaves, or one a link's
// refused first attempt recorded and never staged.
func (h *HomeFiles) recorded(ctx context.Context, at string, beyond bool, write func(stage string) error) error {
	id := rand.Text()
	stage := path.Join(path.Dir(at), homeStagedPrefix+id)
	record := h.spell(path.Join(h.work, homeRecordsDir, id))
	staged := stage
	if !beyond {
		rel, _ := hostbox.InHome(h.Home(), at)
		staged = path.Join(path.Dir(path.Clean(rel)), homeStagedPrefix+id)
	}
	if err := h.Sandbox.WriteFile(ctx, record, []byte(staged)); err != nil {
		return fmt.Errorf("sandbox: recording where a write of %s stages, before it does: %w", at, unnamed(err, id))
	}
	if err := write(stage); err != nil {
		return unnamed(err, id)
	}
	drop, cancel := context.WithTimeout(context.WithoutCancel(ctx), ControlTimeout)
	defer cancel()
	res, dropped := h.Exec(drop, homeDropScript, ExecOptions{Env: map[string]string{homeRecordVar: record}})
	if dropped == nil && res.ExitCode != 0 {
		dropped = fmt.Errorf("exit %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	if dropped != nil {
		log.WarnContext(ctx, "home_file_record_not_dropped", "sandbox_id", h.ID(), "record", record,
			"error", dropped.Error())
	}
	return nil
}

// unnamed is err, a write's failure, with name (one drawn at random for this
// write) written "*": one failure tried again reads alike each time, so what
// tells it once tells it once.
func unnamed(err error, name string) error {
	if err == nil || !strings.Contains(err.Error(), name) {
		return err
	}
	return &unnamedError{err: err, name: name}
}

// unnamedError is [unnamed]'s answer, err for whoever asks what it is.
type unnamedError struct {
	err  error
	name string
}

func (e *unnamedError) Error() string { return strings.ReplaceAll(e.err.Error(), e.name, "*") }

func (e *unnamedError) Unwrap() error { return e.err }

// ClearStaged removes the staged files the home's writes recorded and never
// dropped (each a write that failed or was killed before its rename), then
// their records; a file only where a record names it, so another writer's
// stage stays. The records live in the home, so they outlive a run and its
// box (a kept local box, a kubernetes home kept on a claim). Its one caller is
// the clear before a launch, a new wrapper over the home, once every wrapper
// of it is done (their writes returned), while no run holds the home: a home
// is one launch's at a time, made per launch ([Manager.Acquire]), continued
// once its job is over ([PriorBox.ContinuesIn]) or taken by one next turn
// ([KeptFiles.Take], [kubeClaims.Take]), its box held against a poll's refresh
// and an earlier launch of the turn ([Coordinator.HoldBox]).
func (h *HomeFiles) ClearStaged(ctx context.Context) error {
	h.writing.Lock()
	defer h.writing.Unlock()
	at := path.Join(h.work, homeRecordsDir)
	ctx, cancel := context.WithTimeout(ctx, ControlTimeout)
	defer cancel()
	res, err := h.ask(ctx, homeClearScript, map[string]string{
		homeDirVar: h.Home(), homeRecordsVar: h.spell(at), homeRecordsAt: at})
	if err != nil {
		return fmt.Errorf("sandbox: box %s could not clear its staged home writes: %w", h.ID(), err)
	}
	switch said := lastLine(res.Stdout); {
	case res.ExitCode == 0 && said == homeCleared:
		return nil
	case said == kubeOutside:
		return &PathRefusedError{Path: h.spell(at), Refusal: PathOutside, err: fmt.Errorf("sandbox: %s, where "+
			"the box records its staged home writes, leads out of ~/%s, so nothing was cleared: remove the link "+
			"on its way", h.spell(at), h.work)}
	}
	return fmt.Errorf("sandbox: box %s could not clear its staged home writes (exit %d): %s", h.ID(),
		res.ExitCode, strings.TrimSpace(res.Stderr))
}

// RecordsDir is where the home's writes record their stages for
// [HomeFiles.ClearStaged], in the work directory.
func (h *HomeFiles) RecordsDir() string { return h.spell(path.Join(h.work, homeRecordsDir)) }

// stagedBeside refuses stage, as the staged file of a write of at (p as
// asked), unless it is another name in at's own directory, both spelled
// alike: the rename never crosses a filesystem, and a record of the name
// names the file the write made.
func stagedBeside(p, at, stage string) error {
	at, stage = path.Clean(at), path.Clean(stage)
	if path.Dir(stage) != path.Dir(at) || stage == at {
		return fmt.Errorf("sandbox: %s is not another name in the directory of %s, so a write of it cannot "+
			"stage there: stage a write beside the file it replaces", stage, p)
	}
	return nil
}

// ReadFile implements [Sandbox] through the home file's links: beyond the
// home, its whole open read to its end ([HomeFiles.OpenWhole]).
func (h *HomeFiles) ReadFile(ctx context.Context, p string) ([]byte, error) {
	return homeAccess(ctx, h, p, false, func(at string) ([]byte, error) { return h.Sandbox.ReadFile(ctx, at) },
		func(at string) ([]byte, error) {
			r, size, err := h.beyond.OpenWholeOutside(ctx, at)
			if err != nil {
				return nil, err
			}
			defer func() { _ = r.Close() }()
			if size == 0 {
				return nil, nil
			}
			return io.ReadAll(r)
		})
}

// OpenFile implements [Sandbox] through the home file's links, beyond the
// home as in it: front to back, as the file grows.
func (h *HomeFiles) OpenFile(ctx context.Context, p string) (io.ReadCloser, error) {
	return homeAccess(ctx, h, p, false, func(at string) (io.ReadCloser, error) { return h.Sandbox.OpenFile(ctx, at) },
		func(at string) (io.ReadCloser, error) { return h.beyond.OpenFileOutside(ctx, at) })
}

// ReadTail implements [Sandbox] through the home file's links.
func (h *HomeFiles) ReadTail(ctx context.Context, p string, n int) (FileTail, error) {
	return homeAccess(ctx, h, p, false, func(at string) (FileTail, error) { return h.Sandbox.ReadTail(ctx, at, n) },
		func(at string) (FileTail, error) {
			r, size, err := h.beyond.OpenTailOutside(ctx, at, int64(n))
			if err != nil {
				return FileTail{}, err
			}
			defer func() { _ = r.Close() }()
			data, err := io.ReadAll(r)
			if err != nil {
				return FileTail{}, err
			}
			return FileTail{Data: data, Size: size}, nil
		})
}

// sized is an open and the size it answered.
type sized struct {
	r    io.ReadCloser
	size int64
}

// opened is an open's answer as a [sized].
func opened(r io.ReadCloser, size int64, err error) (sized, error) { return sized{r, size}, err }

// OpenWhole implements [Sandbox] through the home file's links.
func (h *HomeFiles) OpenWhole(ctx context.Context, p string) (io.ReadCloser, int64, error) {
	got, err := homeAccess(ctx, h, p, false,
		func(at string) (sized, error) { return opened(h.Sandbox.OpenWhole(ctx, at)) },
		func(at string) (sized, error) { return opened(h.beyond.OpenWholeOutside(ctx, at)) })
	return got.r, got.size, err
}

// OpenTail implements [Sandbox] through the home file's links.
func (h *HomeFiles) OpenTail(ctx context.Context, p string, n int64) (io.ReadCloser, int64, error) {
	got, err := homeAccess(ctx, h, p, false,
		func(at string) (sized, error) { return opened(h.Sandbox.OpenTail(ctx, at, n)) },
		func(at string) (sized, error) { return opened(h.beyond.OpenTailOutside(ctx, at, n)) })
	return got.r, got.size, err
}

// OpenRange implements [Sandbox] through the home file's links.
func (h *HomeFiles) OpenRange(ctx context.Context, p string, off, n int64) (io.ReadCloser, int64, error) {
	got, err := homeAccess(ctx, h, p, false,
		func(at string) (sized, error) { return opened(h.Sandbox.OpenRange(ctx, at, off, n)) },
		func(at string) (sized, error) { return opened(h.beyond.OpenRangeOutside(ctx, at, off, n)) })
	return got.r, got.size, err
}
