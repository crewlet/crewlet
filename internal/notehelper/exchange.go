package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// exchange replaces a file other programs save as they like, which take no lock, WITHOUT WRITING OVER ANYTHING: its next
// text is staged beside it, and the two change places in one step, so the file is never missing or half written. WHAT CAME OUT
// DECIDES, not the last look before: anything but the text it was made from was saved in between, and goes back.
//
// ONCE THE TWO CHANGED PLACES THE STAGED FILE HOLDS WHAT IT DISPLACED, so its name says what it should hold: the
// digest of the text that was read, then of the one staged ([textDigest]). By that [exchange.sweep] tells what a run cut
// short left from somebody's save.
type exchange struct {
	prefix string // what a staged file's name opens with
	did    string // what a run is doing with the file, said of a leftover: "set its folders"
	swap   func(staged, file string) error
	stage  func(path, pattern string, data []byte, mode os.FileMode) (string, error)
}

// writingMark is what follows the prefix in the name of a staged file that isn't whole yet.
const writingMark = "new-"

// stagedOver is the rest of a whole one's name, with the two digests it says.
var stagedOver = regexp.MustCompile(`^(` + noText + `|[0-9a-f]{16})-([0-9a-f]{16})-`)

// exchangeTries is how often a save is put back that displaced a newer one.
const exchangeTries = 5

// put puts next in the place of file, in mode, where it still holds was (nil for no file); false, the file as it is, where it
// does not, or where it was given another mode meanwhile. Two saves are not seen: one written into the open file rather than renamed over
// it, and, on a filesystem that knows no exchange, one between the last look and the rename.
func (x exchange) put(file string, was, next []byte, mode os.FileMode) (bool, error) {
	read, put := textDigest(was), textDigest(next)
	staged, err := x.staged(file, read, put, next, mode)
	if err != nil {
		return false, fmt.Errorf("writing %s: %w", file, err)
	}
	if staged == "" {
		return false, nil // another run broke the lock and took it for a leftover
	}
	now, err := digestAt(file)
	switch {
	case err != nil || now != read:
		return false, errors.Join(err, dropStaged(staged))
	case was == nil:
		if err = landEntry(staged, file); err == nil {
			return true, nil
		}
		if errors.Is(err, os.ErrExist) || errors.Is(err, os.ErrNotExist) {
			err = nil // saved meanwhile, or another run took the staged file for a leftover
		}
		return false, errors.Join(err, dropStaged(staged))
	}
	switch err = x.swap(staged, file); {
	case noSuchRename(err):
		if err = os.Rename(staged, file); err == nil {
			return true, nil
		}
		fallthrough
	case err != nil:
		if errors.Is(err, os.ErrNotExist) {
			err = nil // the file was removed meanwhile, or another run took the staged one
		}
		return false, errors.Join(err, dropStaged(staged))
	}
	displaced, err := digestAt(staged)
	switch {
	case err == nil && displaced == noText:
		return false, nil // another run broke the lock and settled it ([exchange.sweep])
	case err == nil && displaced == read && modeStays(staged, mode):
		return true, dropStaged(staged)
	}
	return false, x.back(staged, file, put)
}

// modeStays is whether the file displaced had the mode still that the one in its place was given.
func modeStays(displaced string, mode os.FileMode) bool {
	info, err := os.Lstat(displaced)
	return err != nil || info.Mode().Perm() == mode.Perm()
}

// back puts the save staged holds back in the place of file, whose content,
// put, displaced it. A SAVE LATER STILL COMES OUT IN ITS PLACE, and goes back the same
// way: whatever is displaced last is the newest. A staged file that is gone was taken
// by another run, which broke the lock ([exchange.sweep]). WHERE FILE IS GONE, IT WAS
// REMOVED AFTER THE SAVE, a sign-out say, since the exchange leaves one there: the save
// goes too.
func (x exchange) back(staged, file, put string) error {
	for range exchangeTries {
		saved, _ := digestAt(staged) // "" for one that doesn't read, which goes back all the same
		if saved == noText {
			return nil
		}
		if err := x.swap(staged, file); errors.Is(err, os.ErrNotExist) {
			if now, nerr := digestAt(file); nerr == nil && now == noText {
				return dropStaged(staged)
			}
			continue // the staged file is gone, or the file is back
		} else if err != nil {
			return fmt.Errorf("%s holds a newer %s, which could not be put back: %w", staged, file, err)
		}
		if out, err := digestAt(staged); err == nil && out == put {
			return dropStaged(staged)
		}
		put = saved
	}
	return fmt.Errorf("%s was saved each of the %d times a newer one was put back: the newest is %s", file, exchangeTries, staged)
}

