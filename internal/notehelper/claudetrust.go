package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// Claude Code loads the plugins a checkout's settings enable, and a skill folder's
// own manifest, only in a folder its state records as trusted, a session's dialog
// answered yes; print mode never asks (measured on 2.1.358). A run that starts in a
// checkout the seat trusts records that for the run alone.

// claudeTrustKey is the member of a folder's entry in Claude Code's state that records it.
const claudeTrustKey = "hasTrustDialogAccepted"

// claudeStateMax is the most bytes of Claude Code's state a start rewrites.
const claudeStateMax = 64 << 20

// claudeLockStale is how old a lock of the state's may be before another writer takes
// it for a dead one's, and how long one is waited for: Claude Code's own (its
// lockfile's default), under which it writes the file whole.
const claudeLockStale = 10 * time.Second

// claudeStatePath is the state file Claude Code reads under getenv, and its
// configuration directory: `.config.json` there, where one stands, in the other's
// place (measured on 2.1.310 and 2.1.358).
func claudeStatePath(getenv func(string) string) string {
	home, config := getenv("HOME"), getenv("CLAUDE_CONFIG_DIR")
	state := filepath.Join(home, ".claude.json")
	if config != "" {
		state = filepath.Join(config, ".claude.json")
	} else {
		config = filepath.Join(home, ".claude")
	}
	older := filepath.Join(config, ".config.json")
	if _, err := os.Stat(older); !errors.Is(err, fs.ErrNotExist) {
		return older
	}
	return state
}

// claudeAdded is the record of what a start put into files of the home's for its run
// alone: the folder it trusted, none where that is empty, and the marketplaces it listed
// ([launchRepoConfig.listMarkets]).
type claudeAdded struct {
	addedTrust
	Markets []addedMarket `json:"markets,omitempty"`
}

// addedMarket is an entry a start put into the list of marketplaces at List: its name, the
// folder it names, and the entry it took the place of, none where there was none.
type addedMarket struct {
	List   string          `json:"list"`
	Name   string          `json:"name"`
	Folder string          `json:"folder"`
	Was    json.RawMessage `json:"was,omitempty"`
}

// write puts added at record, BEFORE WHAT IT NAMES IS PUT IN, so a run that is killed
// leaves what takes it out ([distrustStart]).
func (added claudeAdded) write(record string) error {
	raw, err := json.Marshal(added)
	if err != nil {
		return err
	}
	if err = os.WriteFile(record+".next", raw, 0o600); err != nil {
		return err
	}
	return os.Rename(record+".next", record)
}

// trustStart records dir as trusted in Claude Code's state, and at record that it did,
// beside what added holds already. One a person trusted already is theirs, and nothing is
// recorded.
func trustStart(record, dir string, added claudeAdded, getenv func(string) string) error {
	file, err := linkEnd(claudeStatePath(getenv))
	if err != nil {
		return err
	}
	return editState(file, func(raw []byte) ([]byte, error) {
		next, changed, err := claudeTrusted(raw, dir, true)
		if err != nil || !changed {
			return nil, err
		}
		added.addedTrust = addedTrust{File: file, Folder: dir}
		return next, added.write(record)
	})
}

// linkEnd is where file's links lead, THE END OF THEM MISSING TOO: a home without a state
// yet has Claude Code's directory link to the one it will make, and a file put in that
// link's place would hide the home's from every later run.
func linkEnd(file string) (string, error) {
	for range maxStateLinks {
		dir, err := filepath.EvalSymlinks(filepath.Dir(file))
		if err != nil {
			return "", err
		}
		file = filepath.Join(dir, filepath.Base(file))
		info, err := os.Lstat(file)
		if errors.Is(err, fs.ErrNotExist) || err == nil && info.Mode()&fs.ModeSymlink == 0 {
			return file, nil
		}
		if err != nil {
			return "", err
		}
		to, err := os.Readlink(file)
		if err != nil {
			return "", err
		}
		if file = to; !filepath.IsAbs(to) {
			file = filepath.Join(dir, to)
		}
	}
	return "", errors.New(file + " leads through too many links")
}

// maxStateLinks is how many links the kernel follows to a file.
const maxStateLinks = 40

// distrustStart takes out what a start put in, as the record at record names it, each
// marketplace's entry before it back in its place ([marketUnlisted]), and then the record;
// nothing where there is none. EACH ON ITS OWN: a list that cannot be written keeps no
// folder trusted. left is what is still in, on record for the next start, nil with an error
// where the record could not be read. One that is no record names nothing to take out, and
// is dropped, said.
func distrustStart(record string, stderr io.Writer) (left *claudeAdded, err error) {
	raw, err := readWhole(record, claudeStateMax) // it holds entries of lists read to as much
	if errors.Is(err, fs.ErrNotExist) {
		return &claudeAdded{}, nil
	}
	if err != nil {
		return nil, err
	}
	left = &claudeAdded{}
	if err = json.Unmarshal(raw, left); err != nil {
		fmt.Fprintf(stderr, "notehelper: the record of what a run put into Claude Code's own files, %s, does not read and is dropped: %v\n",
			record, err)
		return &claudeAdded{}, os.Remove(record)
	}
	var failed []error
	out := func(file string, next func(raw []byte) ([]byte, error)) bool {
		oerr := editState(file, next)
		if oerr == nil || errors.Is(oerr, fs.ErrNotExist) {
			return true
		}
		failed = append(failed, fmt.Errorf("%s: %w", file, oerr))
		return false
	}
	left.Markets = slices.DeleteFunc(left.Markets, func(m addedMarket) bool {
		return out(m.List, func(raw []byte) ([]byte, error) { return marketUnlisted(raw, m) })
	})
	if left.Folder != "" && out(left.File, func(raw []byte) ([]byte, error) {
		next, changed, unread := claudeTrusted(raw, left.Folder, false)
		if !changed {
			return nil, unread
		}
		return next, unread
	}) {
		left.addedTrust = addedTrust{}
	}
	if len(failed) == 0 {
		return left, os.Remove(record)
	}
	return left, errors.Join(append(failed, left.write(record))...)
}

