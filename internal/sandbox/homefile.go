package sandbox

import (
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
// home files, as the harness reading them does (a dotfiles checkout:
// `~/.codex -> ~/dotfiles/codex`). Only a refused access is resolved, in the
// box, so an unlinked home pays nothing; the retry goes through the contract,
// so a link swapped in after the resolve is refused, never followed. A target
// out of the home or in the work directory (the engine's own records) is
// refused. A write lands by the contract's staged rename beside the target,
// the link kept, through a staged name recorded first under its owner, so
// [HomeFiles.ClearStaged] removes what a killed write left and nothing
// another writer staged. A stream is read once, so its path is asked first by
// a read of nothing.
type HomeFiles struct {
	Sandbox
	staged stagedWrites
	// work is the engine's own directory, relative to the home: never resolved.
	work string
	// owner names this wrapper's records of its staged writes: its run.
	owner string

	mu sync.Mutex
	// targets is where each home path's links led when a read last resolved
	// them, relative to the home: read from for the wrapper's life
	// ([HomeFiles.target]).
	targets map[string]string
	// writing holds every home write, so a clear of the owner's own staged
	// leftovers ([HomeFiles.ClearStaged]) never takes a write under way.
	writing sync.Mutex
}

// stagedWrites is a box whose writes stage under a name the caller gives, so
// the caller records the name before the file exists. A box that wraps
// another forwards both, or a write through it would skip its own WriteFile.
type stagedWrites interface {
	WriteFileStaged(ctx context.Context, p string, content []byte, stage string) error
	WriteStreamStaged(ctx context.Context, p string, content io.Reader, stage string) error
}

// NewHomeFiles is box's file contract for its home files, workDir (the
// engine's own directory, under the home) excepted, its staged writes
// recorded under owner: the run it writes for, one plain path element.
func NewHomeFiles(box Sandbox, workDir, owner string) (*HomeFiles, error) {
	work, inside := hostbox.InHome(box.Home(), workDir)
	if !inside {
		return nil, fmt.Errorf("sandbox: the work directory %q is not under the box's home %s: name the "+
			"directory the engine keeps its own files in, under the home", workDir, box.Home())
	}
	if err := homeOwnerValid(owner); err != nil {
		return nil, err
	}
	staged, ok := box.(stagedWrites)
	if !ok {
		return nil, fmt.Errorf("sandbox: a %T stages no write under a name its caller gives (WriteFileStaged, "+
			"WriteStreamStaged), so its home files' writes could not be recorded: forward both to the box it "+
			"wraps, as its WriteFile and WriteStream", box)
	}
	return &HomeFiles{Sandbox: box, staged: staged, work: path.Clean(work), owner: owner,
		targets: map[string]string{}}, nil
}

// homeOwnerValid refuses owner unless it is one plain path element, as it
// names a directory of records: letters, digits, '.', '_' and '-', not
// leading '.'.
func homeOwnerValid(owner string) error {
	plain := owner != "" && owner[0] != '.'
	for _, c := range owner {
		plain = plain && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '.' || c == '_' || c == '-')
	}
	if !plain {
		return fmt.Errorf("sandbox: the home files' owner %q is not one plain path element (letters, digits, "+
			"'.', '_' and '-', not leading '.'): pass the run's id", owner)
	}
	return nil
}

// homeLinkHops is the most links a resolution follows at a path's last
// element: Linux's SYMLOOP_MAX, so a chain the kernel would follow is.
const homeLinkHops = 40

// homeLinkPast is a [homeResolveScript] count of hops, one character each,
// past [homeLinkHops]: a pattern, so the count is never a number a shell of
// 32-bit integers reads (boxscripttest).
const homeLinkPast = "?????????????????????????????????????????"

// The environment a [homeResolveScript] is handed, and its answers.
const (
	homeAskedVar = "CREWLET_HOME_FILE"
	homeDirVar   = "CREWLET_HOME_DIR"
	homeWorkVar  = "CREWLET_WORK_DIR"
	homeResolved = "crewlet-resolved"
	homeLoops    = "crewlet-loops"
)

