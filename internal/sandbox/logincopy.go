package sandbox

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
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
	if rec.Seed == "" || rec.At == "" || rec.At == at {
		return own
	}
	old := l.readOldPlace(home, rec.At)
	switch {
	case old.at == "" || old.at == at || slices.Contains(taken, old.at):
	case old.err == nil && !mayHoldLogin(rec.Rule, old.content): // settings alone, which stay
	case own.err != nil:
	case own.present && mayHoldLogin(rec.Rule, own.content):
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
		if seeded[rel].Seed == "" {
			continue
		}
		at, placeErr := l.loginPlace(home, rel)
		var unplaced *unplacedLoginError
		switch {
		case errors.As(placeErr, &unplaced) && !unplaced.inHome:
			left(rel, unplaced)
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
		held[rel] = boxCopy{loginFile: loginFile{at: rel, err: why}}
	}
	return held, nil
}

// copiesToDrop is the box's copy of each file of seeded for a drop ([dropLogin]), places
// being where their paths lead, and where the files lie that go beside those: the copy
// itself where it is at none of them, or one left beside it that is the seed to its
// digest still, and so the engine's. Any other beside it is somebody's: the home would be
// kept with a login, so that is an error.
//
// WHERE stepped SAYS that setup steps just ran, what they left is theirs: a file beside
// is passed by, and one the engine cannot read as a login is said and dropped from places.
func (l boxLayout) copiesToDrop(home *os.Root, places map[string]string, seeded map[string]seededCredential,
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
		switch b := c.beside; {
		case c.moved:
			left[rel] = c.at
		case b == nil:
		case b.err == nil && seedDigest(rec.Rule, b.content) == rec.Seed:
			left[rel] = b.at
		case stepped:
		case b.err != nil:
			return nil, nil, fmt.Errorf("sandbox: box %s keeps a file where its login lay before: %w", l.id, b.unread(rel))
		default:
			return nil, nil, fmt.Errorf("sandbox: box %s keeps a login at %s, where its %s lay before, that is not the one it was given",
				l.id, b.at, rel)
		}
		held[rel] = c
	}
	return held, left, nil
}
