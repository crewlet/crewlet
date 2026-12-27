package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/crewlet/crewlet/internal/homesettings"
)

// What settings-back answers beside [exitDone], the held copy standing as it is: the
// executor's script holds the same numbers (homeSettings.settle).
const (
	exitSettingsOut  = 10 // the copy is to be what -out holds
	exitSettingsGone = 11 // it is to be none
)

// The records of a held settings file beside its copy at -base, which the executor's script
// writes (homeSettings.settle): settingsRan, a directory, what the last run's launch left there,
// and settingsRuns, the homes of the runs that held it, a line each.
const (
	settingsRan  = ".ran"
	settingsRuns = ".runs"
)

// settingsKept opens the end of the name of a file that doesn't read, kept beside it,
// eight digits of its content's SHA-256 after it: one file for one content.
const settingsKept = ".crewlet-kept-"

// maxSettingsBytes bounds a settings file read: a launch reads the home's own
// through a box, which takes no larger one, and what a harness reads as it
// starts is a few kilobytes.
const maxSettingsBytes = 64 << 20

// runSettingsBack is the settings-back adapter: it works out what the person's own copy of a
// harness's settings file is to be, with what somebody changed in the file since a run wrote
// it ([homesettings.Back]), and says what of that is not kept. It changes nothing but
// -out and the file it keeps one in that doesn't read.
func runSettingsBack(_ context.Context, f flags, _ io.Reader, _, stderr io.Writer, _ func(string) string) int {
	code, said, err := settingsBack(f)
	for _, s := range said {
		fmt.Fprintf(stderr, "crewlet: %s\n", s)
	}
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: working out the home's %s settings: %v\n", f.harness, err)
	}
	return code
}

// ranTexts is the record of a run's launch: the file as it wrote it, the home's own it wrote it
// over, and whether that write was over.
type ranTexts struct {
	there, whole   bool
	launched, from homesettings.Text
}

func readRan(dir string) (r ranTexts, err error) {
	if _, err = os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return r, nil
	} else if err != nil {
		return r, err
	}
	r.there = true
	_, werr := os.Stat(filepath.Join(dir, "whole"))
	r.whole = werr == nil
	if r.launched, err = settingsText(filepath.Join(dir, "launched")); err != nil {
		return r, err
	}
	r.from, err = settingsText(filepath.Join(dir, "from"))
	return r, err
}

func settingsBack(f flags) (code int, said []string, err error) {
	dirs := []string{f.home}
	runs, err := settingsText(f.base + settingsRuns)
	if err != nil {
		return exitError, nil, err
	}
	for line := range strings.Lines(string(runs.Bytes)) {
		if line = strings.TrimSuffix(line, "\n"); filepath.IsAbs(line) {
			dirs = append(dirs, line)
		}
	}
	run, ok := homesettings.For(f.harness, dirs...)
	if !ok || f.home == "" || f.base == "" || f.file == "" || f.out == "" {
		return exitUsage, nil, errors.New("it takes -harness, -home, -base, -kept, -none, -now, -file, -say and -out")
	}
	run.Resolve = resolvedPath
	var home homesettings.Text
	none, err := settingsText(f.none)
	if err == nil && !none.Exists {
		home, err = settingsText(f.kept)
	}
	now, nowErr := settingsText(f.now)
	ran, ranErr := readRan(f.base + settingsRan)
	if err = errors.Join(err, nowErr, ranErr); err != nil {
		return exitError, nil, err
	}
	if !ran.there {
		// NO LAUNCH HAS WRITTEN THE FILE: whatever stands there is the person's.
		ran.launched, ran.from, ran.whole = home, home, true
	}
	texts := homesettings.Texts{Home: home, From: ran.from, Launched: ran.launched, Now: now}
	back, err := homesettings.Back(texts, run)
	unread := errors.Is(err, homesettings.ErrUnread)
	switch {
	case err != nil && !unread:
		return exitError, nil, err
	case len(none.Bytes) > 0:
		// THE PATH WAS A LINK LEADING NOWHERE, and is one again: a file in its place would hide
		// what it leads to once that is back.
		if back.Exists {
			said = append(said, keptBeside(f, run, texts, fmt.Sprintf("%s was a link to %s before the run, where there was nothing, and is one again", f.say, none.Bytes)))
		}
		return exitDone, said, nil
	case !ran.whole:
		// SAVED BY SOMEBODY AS A RUN WAS WRITING IT, before or over which text can't be told.
		return exitDone, []string{keptBeside(f, run, texts, f.say+" was changed as a run that was cut short wrote it, and is given back as it was before that")}, nil
	case unread:
		return exitDone, []string{keptBeside(f, run, texts, f.say+" no longer reads as settings after the run, and is given back as it was before it")}, nil
	}
	if len(back.Dropped) > 0 {
		said = append(said, fmt.Sprintf("%s was changed during the run where the run had its own entries, and there it is as it was before the run: %s",
			f.say, entriesNamed(back.Dropped)))
	}
	switch {
	case back.Exists == home.Exists && bytes.Equal(back.Bytes, home.Bytes):
		return exitDone, said, nil
	case !back.Exists:
		return exitSettingsGone, said, nil
	}
	if back.CommentsLost {
		said = append(said, f.say+" keeps what was changed in it during the run, but not its comments, which had no place beside that change")
	}
	if err = os.WriteFile(f.out, back.Bytes, 0o600); err != nil {
		return exitError, nil, err
	}
	return exitSettingsOut, said, nil
}

