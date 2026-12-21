package sandbox

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
)

// THE TWIN'S LINKS, held to the file contract by sandboxtest's HomeFiles as
// every backend is: a twin with no links would certify a runner's home-file
// read no real box makes. Its accesses walk a path as a local box's root does
// (a relative link on the way is followed while it stays in the home, any
// other refused as leading out; a link or a special file at the path refused
// as what it is), and its Exec answers [homeResolveScript] from the same model.

// LinkInPlace puts a symbolic link at p whose target is as written, replacing
// what was there, as the box's own work would.
func (s *FakeSandbox) LinkInPlace(p, target string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at := s.clearLocked(p)
	s.links[at] = target
}

// PipeInPlace puts a named pipe at p, replacing what was there.
func (s *FakeSandbox) PipeInPlace(p string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at := s.clearLocked(p)
	s.specials[at] = "a named pipe"
}

// CloseInPlace closes the directory dir to the box's user, as a mode of 000
// does: no access passes it.
func (s *FakeSandbox) CloseInPlace(dir string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.shut[path.Clean(dir)] = true
}

// PeekInPlace is the file at p as the twin holds it, wherever p is, and
// whether there is one: no link on its way is followed.
func (s *FakeSandbox) PeekInPlace(p string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	got, ok := s.files[path.Clean(p)]
	return slices.Clone(got), ok
}

// clearLocked removes whatever is at p, and is p cleaned. s.mu is held.
func (s *FakeSandbox) clearLocked(p string) string {
	at := path.Clean(p)
	delete(s.files, at)
	delete(s.inodes, at)
	delete(s.edits, at)
	delete(s.links, at)
	delete(s.specials, at)
	return at
}

// linkLocked is the first link of at's components, and the rest of at after
// it. s.mu is held.
func (s *FakeSandbox) linkLocked(at string) (string, string, bool) {
	for i := 1; i <= len(at); i++ {
		if i < len(at) && at[i] != '/' {
			continue
		}
		if _, ok := s.links[at[:i]]; ok {
			return at[:i], at[i:], true
		}
	}
	return "", "", false
}

// landLocked is the file p names as a local box's contract reaches it, or
// that contract's refusal. Its walk is [kubeWay]'s, which is [os.Root]'s: a
// relative link on the way followed, an absolute one or one climbing above the
// home refused as leading out, past [boxLinkHops] a loop, a file on the way
// refused as what it is, a closed directory as closed, and for a write a link
// leading to nothing, named once the walk through it meets what is not there.
// s.mu is held.
func (s *FakeSandbox) landLocked(p string, write bool) (string, error) {
	at := path.Clean(p)
	outside := &PathRefusedError{Path: p, Refusal: PathOutside,
		err: errors.New("sandbox: " + wayOutWords(p, s.home))}
	if rel, ok := strings.CutPrefix(at, s.home+"/"); ok {
		w, rest, hops, dangling := s.home, strings.Split(rel, "/"), 0, ""
		for len(rest) > 1 {
			c := rest[0]
			rest = rest[1:]
			switch target, link := s.links[w+"/"+c]; {
			case c == "" || c == ".":
			case c == ".." && w == s.home:
				return "", outside
			case c == "..":
				w = path.Dir(w)
			case !link && s.onTheWayLocked(w+"/"+c) != "":
				return "", &NotRegularFileError{Path: w + "/" + c, Kind: s.onTheWayLocked(w + "/" + c),
					Write: write, OnTheWay: true}
			case !link && s.shut[w+"/"+c]:
				return "", &PathRefusedError{Path: p, Refusal: PathDenied, err: fmt.Errorf("sandbox: %s on the "+
					"way to %s is closed to the box's user by its permissions", w+"/"+c, p)}
			case !link && dangling != "" && !s.existsLocked(w+"/"+c):
				return "", &NotRegularFileError{Path: dangling, Kind: kindDangling, Write: true, OnTheWay: true}
			case !link:
				w += "/" + c
			case hops == boxLinkHops:
				return "", &PathRefusedError{Path: p, Refusal: PathLoops,
					err: fmt.Errorf("sandbox: %s leads through links that never end", p)}
			case path.IsAbs(target):
				return "", outside
			default:
				if write && dangling == "" && !s.existsLocked(w+"/"+c) {
					dangling = w + "/" + c
				}
				hops++
				rest = append(strings.Split(target, "/"), rest...)
			}
		}
		at = w + "/" + rest[0]
	}
	if _, ok := s.links[at]; ok {
		return "", &NotRegularFileError{Path: p, Kind: kindSymlink, Write: write}
	}
	if kind, ok := s.specials[at]; ok {
		return "", &NotRegularFileError{Path: p, Kind: kind, Write: write}
	}
	return at, nil
}

