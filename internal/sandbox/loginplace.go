package sandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/crewlet/crewlet/internal/hostbox"
)

// unplacedLoginError is a login path of a box that names no file the engine may
// take for its own: what is there is never read, written back or removed, and the
// launch's login is kept out ([droppedLogin.keptOut]).
type unplacedLoginError struct {
	path, why string
	// inHome is one that may hold a login in the home all the same, which the engine
	// cannot get at: a box is not kept with it ([dropLogin]).
	inHome bool
}

func (e *unplacedLoginError) Error() string { return e.path + " " + e.why }

// loginPlace is where rel, a harness's login path, really lies in the box's home,
// opened as home: the path with every link on it followed AS THE BOX FOLLOWS THEM,
// so an absolute one to the home by the name the box has for it stays in the home.
// The rule is the home files' ([homeResolveScript]), walked from here since a box's
// end has nothing left to ask: from the first element not there on, the rest is
// appended, so a link to nothing answers what it names. A volume mounted in the home is
// out of it, since the host sees only the directory beneath ([volumesRecord]).
//
// The answer holds no link, and is opened through home again: one put there since is
// refused by that open, never followed out. An [unplacedLoginError] says why there
// is none; any other error is the home's own.
func (l boxLayout) loginPlace(home *os.Root, rel string) (string, error) {
	top := l.seenHome
	if top == "" {
		resolved, err := filepath.EvalSymlinks(l.home())
		if err != nil {
			return "", err
		}
		top = resolved
	}
	at, hops, rest := top, 0, strings.Split(filepath.ToSlash(rel), "/")
	nothing := func(why string) (string, error) { // of the home, and so of the engine's
		return "", &unplacedLoginError{path: rel, why: why}
	}
	unplaced := func(why string) (string, error) {
		return "", &unplacedLoginError{path: rel, why: why, inHome: beneathOrAt(top, at)}
	}
	for len(rest) > 0 {
		part := rest[0]
		rest = rest[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			at = filepath.Dir(at)
			continue
		}
		next := filepath.Join(at, part)
		if in, _ := strings.CutPrefix(next, strings.TrimSuffix(top, "/")+"/"); l.volumeAt(in) != "" {
			return nothing("lies in a volume mounted at ~/" + l.volumeAt(in))
		}
		mode, target, err := l.look(home, top, next)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			if strings.Contains("/"+strings.Join(rest, "/")+"/", "/../") {
				return unplaced("leads through " + next + ", which is not there")
			}
			at, rest = filepath.Join(append([]string{next}, rest...)...), nil
			continue
		case errors.Is(err, syscall.ENAMETOOLONG):
			return nothing("leads through a name too long for a file: " + next)
		case holdsNoLogin(err) || err != nil && !beneathOrAt(top, at):
			// OUT OF THE HOME WHATEVER THE ERROR, which says nothing of the home itself.
			return unplaced(fmt.Sprintf("cannot be followed past %s: %v", next, err))
		case err != nil:
			return "", err
		case mode&fs.ModeSymlink != 0:
			if hops++; hops > linkHops() {
				return nothing("leads round in a loop of links, or through more of them than the system follows")
			}
			if strings.Contains(target, "\n") {
				return unplaced("leads through a link whose target holds a newline")
			}
			if filepath.IsAbs(target) {
				at = string(filepath.Separator)
			}
			rest = append(strings.Split(filepath.ToSlash(target), "/"), rest...)
			continue
		case !mode.IsDir() && len(rest) > 0:
			return nothing("leads through " + next + ", which is no directory")
		}
		at = next
	}
	place, within := strings.CutPrefix(at, strings.TrimSuffix(top, "/")+"/")
	switch {
	case !within:
		return unplaced("leads out of the box's home, to " + at)
	case beneathOrAt(metaName, place) && !beneathOrAt(metaName, rel): // where OpenCode's own is
		return unplaced("leads into ~/" + metaName + ", the engine's own directory")
	}
	l.loginStepped(loginPlaced)
	return place, nil
}