// A home write's staged file and its record ([HomeFiles.recorded]): the
// stage's name beside the file, the records' directory in the work directory
// (one directory an owner), and the variables [homeDropScript] and
// [homeClearScript] are handed.
const (
	homeStagedPrefix = ".crewlet-home-"
	homeRecordsDir   = "home-staged"
	homeRecordVar    = "CREWLET_STAGED_RECORD"
	homeRecordsVar   = "CREWLET_STAGED_RECORDS"
	homeRecordsAt    = "CREWLET_STAGED_RECORDS_AT"
	homeCleared      = "crewlet-cleared"
)

// homeResolveScript resolves $CREWLET_HOME_FILE in the box: its directory's
// longest existing prefix by `cd -P`, a dangling link past it followed and the
// rest appended, then its last element while a link (plain readlink: GNU
// coreutils and BusyBox both have it). It prints the home, the work directory
// and the file, each resolved, one a line; the engine judges them. ONE
// CONSTANT, so the twin answers it by name ([FakeSandbox.Exec]).
const homeResolveScript = `real() {
	_d=${1:-/} _rest=
	case $_d in */) _d=${_d%/}; _d=${_d:-/} ;; esac
	until _r=$(cd -P "$_d" 2> /dev/null && pwd -P && echo .); do
		[ "$_d" != / ] || exit 1
		if [ -L "$_d" ]; then
			n=$n.
			case $n in ` + homeLinkPast + `*) printf '%s\n' ` + homeLoops + `; exit 0 ;; esac
			_t=$(readlink "$_d" && echo .) || exit 1
			_t=${_t%??}
			case $_t in /*) ;; *) _t=${_d%/*}/$_t ;; esac
			_d=$_t
			case $_d in */) _d=${_d%/}; _d=${_d:-/} ;; esac
			continue
		fi
		_rest=/${_d##*/}$_rest
		_d=${_d%/*}
		_d=${_d:-/}
	done
	_r=${_r%??}
	[ "$_r" != / ] || _r=
	r=$_r$_rest
}
p=$` + homeAskedVar + ` n=
real "${p%/*}"
d=$r b=${p##*/}
while [ -L "$d/$b" ]; do
	n=$n.
	case $n in ` + homeLinkPast + `*) printf '%s\n' ` + homeLoops + `; exit 0 ;; esac
	t=$(readlink "$d/$b" && echo .) || exit 1
	t=${t%??}
	case $t in /*) ;; *) t=$d/$t ;; esac
	case ${t##*/} in
	'' | . | ..) real "$t"; d=${r%/*} b=${r##*/} ;;
	*) real "${t%/*}"; d=$r b=${t##*/} ;;
	esac
done
real "$` + homeDirVar + `"; h=$r
real "$` + homeWorkVar + `"; w=$r
printf '%s\n' ` + homeResolved + ` "$h" "$w" "$d/$b"
`

// homeDropScript removes $CREWLET_STAGED_RECORD, the record of a write that
// returned ([HomeFiles.recorded]). A link a run put on its way leads the
// removal to a name drawn at random, which nothing else bears.
const homeDropScript = `rm -f -- "$` + homeRecordVar + `"`

