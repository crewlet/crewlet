package sandbox

import (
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
// home refused as leading out, past [boxLinkHops] a loop, and a file on the
// way refused as what it is. s.mu is held.
func (s *FakeSandbox) landLocked(p string, write bool) (string, error) {
	at := path.Clean(p)
	outside := &PathRefusedError{Path: p, Refusal: PathOutside,
		err: fmt.Errorf("sandbox: %s leads out of the box's home %s", p, s.home)}
	if rel, ok := strings.CutPrefix(at, s.home+"/"); ok {
		w, rest, hops := s.home, strings.Split(rel, "/"), 0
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
			case !link:
				w += "/" + c
			case hops == boxLinkHops:
				return "", &PathRefusedError{Path: p, Refusal: PathLoops,
					err: fmt.Errorf("sandbox: %s leads through links that never end", p)}
			case path.IsAbs(target):
				return "", outside
			default:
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
