package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/hostbox"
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

// PlantInPlace puts a file holding content at p, wherever p is, replacing
// what was there, as the person's own files stand beyond the home.
func (s *FakeSandbox) PlantInPlace(p string, content []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.replaceLocked(s.clearLocked(p), slices.Clone(content))
}

// ChmodInPlace gives the file or directory at p mode, as chmod does: a file
// whose mode grants no write is one no home file's write replaces, and a
// directory without its owner's (the box's user's) write is one no write
// stages in.
func (s *FakeSandbox) ChmodInPlace(p string, mode fs.FileMode) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.modes[path.Clean(p)] = mode
}

// ModeInPlace is the mode at p: as [FakeSandbox.ChmodInPlace] left it, else
// the box's own, 0700 for a directory and 0600 for anything else.
func (s *FakeSandbox) ModeInPlace(p string) fs.FileMode {
	s.mu.Lock()
	defer s.mu.Unlock()
	p = path.Clean(p)
	if mode, ok := s.modes[p]; ok {
		return mode
	}
	if s.dirLocked(p) {
		return hostbox.DirMode
	}
	return hostbox.FileMode
}

// readOnlyLocked is whether p stands with a mode that grants no write.
func (s *FakeSandbox) readOnlyLocked(p string) bool {
	mode, ok := s.modes[path.Clean(p)]
	return ok && mode&0o222 == 0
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

// errHomeUnresolved is a [homeResolveScript] that exits 1: a lookup it
// relies on failed, or a link out of the root.
var errHomeUnresolved = errors.New("sandbox: the twin's resolution failed")

// errHomeLoops is a [homeResolveScript] that counted past [homeLinkHops].
var errHomeLoops = errors.New("sandbox: the twin's resolution looped")

// homeResolution is one run of [homeResolveScript] over the twin's model,
// step for step: the kernel's own lookups (`cd -P`, `[ -L ]`, readlink) as
// [FakeSandbox.physLocked] makes them, and n the links the script follows
// itself, counted as its n is. s.mu is held.
type homeResolution struct {
	s *FakeSandbox
	n int
}

// shellDir and shellBase are ${x%/*} and ${x##*/}.
func shellDir(x string) string {
	if i := strings.LastIndex(x, "/"); i >= 0 {
		return x[:i]
	}
	return x
}

func shellBase(x string) string { return x[strings.LastIndex(x, "/")+1:] }

// trimSlash is the script's `case $_d in */)`: one trailing slash dropped,
// the root kept.
func trimSlash(d string) string {
	if trimmed, cut := strings.CutSuffix(d, "/"); cut {
		if trimmed == "" {
			return "/"
		}
		return trimmed
	}
	return d
}

// hop counts one link the script follows itself.
func (r *homeResolution) hop() error {
	if r.n++; r.n > homeLinkHops {
		return errHomeLoops
	}
	return nil
}

// real is the script's real(): d's longest prefix `cd -P` enters, a link
// leading to nothing followed by readlink, and the rest appended.
func (r *homeResolution) real(d string) (string, error) {
	if d == "" {
		d = "/"
	}
	d, rest := trimSlash(d), ""
	for {
		if at, ok := r.s.cdLocked(d); ok {
			if at == "/" {
				at = ""
			}
			return at + rest, nil
		}
		if d == "/" {
			return "", errHomeUnresolved
		}
		if target, ok := r.s.readlinkLocked(d); ok {
			if err := r.hop(); err != nil {
				return "", err
			}
			if !path.IsAbs(target) {
				target = shellDir(d) + "/" + target
			}
			d = trimSlash(target)
			continue
		}
		rest = "/" + shellBase(d) + rest
		if d = shellDir(d); d == "" {
			d = "/"
		}
	}
}

// cdLocked is where `cd -P d && pwd -P` lands, and whether it does: a
// directory, every link on the way followed. s.mu is held.
func (s *FakeSandbox) cdLocked(d string) (string, bool) {
	at, ok := s.physLocked(d)
	return at, ok && s.dirLocked(at)
}

// readlinkLocked is the target of the link at p, its directory resolved by
// the kernel and its last element not followed, and whether one is there,
// as `[ -L p ]` and readlink answer. s.mu is held.
func (s *FakeSandbox) readlinkLocked(p string) (string, bool) {
	base := shellBase(p)
	if base == "" || base == "." || base == ".." {
		return "", false
	}
	dir, ok := s.cdLocked(shellDir(p))
	if !ok {
		return "", false
	}
	target, ok := s.links[path.Join(dir, base)]
	return target, ok
}

// resolve is the script's answer for the asked file: its directory by real,
// then its last element while a link.
func (r *homeResolution) resolve(p string) (string, error) {
	d, err := r.real(shellDir(p))
	if err != nil {
		return "", err
	}
	b := shellBase(p)
	for {
		target, ok := r.s.readlinkLocked(d + "/" + b)
		if !ok {
			return d + "/" + b, nil
		}
		if err = r.hop(); err != nil {
			return "", err
		}
		if !path.IsAbs(target) {
			target = d + "/" + target
		}
		switch tb := shellBase(target); tb {
		case "", ".", "..":
			var got string
			if got, err = r.real(target); err != nil {
				return "", err
			}
			d, b = shellDir(got), shellBase(got)
		default:
			if d, err = r.real(shellDir(target)); err != nil {
				return "", err
			}
			b = tb
		}
	}
}

// resolveHome answers [homeResolveScript] from the model as a box's shell
// would ([homeResolution]): the asked file, the home and the work directory
// resolved.
func (s *FakeSandbox) resolveHome(env map[string]string) ExecResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := &homeResolution{s: s}
	file, err := r.resolve(env[homeAskedVar])
	var home, work string
	if err == nil {
		home, err = r.real(env[homeDirVar])
	}
	if err == nil {
		work, err = r.real(env[homeWorkVar])
	}
	switch {
	case errors.Is(err, errHomeLoops):
		return ExecResult{Stdout: homeLoops + "\n"}
	case err != nil:
		return ExecResult{ExitCode: 1, Stderr: err.Error()}
	}
	return ExecResult{Stdout: strings.Join([]string{homeResolved, home, work, file}, "\n") + "\n"}
}

