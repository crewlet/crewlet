package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/hostbox"
)

// loginFile is one file of a login as it lies in a box's home.
type loginFile struct {
	at      string // where, "" for nowhere
	content []byte
	present bool
	err     error // why what may lie there could not be read
}

// boxCopy is what a box holds of one file of the login it was given. WHICH FILE THAT IS
// is chosen here alone, for the write-back, the values a session is scrubbed of and the
// removal: the one the file's path leads to, where that may hold a login; else the one
// where the login was put ([seededCredential.At]), which a run leaves behind that changes
// the way there and signs in on.
type boxCopy struct {
	loginFile
	// moved says that it is not at the file's path but where the login was put.
	moved bool
	// nowhere says that the path leads to no place the engine reads, and none is left
	// where the login was put, so what the copy says is not known.
	nowhere bool
	// beside is a file that may be a login too, where this one was put before: Claude Code
	// writes a refreshed login as a file in a link's place (measured on 2.1.357), and
	// leaves the one the link led to. Nil for none.
	beside *loginFile
}

// elsewhere is the file of c that is not at the login's path, nil for none.
func (c boxCopy) elsewhere() *loginFile {
	if c.moved {
		return &c.loginFile
	}
	return c.beside
}

// copyOf is the box's copy of rel, by its record rec, at being where its path leads now,
// "" for no place, and taken where every file's path does: a file there is that one's.
func (l boxLayout) copyOf(home *os.Root, rel, at string, rec seededCredential, taken []string) boxCopy {
	own := boxCopy{nowhere: at == ""}
	if own.at = at; at != "" {
		own.content, own.present, own.err = readBoxFile(home, at)
		if own.err == nil && !own.present {
			own.err = l.leadsStill(home, rel, at) // NOTHING THERE may be a way changed since
		}
	}
	if rec.At == "" || rec.At == at {
		return own
	}
	old := l.readOldPlace(home, rec.At)
	switch {
	case old.at == "" || old.at == at || slices.Contains(taken, old.at):
	case old.err == nil && !mayHoldLogin(rec.Rule, old.content): // settings alone, which stay
	case rec.Seed == "" || own.err != nil || own.present && mayHoldLogin(rec.Rule, own.content):
		own.beside = &old
	default:
		return boxCopy{loginFile: old, moved: true}
	}
	return own
}

// leadsStill is nil where rel's path still leads to at.
func (l boxLayout) leadsStill(home *os.Root, rel, at string) error {
	now, err := l.loginPlace(home, rel)
	if err == nil && now != at {
		return loginMoved(rel)
	}
	return err
}

// readOldPlace reads what lies at old, where a login was put, with the links now on
// the way there followed ([boxLayout.loginPlace]).
func (l boxLayout) readOldPlace(home *os.Root, old string) loginFile {
	file := loginFile{at: old}
	if l.volumeAt(old) == "" { // else the host's directory beneath it, where the login was put
		var unplaced *unplacedLoginError
		at, err := l.loginPlace(home, old)
		if errors.As(err, &unplaced) && !unplaced.inHome {
			return loginFile{}
		} else if err != nil {
			file.err = err
			return file
		}
		file.at = at
	}
	file.content, file.present, file.err = readBoxFile(home, file.at)
	if file.err == nil && !file.present {
		return loginFile{}
	}
	return file
}

// unread is why rel's copy at f could not be read, said of the box's change to it where
// it was made a link since ([loginMoved]).
func (f loginFile) unread(rel string) error {
	if movedSince(f.err) {
		return loginMoved(rel)
	}
	return fmt.Errorf("%s, at %s, may hold a login, and could not be read: %w", rel, f.at, f.err)
}