// look is what lies at at, a path as the box names it whose directory holds no
// link, and where it leads if it is one: through home, the home top names, where it
// is in it. Beyond the home a direct box sees what the engine does; a container has
// directories of its own, of which only those above its home are known.
func (l boxLayout) look(home *os.Root, top, at string) (fs.FileMode, string, error) {
	lstat, readlink, name := os.Lstat, os.Readlink, at
	if rel, within := strings.CutPrefix(at, strings.TrimSuffix(top, "/")+"/"); within {
		lstat, readlink, name = home.Lstat, home.Readlink, rel
	} else if at == top || strings.HasPrefix(top, strings.TrimSuffix(at, "/")+"/") {
		return fs.ModeDir, "", nil
	} else if l.seenHome != "" {
		return 0, "", errBoxesOwn
	}
	info, err := lstat(name)
	if err != nil || info.Mode()&fs.ModeSymlink == 0 {
		return modeOf(info), "", err
	}
	target, err := readlink(name)
	return info.Mode(), target, err
}

// errBoxesOwn is a path of a container's that is none of its home's.
var errBoxesOwn = errors.New("it is out of the box's home, where the engine host sees nothing of it")

func modeOf(info fs.FileInfo) fs.FileMode {
	if info == nil {
		return 0
	}
	return info.Mode()
}

// linkHops is how many links the system follows on one path ([homeLinkHops]).
func linkHops() int {
	if runtime.GOOS == "darwin" {
		return homeLinkHopsDarwin
	}
	return homeLinkHops
}

// holdsNoLogin reports whether err says that a path holds no file the engine can
// read as a login, whatever is there, rather than that the home failed.
func holdsNoLogin(err error) bool {
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, ErrNotRegularFile) ||
		errors.Is(err, hostbox.ErrCredentialTooLarge) || errors.Is(err, syscall.ENOTDIR) ||
		errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENAMETOOLONG) || leftRoot(err)
}

// movedSince reports whether err, of an open at a login's place, says that a link is
// there now, or on the way out of the home: the box put it there since.
func movedSince(err error) bool {
	var irregular *NotRegularFileError
	return leftRoot(err) || errors.As(err, &irregular) && irregular.Kind == kindSymlink
}

// loginMoved is rel's [unplacedLoginError] where its place changed under the engine.
func loginMoved(rel string) *unplacedLoginError {
	return &unplacedLoginError{path: rel, why: "was made a link while the engine was at it", inHome: true}
}

// readLogin reads the login file at rel where it lies ([boxLayout.loginPlace]), false
// where it holds none.
func (l boxLayout) readLogin(home *os.Root, rel string) ([]byte, bool, error) {
	at, err := l.loginPlace(home, rel)
	if err != nil {
		return nil, false, err
	}
	content, present, err := readBoxFile(home, at)
	if movedSince(err) {
		return nil, false, loginMoved(rel)
	}
	return content, present, err
}

// placed is where each of names, login paths, lies, less those that lie nowhere the
// engine may touch, said each. But where strict one that may hold a login in the home
// all the same is an error.
func (l boxLayout) placed(home *os.Root, names []string, strict bool) (map[string]string, error) {
	places := map[string]string{}
	for _, rel := range names {
		at, err := l.loginPlace(home, rel)
		var unplaced *unplacedLoginError
		switch {
		case errors.As(err, &unplaced) && (!strict || !unplaced.inHome):
			l.saysUnplaced(rel, unplaced)
		case err != nil:
			return nil, fmt.Errorf("sandbox: following %s in box %s: %w", rel, l.id, err)
		default:
			places[rel] = at
		}
	}
	return places, nil
}

// saysUnplaced logs that rel is left alone, and why.
func (l boxLayout) saysUnplaced(rel string, why *unplacedLoginError) {
	localLog.Warn("local_sandbox_credential_linked_out", "sandbox_id", l.id, "file", rel, "reason", why.Error(),
		"detail", "what the path leads to is not the engine's, so it is not read, written back or removed")
}