// sweep settles what runs cut short left beside file, under its lock, since a
// live one's staged file may hold the only copy of a save: a file still being written, one of another
// kind, and one holding what its name says go. ANYTHING
// ELSE IS A SAVE IT DISPLACED: it goes back where file still reads as that run wrote it,
// and goes where there is no file, whose removal came later ([exchange.back]). Else
// nothing tells which of the two is newer, so it stays, and is among what is answered, as is one that
// can't be read.
//
// EACH IS TAKEN BY A NAME OF THIS SWEEP'S OWN before it is read, so that no two runs,
// one having broken the other's lock, put one save back twice, the second time out again.
func (x exchange) sweep(file string) (stay []string, err error) {
	entries, err := os.ReadDir(filepath.Dir(file))
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		rest, ours := strings.CutPrefix(e.Name(), x.prefix)
		if !ours || !e.Type().IsRegular() && e.Type()&os.ModeSymlink == 0 {
			continue
		}
		left := filepath.Join(filepath.Dir(file), e.Name())
		named := stagedOver.FindStringSubmatch(rest)
		if named == nil {
			if err = dropStaged(left); err != nil {
				return stay, err
			}
			continue
		}
		taken := left + "-"
		if err = os.Rename(left, taken); errors.Is(err, os.ErrNotExist) {
			continue // another run's by now
		}
		var why string
		if why, err = x.settle(taken, file, named[1:], err); err != nil {
			return stay, err
		}
		if why == "" {
			continue
		}
		if err = os.Rename(taken, left); err != nil && !errors.Is(err, os.ErrNotExist) {
			left = taken
		}
		stay = append(stay, left+" "+why)
	}
	return stay, nil
}

// settle settles the leftover taken of file, whose name says it was staged over the
// first of digests to hold the second, unread what kept it from being taken: why it stays,
// "" where it is settled.
func (x exchange) settle(taken, file string, digests []string, unread error) (string, error) {
	holds := ""
	if unread == nil {
		holds, unread = digestAt(taken)
	}
	if unread != nil && !errors.Is(unread, errLink) {
		return fmt.Sprintf("was left beside %s by a run that was cut short, and can't be read: %v. If it holds a save of the "+
			"file, the newer of the two belongs in its place, else it can go", file, unread), nil
	}
	if holds == noText || slices.Contains(digests, holds) {
		return "", dropStaged(taken)
	}
	switch now, err := digestAt(file); {
	case err != nil && !errors.Is(err, errLink):
		return "", err
	case now == noText:
		return "", dropStaged(taken)
	case now == digests[1]:
		return "", x.back(taken, file, now)
	}
	return fmt.Sprintf("holds a save of %s from the moment a run that was cut short %s, and "+
		"the file changed since: the newer of the two belongs in its place, the other can go", file, x.did), nil
}

// staged writes next, on disk, to a file beside file, in mode, and names it by
// read and put once it is whole; "" where another run, the lock
// broken, took it for a leftover before that.
func (x exchange) staged(file, read, put string, next []byte, mode os.FileMode) (string, error) {
	writing, err := x.stage(file, x.prefix+writingMark+"*", next, mode)
	if err != nil {
		return "", err
	}
	staged := filepath.Join(filepath.Dir(file), x.prefix+read+"-"+put+"-"+
		strings.TrimPrefix(filepath.Base(writing), x.prefix+writingMark))
	if err = os.Rename(writing, staged); errors.Is(err, os.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", errors.Join(err, dropStaged(writing))
	}
	return staged, nil
}

// dropStaged removes a staged file, there or not.
func dropStaged(staged string) error {
	if err := os.Remove(staged); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// noText is [textDigest] no file.
const noText = "none"

// errLink is a link where a file was: somebody's own doing, whatever it leads to.
var errLink = errors.New("it is a link")

// textDigest is the opening of the SHA-256 of a file's text, [noText] for nil.
func textDigest(text []byte) string {
	if text == nil {
		return noText
	}
	sum := sha256.Sum256(text)
	return hex.EncodeToString(sum[:8])
}

// digestAt is [textDigest] the file at path itself, however long it is, [errLink] for a link.
func digestAt(path string) (string, error) {
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("%s: %w", path, errLink)
	}
	file, err := openRegular(path)
	if errors.Is(err, os.ErrNotExist) {
		return noText, nil
	}
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	sum := sha256.New()
	if _, err = io.Copy(sum, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)[:8]), nil
}