// runClaudeDistrust is [distrustStart] for the record at -config: a run's end, and the
// next clear after one that was killed.
func runClaudeDistrust(_ context.Context, f flags, _ io.Reader, _, stderr io.Writer, _ func(string) string) int {
	if _, err := distrustStart(f.config, stderr); err != nil {
		fmt.Fprintf(stderr, "notehelper: taking out what the run's start put into Claude Code's own files: %v\n", err)
		return exitError
	}
	return exitDone
}

// editState puts what next makes of the state at file in its place, nothing where that
// is nil, under the lock Claude Code writes it under: a directory beside it. A lock not
// had in time, or a directory that takes none, leaves the file as it is.
func editState(file string, next func(raw []byte) ([]byte, error)) error {
	lock := file + ".lock"
	for until := time.Now().Add(claudeLockStale); ; time.Sleep(50 * time.Millisecond) {
		err := os.Mkdir(lock, 0o700)
		if err == nil {
			break
		}
		if !errors.Is(err, fs.ErrExist) {
			return err
		}
		if info, serr := os.Stat(lock); serr == nil && time.Since(info.ModTime()) > claudeLockStale {
			_ = os.Remove(lock)
			continue
		}
		if time.Now().After(until) {
			return fmt.Errorf("%s stayed locked by another program", file)
		}
	}
	defer func() { _ = os.Remove(lock) }()
	mode := os.FileMode(0o600)
	raw, err := readWhole(file, claudeStateMax)
	if err == nil {
		info, serr := os.Stat(file)
		if serr != nil {
			return serr
		}
		if mode = info.Mode().Perm(); mode&0o222 == 0 {
			return fmt.Errorf("%s is read-only", file)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	body, err := next(raw)
	if err != nil || body == nil {
		return err
	}
	staged, err := stageBeside(file, ".crewlet-state-*", body, mode)
	if err != nil {
		return err
	}
	if err = os.Rename(staged, file); err != nil {
		_ = os.Remove(staged)
	}
	return err
}

// claudeTrusted is the state raw with dir's entry trusted, or, trust false, with no
// answer recorded there, and whether that changes it. EVERY OTHER MEMBER KEEPS ITS
// BYTES AND PLACE: the file is a person's, and holds more than is known here.
func claudeTrusted(raw []byte, dir string, trust bool) ([]byte, bool, error) {
	if raw = bytes.TrimSpace(bomless(raw)); len(raw) == 0 {
		raw = []byte("{}")
	}
	top, err := objectMembers(raw)
	if err != nil {
		return nil, false, err
	}
	projects, at, err := memberObject(top, "projects")
	if err != nil {
		return nil, false, err
	}
	entry, in, err := memberObject(projects, dir)
	if err != nil {
		return nil, false, err
	}
	i := lastMember(entry, claudeTrustKey)
	switch {
	case trust && i >= 0 && string(entry[i].value) == "true", !trust && i < 0:
		return nil, false, nil
	case !trust:
		entry = append(entry[:i:i], entry[i+1:]...)
	case i >= 0:
		entry[i].value = json.RawMessage("true")
	default:
		entry = append(entry, jsonMember{key: claudeTrustKey, value: json.RawMessage("true")})
	}
	projects = setMember(projects, in, dir, entry)
	return joinMembers(setMember(top, at, "projects", projects)), true, nil
}

// lastMember is the index of the last of members called key, the one a reader keeps, -1
// for none.
func lastMember(members []jsonMember, key string) int {
	at := -1
	for i, m := range members {
		if m.key == key {
			at = i
		}
	}
	return at
}

// memberObject is the members of the object members hold under key, and its index
// there, -1 for none.
func memberObject(members []jsonMember, key string) ([]jsonMember, int, error) {
	at := lastMember(members, key)
	if at < 0 {
		return nil, at, nil
	}
	held, err := objectMembers(members[at].value)
	if err != nil {
		return nil, at, fmt.Errorf("its %q: %w", key, err)
	}
	return held, at, nil
}

// setMember is members with the object of held under key, at its index at, or last
// where that is -1.
func setMember(members []jsonMember, at int, key string, held []jsonMember) []jsonMember {
	m := jsonMember{key: key, value: joinMembers(held)}
	if at < 0 {
		return append(members, m)
	}
	members[at] = m
	return members
}

// joinMembers is the JSON object of members, each value as it was read.
func joinMembers(members []jsonMember) []byte {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range members {
		if i > 0 {
			b.WriteByte(',')
		}
		key, _ := json.Marshal(m.key)
		b.Write(key)
		b.WriteByte(':')
		b.Write(m.value)
	}
	b.WriteByte('}')
	return b.Bytes()
}
