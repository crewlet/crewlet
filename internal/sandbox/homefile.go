package sandbox

import (
	"context"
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
// the link kept, and sweeps the staged files a killed write left there. A
// stream is read once, so its path is asked first by a read of nothing.
type HomeFiles struct {
	Sandbox
	// work is the engine's own directory, relative to the home: never resolved.
	work string

	mu sync.Mutex
	// targets is where each home path's links led when a read last resolved
	// them, relative to the home: read from for the wrapper's life
	// ([HomeFiles.target]).
	targets map[string]string
	// writing holds every home write, so a sweep of staged leftovers
	// ([homeResolveScript]) never takes the staged file of a write under way.
	writing sync.Mutex
}

// NewHomeFiles is box's file contract for its home files, workDir (the
// engine's own directory, under the home) excepted.
func NewHomeFiles(box Sandbox, workDir string) (*HomeFiles, error) {
	work, inside := hostbox.InHome(box.Home(), workDir)
	if !inside {
		return nil, fmt.Errorf("sandbox: the work directory %q is not under the box's home %s: name the "+
			"directory the engine keeps its own files in, under the home", workDir, box.Home())
	}
	return &HomeFiles{Sandbox: box, work: path.Clean(work), targets: map[string]string{}}, nil
}

// homeLinkHops is the most links a resolution follows at a path's last
// element: Linux's SYMLOOP_MAX, so a chain the kernel would follow is.
const homeLinkHops = 40

// homeLinkPast is a [homeResolveScript] count of hops, one character each,
// past [homeLinkHops]: a pattern, so the count is never a number a shell of
// 32-bit integers reads (boxscripttest).
const homeLinkPast = "?????????????????????????????????????????"

// The staged names the contract writes beside a file ([hostbox.ReplaceFileIn],
// [kubeStage]), which a killed write leaves behind.
const (
	hostStagedPrefix = ".crewlet-tmp-"
	kubeStagedPrefix = ".crewlet-write-"
)

// The environment a [homeResolveScript] is handed, and its answers.
const (
	homeAskedVar = "CREWLET_HOME_FILE"
	homeDirVar   = "CREWLET_HOME_DIR"
	homeWorkVar  = "CREWLET_WORK_DIR"
	homeSweepVar = "CREWLET_SWEEP_STAGED"
	homeResolved = "crewlet-resolved"
	homeLoops    = "crewlet-loops"
)

// homeResolveScript resolves $CREWLET_HOME_FILE in the box: its directory's
// longest existing prefix by `cd -P`, a dangling link past it followed and the
// rest appended, then its last element while a link (plain readlink: GNU coreutils and BusyBox both have it). It
// prints the home, the work directory and the file, each resolved, one a line;
// the engine judges them. With $CREWLET_SWEEP_STAGED set it removes the staged
// leftovers beside a file in the home and out of the work directory. ONE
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
if [ -n "${` + homeSweepVar + `:-}" ]; then
	case $d/ in
	"$w"/*) ;;
	"$h"/*)
		for s in "$d"/` + hostStagedPrefix + `* "$d"/` + kubeStagedPrefix + `*; do
			if [ -f "$s" ] && [ ! -L "$s" ]; then rm -f "$s" || exit 1; fi
		done ;;
	esac
fi
printf '%s\n' ` + homeResolved + ` "$h" "$w" "$d/$b"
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

// resolve asks the box where rel's links lead ([homeResolveScript]): for a
// write sweeping the staged leftovers beside it, for a read caching the answer
// ([HomeFiles.target]). A target out of the home or in the work directory, or
// a loop, is refused; a box whose script failed leaves the access refused as
// it was, saying why.
func (h *HomeFiles) resolve(ctx context.Context, p, rel string, refused error, write bool) (string, error) {
	if !write {
		h.mu.Lock()
		delete(h.targets, rel)
		h.mu.Unlock()
	}
	env := map[string]string{homeAskedVar: h.spell(rel), homeDirVar: h.Home(), homeWorkVar: h.spell(h.work)}
	if write {
		env[homeSweepVar] = "1"
	}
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

// WriteFile implements [Sandbox] through the home file's links.
func (h *HomeFiles) WriteFile(ctx context.Context, p string, content []byte) error {
	if _, ok := h.linkable(p); ok {
		h.writing.Lock()
		defer h.writing.Unlock()
	}
	_, err := homeAccess(ctx, h, p, true, func(at string) (struct{}, error) {
		return struct{}{}, h.Sandbox.WriteFile(ctx, at, content)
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
		return h.Sandbox.WriteStream(ctx, p, content)
	}
	target, err := h.resolve(ctx, p, rel, err, true)
	switch {
	case err != nil:
		return err
	case target == rel:
		return h.Sandbox.WriteStream(ctx, p, content)
	}
	return h.Sandbox.WriteStream(ctx, h.spell(target), content)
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