// homeClearScript removes the staged files the records in
// $CREWLET_STAGED_RECORDS name, each relative to the home, then the records
// and what a killed record write staged among them ([HomeFiles.ClearStaged]).
// The records' directory is entered only where it physically is
// $CREWLET_STAGED_RECORDS_AT under the home, so a link a run put there leads
// no removal elsewhere; a stage is removed only under its own name, a regular
// file, physically in the home.
const homeClearScript = `h=$(cd -P -- "$` + homeDirVar + `" && pwd -P && echo .) || exit 1
h=${h%??}
cd -P -- "$` + homeRecordsVar + `" 2> /dev/null || { printf '%s\n' ` + homeCleared + `; exit 0; }
[ "$(pwd -P)" = "$h/$` + homeRecordsAt + `" ] || { printf '%s\n' ` + kubeOutside + `; exit 0; }
for r in *; do
	if [ ! -f "$r" ] || [ -L "$r" ]; then continue; fi
	s=$(cat -- "$r" && echo .) || exit 1
	s=${s%.} b=${s##*/}
	case $b in
	` + homeStagedPrefix + `?*)
		case $s in */*) d=${s%/*} ;; *) d=. ;; esac
		if d=$(cd -P -- "$h/$d/" 2> /dev/null && pwd -P && echo .); then
			d=${d%??}
			case $d/ in
			"$h"/*) if [ -f "$d/$b" ] && [ ! -L "$d/$b" ]; then rm -f -- "$d/$b" || exit 1; fi ;;
			esac
		fi ;;
	esac
	rm -f -- "$r" || exit 1
done
for r in .[!.]* ..?*; do
	if [ -f "$r" ] && [ ! -L "$r" ]; then rm -f -- "$r" || exit 1; fi
done
cd .. && rmdir -- "${` + homeRecordsVar + `##*/}" 2> /dev/null
printf '%s\n' ` + homeCleared + `
`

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
// for what is on its way, access once more where its links lead. A target
// cached from an earlier resolution and refused is resolved again once.
func homeAccess[T any](ctx context.Context, h *HomeFiles, p string, write bool,
	access func(string) (T, error)) (T, error) {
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
	case target == rel:
		return none, refused
	}
	got, err = access(h.spell(target))
	if !cached || !linkRefused(err) {
		return got, err
	}
	again, err := h.resolve(ctx, p, rel, refused, write)
	switch {
	case err != nil:
		return none, err
	case again == rel:
		return none, refused
	case again == target:
		return got, err
	}
	return access(h.spell(again))
}