// dropRecord answers [homeDropScript] as `rm -f` does: whatever but a
// directory stands at the record, its directory resolved by the kernel.
func (s *FakeSandbox) dropRecord(env map[string]string) ExecResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	record := env[homeRecordVar]
	if dir, ok := s.cdLocked(path.Dir(record)); ok && !s.dirLocked(path.Join(dir, path.Base(record))) {
		s.clearLocked(path.Join(dir, path.Base(record)))
	}
	return ExecResult{}
}

// clearStaged answers [homeClearScript] from the model: refused where the
// records' directory is not physically where it is asked to be, else each
// regular record's stage removed where it is a regular file of that name in
// its directory (absolute, or relative to the home), resolved as the kernel
// does and physically out of the work directory, then every file among the
// records. A link among them is in the model's links, never its files, so it
// is passed over, as the script does.
func (s *FakeSandbox) clearStaged(env map[string]string) ExecResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	home, ok := s.cdLocked(env[homeDirVar])
	if !ok {
		return ExecResult{ExitCode: 1}
	}
	dir, ok := s.cdLocked(env[homeRecordsVar])
	switch {
	case !ok:
		return ExecResult{Stdout: homeCleared + "\n"}
	case dir != path.Join(home, env[homeRecordsAt]):
		return ExecResult{Stdout: kubeOutside + "\n"}
	}
	work := path.Join(home, path.Dir(env[homeRecordsAt]))
	for record, said := range s.files {
		if path.Dir(record) != dir {
			continue
		}
		stage := string(said)
		if !path.IsAbs(stage) {
			stage = home + "/" + stage
		}
		if base := path.Base(stage); !strings.HasPrefix(path.Base(record), ".") &&
			strings.HasPrefix(base, homeStagedPrefix) && len(base) > len(homeStagedPrefix) {
			if at, ok := s.cdLocked(path.Dir(stage)); ok && !beneathOrAt(work, at) {
				if _, file := s.files[path.Join(at, base)]; file {
					s.clearLocked(path.Join(at, base))
				}
			}
		}
		s.clearLocked(record)
	}
	return ExecResult{Stdout: homeCleared + "\n"}
}

// beyondLocked is the file p, absolute and beyond the home, as the kernel
// reaches it and [beyondWay] walks it: every link on the way followed, an
// absolute one from the root, past [homeLinkHops] a loop; anything but a
// directory on the way refused as what it is, a closed directory as closed;
// a link or a special file at p refused as what it is. s.mu is held.
func (s *FakeSandbox) beyondLocked(p string, write bool) (string, error) {
	at, err := s.beyondWayLocked(p, write)
	if err != nil {
		return "", err
	}
	return at, s.beyondAtLocked(at, write)
}

// beyondWayLocked is [FakeSandbox.beyondLocked]'s walk of p's way alone, its
// last element not looked at.
func (s *FakeSandbox) beyondWayLocked(p string, write bool) (string, error) {
	w, rest, hops := "/", strings.Split(path.Clean(p), "/"), 0
	for len(rest) > 1 {
		c := rest[0]
		rest = rest[1:]
		at := path.Join(w, c)
		switch target, link := s.links[at]; {
		case c == "" || c == ".":
		case c == "..":
			w = path.Dir(w)
		case link:
			if hops++; hops > homeLinkHops {
				return "", beyondLoops(s.id, p)
			}
			if path.IsAbs(target) {
				w = "/"
			}
			rest = append(strings.Split(target, "/"), rest...)
		case s.onTheWayLocked(at) != "":
			return "", &NotRegularFileError{Path: at, Kind: s.onTheWayLocked(at), Write: write, OnTheWay: true}
		case s.shut[at]:
			return "", &PathRefusedError{Path: p, Refusal: PathDenied, err: fmt.Errorf("sandbox: box %s may not "+
				"reach %s: %s on its way is closed to the box's user by its permissions", s.id, p, at)}
		default:
			w = at
		}
	}
	return path.Join(w, rest[0]), nil
}