// entriesNamed is the entries at paths for a person to read, a name's odd characters escaped.
func entriesNamed(paths []string) string {
	named := make([]string, len(paths))
	for i, p := range paths {
		q := fmt.Sprintf("%+q", p)
		named[i] = q[1 : len(q)-1]
	}
	return strings.Join(named, ", ")
}

// keptBeside keeps the file as it stands beside it, without what is a run's
// ([homesettings.Kept]), and is what to say of it, why first.
func keptBeside(f flags, run homesettings.Run, t homesettings.Texts, why string) string {
	text, ok := homesettings.Kept(t.Home, t.Now, t.Launched, run)
	if !ok {
		return why + ". What stood there is not kept, since the run's own entries could not be taken out of it for sure"
	}
	sum := sha256.Sum256(text)
	at := f.file + settingsKept + hex.EncodeToString(sum[:4])
	file, err := os.OpenFile(at, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // the run's own script names it
	if errors.Is(err, os.ErrExist) {
		// KEPT BEFORE, or begun by a put-back that was killed over it: finished then.
		stands, readErr := os.ReadFile(at) //nolint:gosec // as above
		if readErr != nil || len(stands) >= len(text) || !bytes.HasPrefix(text, stands) {
			return why + ". What stood there is " + at
		}
		file, err = os.OpenFile(at, os.O_WRONLY|os.O_TRUNC, 0o600) //nolint:gosec // as above
	}
	if err == nil {
		_, err = file.Write(text)
		if err = errors.Join(err, file.Close()); err != nil {
			err = errors.Join(err, os.Remove(at))
		}
	}
	if err != nil {
		return fmt.Sprintf("%s. What stood there could not be kept beside it: %v", why, err)
	}
	return why + ". What stood there is " + at + ", without what was the run's"
}

// settingsText is the file at path, or that there is none.
func settingsText(path string) (homesettings.Text, error) {
	file, err := os.Open(path) //nolint:gosec // the run's own script names it
	if errors.Is(err, os.ErrNotExist) {
		return homesettings.Text{}, nil
	}
	if err != nil {
		return homesettings.Text{}, err
	}
	defer func() { _ = file.Close() }()
	text, err := io.ReadAll(io.LimitReader(file, maxSettingsBytes+1))
	if err == nil && len(text) > maxSettingsBytes {
		err = fmt.Errorf("%s is larger than %d bytes", path, maxSettingsBytes)
	}
	return homesettings.Text{Bytes: text, Exists: true}, err
}

// resolvedPath is path with the links of what stands of it followed.
func resolvedPath(path string) string {
	path = filepath.Clean(path)
	rest := ""
	for at := path; ; at = filepath.Dir(at) {
		if real, err := filepath.EvalSymlinks(at); err == nil {
			return filepath.Join(real, rest)
		}
		if at == filepath.Dir(at) {
			return path
		}
		rest = filepath.Join(filepath.Base(at), rest)
	}
}