// copies is the box's copy of each file of seeded, its record, as a box that ends or is
// asked for its values has it; none where its home is gone. Each whose path leads out of
// the home is told to left.
func (l boxLayout) copies(seeded map[string]seededCredential, left func(string, *unplacedLoginError)) (map[string]boxCopy, error) {
	home, err := l.openHome()
	if absent(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	defer func() { _ = home.Close() }()
	places, shut := map[string]string{}, map[string]error{}
	for _, rel := range slices.Sorted(maps.Keys(seeded)) {
		if seeded[rel].Seed == "" && seeded[rel].At == "" {
			continue
		}
		at, placeErr := l.loginPlace(home, rel)
		var unplaced *unplacedLoginError
		switch {
		case errors.As(placeErr, &unplaced) && !unplaced.inHome:
			if seeded[rel].Seed != "" {
				left(rel, unplaced)
			}
		case placeErr != nil:
			shut[rel] = placeErr
			continue
		}
		places[rel] = at
	}
	held, taken := map[string]boxCopy{}, slices.Collect(maps.Values(places))
	for rel, at := range places {
		held[rel] = l.copyOf(home, rel, at, seeded[rel], taken)
	}
	for rel, why := range shut {
		held[rel] = boxCopy{loginFile: loginFile{at: rel, err: why}, beside: l.copyOf(home, rel, "", seeded[rel], taken).elsewhere()}
	}
	return held, nil
}

// copiesToDrop is the box's copy of each file of seeded for a drop ([dropLogin]), places
// being where their paths lead, and where the files lie that go beside those: the copy
// itself where it is at none of them, or one left beside it that is known, and so the
// engine's ([boxLayout.known]). Any other beside it is somebody's: the home would be kept
// with a login, so that is an error.
//
// WHERE stepped SAYS that setup steps just ran, what they left is theirs: a file beside is
// passed by, and one the engine cannot read as a login is said and dropped from places.
// The drop marks the box for either ([boxLayout.leave]).
func (l boxLayout) copiesToDrop(ctx context.Context, home *os.Root, places map[string]string, seeded map[string]seededCredential,
	stepped bool) (map[string]boxCopy, map[string]string, error) {

	theirs := func(err error) bool {
		var unplaced *unplacedLoginError
		return stepped && (holdsNoLogin(err) || errors.As(err, &unplaced))
	}
	held, left, taken := map[string]boxCopy{}, map[string]string{}, slices.Collect(maps.Values(places))
	for _, rel := range slices.Sorted(maps.Keys(seeded)) {
		rec, at := seeded[rel], places[rel]
		c := l.copyOf(home, rel, at, rec, taken)
		if at != "" && !c.moved && theirs(c.err) {
			l.saysUnplaced(rel, &unplacedLoginError{path: rel, why: "holds nothing that reads as a login: " + c.err.Error(), inHome: true})
			delete(places, rel)
			c = l.copyOf(home, rel, "", rec, taken)
		}
		if theirs(c.err) {
			c = boxCopy{nowhere: true}
		}
		if c.moved {
			left[rel] = c.at
		} else if b := c.beside; b != nil {
			same, err := l.known(ctx, home, *b, rec, c)
			switch {
			case err != nil:
				return nil, nil, err
			case same:
				left[rel] = b.at
			case !stepped:
				return nil, nil, l.keeps(rel, *b)
			}
		}
		held[rel] = c
	}
	return held, left, nil
}

// known reports whether f, where a login lay before by its record rec, is a copy whose
// going loses nothing: of what the box was given, of c, the box's copy at the path, or of
// the shared login as it is now, for which one that cannot be read counts as none. AN
// ERROR IS NO ANSWER, its lock held by another writer or the launch over: whoever asks
// again may get one, so nothing is settled by it. THE
// PATH'S OWN FILE BY ANOTHER NAME IS NO COPY: a hard link, or another spelling where the
// file system ignores case, by which the login in use would go.
func (l boxLayout) known(ctx context.Context, home *os.Root, f loginFile, rec seededCredential, c boxCopy) (bool, error) {
	if f.err != nil || oneFile(home, f.at, c.at) {
		return false, nil
	}
	digest := seedDigest(rec.Rule, f.content)
	switch {
	case digest == "":
		return false, nil
	case digest == rec.Seed, !c.moved && c.err == nil && c.present && digest == seedDigest(rec.Rule, c.content):
		return true, nil
	}
	dir, name := filepath.Split(rec.Source)
	unlock, err := hostbox.LockCredentials(ctx, filepath.Clean(dir))
	if err != nil {
		return false, fmt.Errorf("sandbox: asking whether what lies at %s in box %s, where its login lay before, is a "+
			"copy of the shared login: %w", f.at, l.id, err)
	}
	defer unlock()
	shared, err := hostbox.ReadCredentials(filepath.Clean(dir), []string{name})
	content, present := shared[name]
	return err == nil && present && digest == seedDigest(rec.Rule, content), nil
}

// oneFile reports whether a and b, places in a box's home, are names of one file.
func oneFile(home *os.Root, a, b string) bool {
	one, err := home.Lstat(a)
	other, otherErr := home.Lstat(b)
	return err == nil && otherErr == nil && os.SameFile(one, other)
}

// keeps is the error of a box that would be kept, or continued in, with f, where its
// login rel lay before.
func (l boxLayout) keeps(rel string, f loginFile) error {
	if f.err != nil {
		return fmt.Errorf("sandbox: box %s keeps a file where its login lay before: %w", l.id, f.unread(rel))
	}
	return fmt.Errorf("sandbox: box %s keeps a login at %s, where its %s lay before, that is no copy it can take out", l.id, f.at, rel)
}

// leave settles was, where rel's login lay by its entry rec, before the box's record names
// it no more: A PLACE LEAVES THE RECORD CLEAN, or the box is marked. Clean is nothing
// there, settings alone, or a file at one of done, which the caller answers for. Any other
// may hold a login: an error, but where stepped says that setup steps just ran, and may
// have left it, the launch goes on and the box is marked not to be kept ([leftLogins]).
func (l boxLayout) leave(home *os.Root, rel, was string, rec seededCredential, done []string, stepped bool) error {
	if was == "" {
		return nil
	}
	f := l.readOldPlace(home, was)
	if f.at == "" || slices.Contains(done, f.at) || f.err == nil && !mayHoldLogin(rec.Rule, f.content) {
		return nil
	}
	if !stepped {
		return l.keeps(rel, f)
	}
	left, err := l.leftLogins()
	if err != nil {
		return err
	}
	digest := ""
	if f.err == nil {
		digest = digestOf(f.content)
	}
	if had, marked := left[f.at]; marked && had == digest {
		return nil
	}
	if left == nil {
		left = leftLogins{}
	}
	left[f.at] = digest
	blob, err := json.Marshal(left)
	if err == nil {
		err = writeRecord(l, leftLoginsRecord, blob)
	}
	if err != nil {
		return fmt.Errorf("sandbox: marking box %s for what lies where its login lay: %w", l.id, err)
	}
	localLog.Warn("local_sandbox_credential_passed_by", "sandbox_id", l.id, "file", rel, "at", f.at,
		"detail", "the login lay there before, and what is there now may be one, and is none the engine knows or can take out: it "+
			"stays, a refresh in it is not written back, and the box is not kept for a next turn or launch")
	return nil
}

// leftLogins is a box's MARK that it is not to be kept or continued in: each file that may
// hold a login where one of the engine's lay, passed by after setup steps ([boxLayout.leave]),
// by its place in the home, with the digest of what it held, "" for one that did not read.
//
// A RECORD OF ITS OWN, since the login's goes, or is written anew, as the login is kept out
// or put in. Never cleared: the box ends with it. A build that does not know it keeps such
// a box, and scrubs its session of what lies at the login's path and place alone.
type leftLogins map[string]string

// leftLogins reads the box's mark, nil for none.
func (l boxLayout) leftLogins() (leftLogins, error) {
	blob, err := readRecord(l, leftLoginsRecord)
	if absent(err) {
		return nil, nil
	}
	var left leftLogins
	if err == nil {
		err = json.Unmarshal(blob, &left)
	}
	if err != nil {
		return nil, fmt.Errorf("sandbox: reading what box %s was marked for: %w", l.id, err)
	}
	return left, nil
}

// errMarkedBox is a box not to be kept or continued in, for good: marked so
// ([leftLogins]), or one whose own files refuse its login's removal ([refusedLogin]).
var errMarkedBox = errors.New("sandbox: the box is not to be kept or continued in")

// refusedLogin is err, what taking a login out of a box at rest came to, as [errMarkedBox]
// where the box's own files refuse it: nothing runs there before a next turn's take, which
// would be refused alike.
func refusedLogin(err error) error {
	if errors.Is(err, fs.ErrPermission) {
		return fmt.Errorf("%w: %w", errMarkedBox, err)
	}
	return err
}

// unmarked is [errMarkedBox] where the box is marked.
func (l boxLayout) unmarked() error {
	left, err := l.leftLogins()
	if err != nil {
		return err
	}
	if len(left) > 0 {
		return fmt.Errorf("%w: box %s, for what may be a login at %s, where its own lay before", errMarkedBox,
			l.id, strings.Join(slices.Sorted(maps.Keys(left)), ", "))
	}
	return nil
}

// contents is what the files of left hold, for the scrub of a session: an error where one
// does not read, is gone or is another since, so what it held is not known.
func (l boxLayout) contents(left leftLogins) ([][]byte, error) {
	if len(left) == 0 {
		return nil, nil
	}
	home, err := l.openHome()
	if err != nil {
		return nil, err
	}
	defer func() { _ = home.Close() }()
	var found [][]byte
	for _, at := range slices.Sorted(maps.Keys(left)) {
		f := l.readOldPlace(home, at)
		if f.err != nil || !f.present || digestOf(f.content) != left[at] {
			return nil, fmt.Errorf("what may be a login lay at %s as the box was marked, and does not read as it was: %w",
				at, errors.Join(f.err, errLeftChanged))
		}
		found = append(found, f.content)
	}
	return found, nil
}

// errLeftChanged says that a file a box was marked for is not what it was.
var errLeftChanged = errors.New("it is unread, gone or changed")