// beyondAtLocked refuses a link or a special file at at, the walked path's
// last element, as what it is.
func (s *FakeSandbox) beyondAtLocked(at string, write bool) error {
	if _, ok := s.links[at]; ok {
		return &NotRegularFileError{Path: at, Kind: kindSymlink, Write: write}
	}
	if kind, ok := s.specials[at]; ok {
		return &NotRegularFileError{Path: at, Kind: kind, Write: write}
	}
	return nil
}

// OpenWholeOutside is [FakeSandbox.OpenWhole] of p beyond the home.
func (s *FakeSandbox) OpenWholeOutside(_ context.Context, p string) (io.ReadCloser, int64, error) {
	if _, err := beyondPath(p); err != nil {
		return nil, 0, err
	}
	return s.openWhole(p, s.beyondLocked)
}

// OpenFileOutside is [FakeSandbox.OpenFile] of p beyond the home, read as a
// backend streams it: front to back, to the end the file has when the read
// gets there ([fakeGrowing]).
func (s *FakeSandbox) OpenFileOutside(_ context.Context, p string) (io.ReadCloser, error) {
	if _, err := beyondPath(p); err != nil {
		return nil, err
	}
	content, at, err := s.contentBy(p, s.beyondLocked)
	if err != nil {
		return nil, err
	}
	at = path.Clean(at)
	s.mu.Lock()
	_, there := s.files[at]
	inode, edits := s.inodes[at], s.edits[at]
	s.mu.Unlock()
	return fakeBody{Reader: s.delivering(&fakeGrowing{box: s, path: at, inode: inode, last: content}), box: s,
		path: at, absent: !there, inode: inode, edits: edits, opened: content, n: int64(len(content))}, nil
}

// fakeGrowing reads the twin's file at path from its start as it grows: the
// file its open opened (inode), as an open file is, never a later one at path.
type fakeGrowing struct {
	box   *FakeSandbox
	path  string
	inode uint64
	off   int
	last  []byte
}

func (g *fakeGrowing) Read(b []byte) (int, error) {
	g.box.mu.Lock()
	if now, there := g.box.files[g.path]; there && g.box.inodes[g.path] == g.inode {
		g.last = now
	}
	content := g.last
	g.box.mu.Unlock()
	if g.off >= len(content) {
		return 0, io.EOF
	}
	n := copy(b, content[g.off:])
	g.off += n
	return n, nil
}

// OpenTailOutside is [FakeSandbox.OpenTail] of p beyond the home.
func (s *FakeSandbox) OpenTailOutside(_ context.Context, p string, n int64) (io.ReadCloser, int64, error) {
	if _, err := beyondPath(p); err != nil {
		return nil, 0, err
	}
	return s.openTail(p, n, s.beyondLocked)
}

// OpenRangeOutside is [FakeSandbox.OpenRange] of p beyond the home.
func (s *FakeSandbox) OpenRangeOutside(_ context.Context, p string, off, n int64) (io.ReadCloser, int64, error) {
	if _, err := beyondPath(p); err != nil {
		return nil, 0, err
	}
	return s.openRange(p, off, n, s.beyondLocked)
}

// WriteOutsideStaged is [FakeSandbox.WriteStreamStaged] of p beyond the
// home, refused as the backends refuse it and in their order: its way, a
// directory the box's user cannot write (the nearest that stands where the
// directory would be made), a file whose mode grants no write, anything but
// a file, a stage taken.
func (s *FakeSandbox) WriteOutsideStaged(ctx context.Context, p string, content io.Reader, stage string) error {
	if _, _, err := beyondStaged(p, stage); err != nil {
		return err
	}
	check := func() (string, error) {
		at, err := s.beyondWayLocked(p, true)
		if err != nil {
			return "", err
		}
		dir := path.Dir(at)
		standing := dir
		for standing != "/" && !s.dirLocked(standing) {
			standing = path.Dir(standing)
		}
		if mode, ok := s.modes[standing]; ok && mode&0o200 == 0 {
			return "", beyondUnwritable(s.id, p, dir)
		}
		if s.readOnlyLocked(at) {
			return "", readOnlyRefused(s.id, at)
		}
		if err := s.beyondAtLocked(at, true); err != nil {
			return "", err
		}
		_, link := s.links[path.Clean(stage)]
		if link || s.existsLocked(stage) {
			return "", fmt.Errorf("sandbox: %s is taken, so a write of %s cannot stage there", stage, p)
		}
		return at, nil
	}
	s.mu.Lock()
	_, refused := check()
	s.mu.Unlock()
	if refused != nil {
		return refused
	}
	got, err := io.ReadAll(readUnder(ctx, content))
	if err != nil {
		return fmt.Errorf("sandbox: write %s: %w", p, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	at, err := check()
	if err != nil {
		return err
	}
	if len(got) == 0 {
		got = nil
	}
	s.replaceLocked(at, got)
	return nil
}