// target is where rel's links lead: for a read, where they led when a read
// last resolved them, which a read takes up while the box accepts it there,
// so a link re-pointed since whose old target is still a file is read from the
// old target for the wrapper's life; its caller bounds that by giving a
// wrapper one launch or one collection. A write resolves afresh each time:
// what it replaces is the file the link names now.
func (h *HomeFiles) target(ctx context.Context, p, rel string, refused error, write bool) (string, bool, error) {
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
// read caching the answer ([HomeFiles.target]). A target out of the home or in the work directory, or
// a loop, is refused; a box whose script failed leaves the access refused as
// it was, saying why.
func (h *HomeFiles) resolve(ctx context.Context, p, rel string, refused error, write bool) (string, error) {
	if !write {
		h.mu.Lock()
		delete(h.targets, rel)
		h.mu.Unlock()
	}
	env := map[string]string{homeAskedVar: h.spell(rel), homeDirVar: h.Home(), homeWorkVar: h.spell(h.work)}
	ctx, cancel := context.WithTimeout(ctx, ControlTimeout)
	defer cancel()
	res, err := h.Exec(ctx, homeResolveScript, ExecOptions{Env: env})
	if err != nil {
		return "", fmt.Errorf("sandbox: box %s could not resolve the links of %s: %w", h.ID(), p, err)
	}
	said, ok := homeAnswer(res.Stdout)
	switch {
	case ok && len(said) == 1 && said[0] == homeLoops:
		return "", &PathRefusedError{Path: p, Refusal: PathLoops, err: fmt.Errorf("sandbox: %s leads through "+
			"more than %d links, or round to one it passed, so the engine did not follow it: point the link "+
			"at the file itself", h.spell(rel), homeLinkHops)}
	case !ok || res.ExitCode != 0 || len(said) != 4 || said[0] != homeResolved:
		return "", fmt.Errorf("%w (box %s could not resolve where it leads, exit %d: %s)", refused, h.ID(),
			res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	target, err := h.judge(p, rel, said[1], said[2], said[3])
	if err != nil {
		return "", err
	}
	if target != rel && !write {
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
		if line == homeResolved || line == homeLoops {
			said := lines[i:]
			if said[len(said)-1] != "" {
				return nil, false
			}
			return said[:len(said)-1], true
		}
	}
	return nil, false
}

// judge is file, where rel's links led as the box resolved it, relative to the
// home, which home and work are as resolved: refused out of the home, in the
// work directory, or spelled with a "..", which only a path the box could not
// resolve keeps.
func (h *HomeFiles) judge(p, rel, home, work, file string) (string, error) {
	if !path.IsAbs(home) || !path.IsAbs(work) || !path.IsAbs(file) || strings.Contains("/"+file+"/", "/../") {
		return "", &PathRefusedError{Path: p, Refusal: PathOutside, err: fmt.Errorf("sandbox: %s leads to %q, "+
			"which the box could not resolve, so the engine did not follow it: point the link at a file under "+
			"the home", h.spell(rel), file)}
	}
	file = path.Clean(file)
	target, inHome := strings.CutPrefix(file, strings.TrimSuffix(home, "/")+"/")
	if !inHome {
		return "", &PathRefusedError{Path: p, Refusal: PathOutside, err: fmt.Errorf("sandbox: %s is a link to "+
			"%s, outside the box's home %s, so the engine did not follow it: keep the file the link names under "+
			"the home (a dotfiles checkout in ~/dotfiles), outside ~/%s", h.spell(rel), file, h.Home(), h.work)}
	}
	if beneathOrAt(path.Clean(work), file) || beneathOrAt(h.work, target) {
		return "", &PathRefusedError{Path: p, Refusal: PathOutside, err: fmt.Errorf("sandbox: %s is a link to "+
			"%s, in the engine's own directory ~/%s, so the engine did not follow it: keep the file the link "+
			"names under the home (a dotfiles checkout in ~/dotfiles), outside ~/%s", h.spell(rel),
			h.spell(target), h.work, h.work)}
	}
	return target, nil
}

// WriteFile implements [Sandbox] through the home file's links, its stage
// recorded ([HomeFiles.recorded]).
func (h *HomeFiles) WriteFile(ctx context.Context, p string, content []byte) error {
	if _, ok := h.linkable(p); !ok {
		return h.Sandbox.WriteFile(ctx, p, content)
	}
	h.writing.Lock()
	defer h.writing.Unlock()
	_, err := homeAccess(ctx, h, p, true, func(at string) (struct{}, error) {
		return struct{}{}, h.recorded(ctx, at, func(stage string) error {
			return h.staged.WriteFileStaged(ctx, at, content, stage)
		})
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
	target, err := h.resolve(ctx, p, rel, err, true)
	switch {
	case err != nil:
		return err
	case target == rel:
		return h.stream(ctx, p, content)
	}
	return h.stream(ctx, h.spell(target), content)
}

// stream is content streamed to at, its stage recorded ([HomeFiles.recorded]).
func (h *HomeFiles) stream(ctx context.Context, at string, content io.Reader) error {
	return h.recorded(ctx, at, func(stage string) error {
		return h.staged.WriteStreamStaged(ctx, at, content, stage)
	})
}

// recorded is write, a write of at through the staged name it is handed, that
// name recorded under the owner before the file exists and the record dropped
// once write returns. Each costs one record write and one exec beyond the
// write itself. The drop is not deferred: a write killed between its stage and
// its rename never returns, and keeps its record for [HomeFiles.ClearStaged].
// A drop that fails leaves a record of a name nothing stands at.
func (h *HomeFiles) recorded(ctx context.Context, at string, write func(stage string) error) error {
	rel, _ := hostbox.InHome(h.Home(), at)
	id := rand.Text()
	stage := path.Join(path.Dir(at), homeStagedPrefix+id)
	record := h.spell(path.Join(h.work, homeRecordsDir, h.owner, id))
	staged := path.Join(path.Dir(path.Clean(rel)), homeStagedPrefix+id)
	if err := h.Sandbox.WriteFile(ctx, record, []byte(staged)); err != nil {
		return fmt.Errorf("sandbox: recording where a write of %s stages, before it does: %w", at, err)
	}
	err := write(stage)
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
	return err
}

// ClearStaged removes the staged files owner's home writes recorded and never
// dropped (each a write killed between its stage and its rename), then their
// records. A file is removed only where a record names it, so another
// writer's stage beside it stays. For this wrapper's own owner it waits for
// the write under way; another owner's (a killed run's) the caller clears only
// once that run is gone, as a write of its under way would lose its stage.
func (h *HomeFiles) ClearStaged(ctx context.Context, owner string) error {
	if err := homeOwnerValid(owner); err != nil {
		return err
	}
	if owner == h.owner {
		h.writing.Lock()
		defer h.writing.Unlock()
	}
	at := path.Join(h.work, homeRecordsDir, owner)
	ctx, cancel := context.WithTimeout(ctx, ControlTimeout)
	defer cancel()
	res, err := h.Exec(ctx, homeClearScript, ExecOptions{Env: map[string]string{
		homeDirVar: h.Home(), homeRecordsVar: h.spell(at), homeRecordsAt: at}})
	if err != nil {
		return fmt.Errorf("sandbox: box %s could not clear the staged home writes of %s: %w", h.ID(), owner, err)
	}
	switch said := lastLine(res.Stdout); {
	case res.ExitCode == 0 && said == homeCleared:
		return nil
	case said == kubeOutside:
		return &PathRefusedError{Path: h.spell(at), Refusal: PathOutside, err: fmt.Errorf("sandbox: %s, where "+
			"the box records the staged home writes of %s, leads out of ~/%s, so nothing was cleared: remove "+
			"the link on its way", h.spell(at), owner, h.work)}
	}
	return fmt.Errorf("sandbox: box %s could not clear the staged home writes of %s (exit %d): %s", h.ID(), owner,
		res.ExitCode, strings.TrimSpace(res.Stderr))
}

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

// ReadFile implements [Sandbox] through the home file's links.
func (h *HomeFiles) ReadFile(ctx context.Context, p string) ([]byte, error) {
	return homeAccess(ctx, h, p, false, func(at string) ([]byte, error) { return h.Sandbox.ReadFile(ctx, at) })
}

// OpenFile implements [Sandbox] through the home file's links.
func (h *HomeFiles) OpenFile(ctx context.Context, p string) (io.ReadCloser, error) {
	return homeAccess(ctx, h, p, false, func(at string) (io.ReadCloser, error) { return h.Sandbox.OpenFile(ctx, at) })
}

// ReadTail implements [Sandbox] through the home file's links.
func (h *HomeFiles) ReadTail(ctx context.Context, p string, n int) (FileTail, error) {
	return homeAccess(ctx, h, p, false, func(at string) (FileTail, error) { return h.Sandbox.ReadTail(ctx, at, n) })
}

// sized is an open and the size it answered.
type sized struct {
	r    io.ReadCloser
	size int64
}

// OpenWhole implements [Sandbox] through the home file's links.
func (h *HomeFiles) OpenWhole(ctx context.Context, p string) (io.ReadCloser, int64, error) {
	got, err := homeAccess(ctx, h, p, false, func(at string) (sized, error) {
		r, size, err := h.Sandbox.OpenWhole(ctx, at)
		return sized{r, size}, err
	})
	return got.r, got.size, err
}

// OpenTail implements [Sandbox] through the home file's links.
func (h *HomeFiles) OpenTail(ctx context.Context, p string, n int64) (io.ReadCloser, int64, error) {
	got, err := homeAccess(ctx, h, p, false, func(at string) (sized, error) {
		r, size, err := h.Sandbox.OpenTail(ctx, at, n)
		return sized{r, size}, err
	})
	return got.r, got.size, err
}

// OpenRange implements [Sandbox] through the home file's links.
func (h *HomeFiles) OpenRange(ctx context.Context, p string, off, n int64) (io.ReadCloser, int64, error) {
	got, err := homeAccess(ctx, h, p, false, func(at string) (sized, error) {
		r, size, err := h.Sandbox.OpenRange(ctx, at, off, n)
		return sized{r, size}, err
	})
	return got.r, got.size, err
}