// kernelLinkHops is how many links one lookup follows before the kernel
// refuses it (Linux's SYMLOOP_MAX): the twin's `cd -P`, readlink and `[ -e ]`.
const kernelLinkHops = 40

// physLocked is p as the kernel resolves it: each link followed where the
// walk stands, ".." taken from there, never from the spelling. False where a
// component on the way is not a directory, or past [kernelLinkHops] links;
// its last element may be anything or nothing. s.mu is held.
func (s *FakeSandbox) physLocked(p string) (string, bool) {
	w, rest, hops := "/", strings.Split(p, "/"), 0
	for len(rest) > 0 {
		c := rest[0]
		rest = rest[1:]
		switch target, link := s.links[path.Join(w, c)]; {
		case c == "" || c == ".":
		case c == "..":
			w = path.Dir(w)
		case link:
			if hops++; hops > kernelLinkHops {
				return "", false
			}
			if path.IsAbs(target) {
				w = "/"
			}
			rest = append(strings.Split(target, "/"), rest...)
		case len(rest) > 0 && !s.dirLocked(path.Join(w, c)):
			return "", false
		default:
			w = path.Join(w, c)
		}
	}
	return w, true
}

// dirLocked is whether a directory stands at at, a link-free path: the root,
// the home and what leads to it, or where anything lies beneath, the twin
// keeping no empty directory. s.mu is held.
func (s *FakeSandbox) dirLocked(at string) bool {
	if _, file := s.files[at]; file || s.specials[at] != "" {
		return false
	}
	if _, link := s.links[at]; link {
		return false
	}
	return at == "/" || beneathOrAt(at, s.home) || anyBeneath(s.files, at) || anyBeneath(s.links, at) ||
		anyBeneath(s.specials, at)
}

// anyBeneath is whether one of held's names lies beneath the directory at.
func anyBeneath[V any](held map[string]V, at string) bool {
	for name := range held {
		if strings.HasPrefix(name, at+"/") {
			return true
		}
	}
	return false
}

// existsLocked is whether anything is at p, its links followed, as `[ -e ]`
// says. s.mu is held.
func (s *FakeSandbox) existsLocked(p string) bool {
	at, ok := s.physLocked(p)
	if !ok {
		return false
	}
	_, file := s.files[at]
	return file || s.specials[at] != "" || s.dirLocked(at)
}

// onTheWayLocked is what lies at at where it is not a directory: a file or a
// special one, or "" for a directory or nothing. s.mu is held.
func (s *FakeSandbox) onTheWayLocked(at string) string {
	if _, ok := s.files[at]; ok {
		return "a regular file"
	}
	return s.specials[at]
}

// followLocked is p with every link on it followed, as a shell's `cd -P` and
// readlink follow them, or true for one past [homeLinkHops]. s.mu is held.
func (s *FakeSandbox) followLocked(p string) (string, bool) {
	at := path.Clean(p)
	for hops := 0; ; hops++ {
		link, rest, ok := s.linkLocked(at)
		if !ok {
			return at, false
		}
		if hops == homeLinkHops {
			return "", true
		}
		target := s.links[link]
		if !path.IsAbs(target) {
			target = path.Join(path.Dir(link), target)
		}
		at = path.Clean(target + rest)
	}
}

// resolveHome answers [homeResolveScript] from the model, as a box's shell
// would: the asked file, the home and the work directory followed, and the
// staged leftovers beside a file in the home and out of the work directory
// removed where asked.
func (s *FakeSandbox) resolveHome(env map[string]string) ExecResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	file, loops := s.followLocked(env[homeAskedVar])
	if loops {
		return ExecResult{Stdout: homeLoops + "\n"}
	}
	home, _ := s.followLocked(env[homeDirVar])
	work, _ := s.followLocked(env[homeWorkVar])
	if dir := path.Dir(file); env[homeSweepVar] != "" && beneathOrAt(home, dir) && !beneathOrAt(work, dir) {
		for at := range s.files {
			base := path.Base(at)
			if path.Dir(at) == dir && (strings.HasPrefix(base, hostStagedPrefix) ||
				strings.HasPrefix(base, kubeStagedPrefix)) {
				s.clearLocked(at)
			}
		}
	}
	return ExecResult{Stdout: strings.Join([]string{homeResolved, home, work, file}, "\n") + "\n"}
}
