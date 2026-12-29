package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/homesettings"
	"github.com/crewlet/crewlet/internal/words"
)

// What settings-back answers beside [exitDone], the held copy standing as it is: the
// executor's script holds the same numbers (homeSettings.settle).
const (
	exitSettingsOut   = 10 // the copy is to be what -out holds
	exitSettingsGone  = 11 // it is to be none
	exitSettingsStood = 12 // it stands, the file saying nothing for sure, which is said
	exitSettingsOver  = 13 // as exitSettingsOut, by a file saved over a link alone: -now said nothing for sure
	exitSettingsHeld  = 14 // a record does not read, or -out can not be written: nothing is to change, and the next look tries again
)

// The records of a held settings file beside its copy at -base, which the executor's script writes
// (homeSettings.settle): settingsRan, a directory, what the last run's launch left there, in it settingsFirst, the
// copy as that launch left it, or settingsNoFirst, that there was none, once a look has changed it, settingsLast,
// the file as that look read it where it told something, and by settingsOver a directory for each file saved over a
// link to it: its text, its path, and what the last launch through that link wrote, or, marked by settingsSeen,
// what an earlier look had taken up there, settingsAfter, that it was saved after those before it, and
// settingsHalf, that the file may have been half written as it was read there, and settingsBeside, the file as the end
// that made that link again read it; settingsRuns, the homes of the runs that held it, a line each; and settingsTold,
// until a launch writes the file, the text whose entries of a run's have been named.
//
// settingsWrites is every launch's since the hold began, a directory for each by its number: what it
// wrote and the copy it wrote that over, by the names settingsRan has, or a mark that there was none.
const (
	settingsWrites  = ".wrote"
	settingsNone    = ".none"
	settingsRan     = ".ran"
	settingsFirst   = "first"
	settingsNoFirst = "nofirst"
	settingsLast    = "last"
	settingsOver    = "over."
	settingsSeen    = "seen"
	settingsAfter   = "after"
	settingsBeside  = "beside"
	settingsRuns    = ".runs"
	settingsHalf    = "half"
	settingsTold    = ".told"
)

// halves is, by what -half says stopped as it wrote the file the text at -now was made from (the executor's `hzhalf`), what to
// say of that text. Of one saved over a link nobody knows whether that was before (halfOver).
var halves = map[string]string{
	"put-back": "was changed after a put-back of it had been cut short",
	halfLaunch: "was changed while a run was writing it",
	"write":    "was changed after a write of it had been cut short", // either's
	halfOver:   "may have been saved from a file only half written",
}

const halfLaunch, halfOver = "launch", "over"

// settingsRemark is what a look says of a file, named before it, somebody wrote a comment into.
const settingsRemark = " had a comment written into it during the run, which is not kept: only changes to its settings are"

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

// runSettingsKept is the settings-kept adapter, for a settings file a put-back set aside: it writes -now
// to -out without what was the run's ([homesettings.Kept]), -base being the file as the run's launch wrote it,
// -wrote every launch's ([settingsWrites]) and -kept the home's own. It answers [exitDone] where nothing of the run's is in it, [exitSettingsOut] with
// -out written, and [exitSettingsStood] where that can't be told or done for sure. WITH NO RECORDS AT -wrote another
// run's may be in it too: a server nobody can place then makes it [exitSettingsStood], or [exitSettingsOver] with -out written.
func runSettingsKept(_ context.Context, f flags, _ io.Reader, _, stderr io.Writer, _ func(string) string) int {
	run, ok := homesettings.For(f.harness, f.home)
	if !ok || f.home == "" || f.base == "" || f.kept == "" || f.now == "" || f.out == "" {
		fmt.Fprintln(stderr, "notehelper: it takes -harness, -home, -base, -kept, -now and -out")
		return exitUsage
	}
	launched, err := settingsText(f.base)
	wrote, wroteErr := launchesOf(f)
	home, homeErr := settingsText(f.kept)
	now, nowErr := settingsText(f.now)
	if err = errors.Join(err, wroteErr, homeErr, nowErr); err != nil {
		fmt.Fprintf(stderr, "notehelper: taking the run's own out of a %s settings file: %v\n", f.harness, err)
		return exitError
	}
	if !launched.Exists || !home.Exists || !now.Exists {
		return exitSettingsStood
	}
	text, sure := homesettings.Kept(homesettings.Texts{Home: home, Launched: launched, Now: now, Launches: wrote}, run)
	if !sure {
		return exitSettingsStood
	}
	stood, out := exitDone, exitSettingsOut
	if _, statErr := os.Stat(f.wrote); statErr != nil {
		left, leftErr := run.Leave(now, home, append([]homesettings.Launch{{From: home, Launched: launched}}, wrote...))
		if leftErr == nil && len(left.Strange) > 0 {
			stood, out = exitSettingsStood, exitSettingsOver
		}
	}
	if bytes.Equal(text, now.Bytes) {
		return stood
	}
	if err = os.WriteFile(f.out, text, 0o600); err != nil {
		fmt.Fprintf(stderr, "notehelper: taking the run's own out of a %s settings file: %v\n", f.harness, err)
		return exitError
	}
	return out
}

// runSettingsLeft is the settings-left adapter, for a settings file no run holds: it writes -now to -out
// without what a run that is over left in it ([homesettings.Run.Leave]), going by what -mine and -wrote record
// ([launchesOf]) and by its form, and says of the file, called -say, what went but what reads as its launch
// wrote it; nothing where that is empty. It answers [exitDone] where nothing had to go and [exitSettingsOut] with -out written; and
// [exitSettingsStood], or [exitSettingsOver] with -out written, where it still holds what neither the person's own at -kept nor
// a launch's home has.
func runSettingsLeft(_ context.Context, f flags, _ io.Reader, _, stderr io.Writer, _ func(string) string) int {
	run, ok := homesettings.For(f.harness, f.home)
	if !ok || f.home == "" || f.now == "" || f.out == "" {
		fmt.Fprintln(stderr, "notehelper: it takes -harness, -home, -now and -out")
		return exitUsage
	}
	var home homesettings.Text
	var homeErr error
	if f.kept != "" {
		home, homeErr = settingsText(f.kept)
	}
	launches, launchesErr := launchesOf(f)
	now, nowErr := settingsText(f.now)
	err := errors.Join(homeErr, launchesErr, nowErr)
	var left homesettings.Left
	if err == nil {
		left, err = run.Leave(now, home, launches)
	}
	written := err == nil && !bytes.Equal(left.Bytes, now.Bytes)
	if written {
		err = os.WriteFile(f.out, left.Bytes, 0o600)
	}
	if err != nil {
		if errors.Is(err, homesettings.ErrUnread) { // its reader's words may quote the file
			err = homesettings.ErrUnread
		}
		fmt.Fprintf(stderr, "notehelper: looking for what a run left in a %s settings file: %v\n", f.harness, err)
		return exitError
	}
	if f.say != "" && len(left.Dropped) > 0 {
		fmt.Fprintf(stderr, "crewlet: %s held what a run that is over had written there, which is taken out: %s\n", f.say, entriesNamed(left.Dropped))
	}
	switch {
	case len(left.Strange) > 0 && written:
		return exitSettingsOver
	case len(left.Strange) > 0:
		return exitSettingsStood
	case written:
		return exitSettingsOut
	}
	return exitDone
}

// launchesOf is what every launch recorded at -mine, the box's own, and -wrote, the file's, wrote there.
func launchesOf(f flags) ([]homesettings.Launch, error) {
	mine, err := readWrites(f.mine)
	wrote, wroteErr := readWrites(f.wrote)
	return append(mine, wrote...), errors.Join(err, wroteErr)
}

// ranTexts is the record of a run's launch: the file as it wrote it, the home's own it wrote it
// over, the copy as it was before a look since changed it, and the
// file as that look read it.
type ranTexts struct {
	there, looked               bool
	launched, from, first, last homesettings.Text
}

func readRan(dir string) (r ranTexts, err error) {
	if _, err = os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return r, nil
	} else if err != nil {
		return r, err
	}
	r.there = true
	if r.launched, err = settingsText(filepath.Join(dir, "launched")); err != nil {
		return r, err
	}
	if r.from, err = settingsText(filepath.Join(dir, "from")); err != nil {
		return r, err
	}
	_, nerr := os.Stat(filepath.Join(dir, settingsNoFirst))
	var lastErr error
	r.last, lastErr = settingsText(filepath.Join(dir, settingsLast))
	r.first, err = settingsText(filepath.Join(dir, settingsFirst))
	err = errors.Join(err, lastErr)
	r.looked = nerr == nil || r.first.Exists
	return r, err
}

func settingsBack(f flags) (code int, said []string, err error) {
	dirs := []string{f.home}
	held := func(err error) (int, []string, error) {
		at := f.base + settingsRan
		if one, ok := errors.AsType[*homesettings.RecordError](err); ok && one.At != "" {
			at = one.At
		} else if one, ok := errors.AsType[*recordUnread](err); ok {
			at = one.at
		}
		told := []string{fmt.Sprintf("%s was not put back: %s, a record of what a run's launch wrote there, could not be read, so it stays as it is and is looked at again. If this goes on, move that record away: the next look goes by the others, and may leave in the file what that launch wrote",
			f.say, at)}
		// WHAT SOMEBODY SAVED OVER A LINK may be in there alone.
		for _, dir := range append(savedOvers(at), at) {
			if text, textErr := os.Stat(filepath.Join(dir, "text")); textErr == nil && text.Mode().IsRegular() {
				told = append(told, fmt.Sprintf("that record holds what was saved over a link to %s, as %s: with it moved away, look whether that change is in the file by the next launch, and make it again where it is not",
					f.say, filepath.Join(strings.TrimPrefix(strings.TrimPrefix(dir, at), "/"), "text")))
			}
		}
		return exitSettingsHeld, told, err
	}
	runs, err := settingsText(f.base + settingsRuns)
	if err != nil {
		return held(&recordUnread{f.base + settingsRuns, err})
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
	var now homesettings.Text
	var nowErr error
	if f.now != "" { // the file tells nothing where it is not named
		now, nowErr = settingsText(f.now)
	}
	if err = errors.Join(err, nowErr); err != nil {
		return exitError, nil, err
	}
	ran, ranErr := readRan(f.base + settingsRan)
	overs, oversErr := readOvers(f.base + settingsRan)
	f.wrote = f.base + settingsWrites
	wrote, wroteErr := launchesOf(f)
	if err = errors.Join(ranErr, oversErr, wroteErr); err != nil {
		return held(err)
	}
	if !ran.there {
		// NO LAUNCH HAS WRITTEN THE FILE: whatever stands there is the person's.
		ran.launched, ran.from = home, home
	}
	// EVERY LOOK STARTS AT THE COPY THE LAUNCH LEFT, not at what an earlier look made of it: a save that
	// takes a change back would read as the launch's own text, and the change stay.
	copied := home
	if ran.looked {
		home = ran.first
	}
	stood, out := exitDone, exitSettingsOut // or exitSettingsStood and exitSettingsOver, where a text told nothing for sure
	var changes []homesettings.Change
	var itself homesettings.Change // what the file itself tells, of those
	if f.now != "" {
		texts := homesettings.Texts{Home: home, From: ran.from, Launched: ran.launched, Now: now, Launches: wrote}
		change, why, changeErr := settingsChange(run, texts, f.file, f.say, f.half)
		if _, unread := errors.AsType[*homesettings.RecordError](changeErr); unread {
			return held(changeErr)
		}
		if changeErr != nil {
			return exitError, nil, changeErr
		}
		if why != "" {
			// WHAT AN EARLIER LOOK TOOK UP STAYS, where this one finds nothing to go by.
			said, stood, out = append(said, why), exitSettingsStood, exitSettingsOver
			if texts.Now = copied; ran.last.Exists {
				texts.Now = ran.last
			}
			if change, changeErr = run.Changed(texts); changeErr != nil {
				change = homesettings.Change{}
			}
		}
		changes, itself = append(changes, change), change
	}
	var beside []overText // each path's, to hold to what the file itself tells
	for _, over := range overs {
		over.texts.Home, over.texts.Launches = home, wrote
		made, madeErr := run.Apply(home, changes...)
		if over.after = over.after && madeErr == nil; over.after {
			over.texts.Home = made.Text
		}
		change, why, changeErr := settingsChange(run, over.texts, over.path, over.path, over.half)
		if one, unread := errors.AsType[*homesettings.RecordError](changeErr); unread {
			if one.At == "" {
				changeErr = &recordUnread{over.at, changeErr}
			}
			return held(changeErr)
		}
		if changeErr != nil {
			return exitError, nil, changeErr
		}
		if why != "" {
			said, stood = append(said, why), exitSettingsStood
		}
		if change.Left != nil {
			// MADE ANEW, IT NEVER HAD WHAT IT LACKS: the file is kept as it was without this save, or nothing goes.
			before := made.Text
			if madeErr != nil || !before.Exists {
				before = home
			}
			at, _, _ := setAside(f.file, before.Bytes)
			if stands, asideErr := os.ReadFile(at); asideErr != nil || !bytes.Equal(stands, before.Bytes) { //nolint:gosec // the run's own script names it
				change = *change.Left
			} else {
				said = append(said, fmt.Sprintf("%s was saved over a link to %s, and what it lacks was taken out there. That file as it was before is %s", over.path, f.file, at))
			}
		}
		if len(change.Spared) > 0 {
			said = append(said, fmt.Sprintf("%s was saved over a link to %s: what it holds was added there, and what it lacks was left there, since it may never have held that: %s",
				over.path, f.file, entriesNamed(change.Spared)))
		}
		if len(change.Replaced) > 0 {
			said = append(said, fmt.Sprintf("%s was saved over a link to %s with another server by the name of one there, which it takes the place of: %s",
				over.path, f.file, entriesNamed(change.Replaced)))
		}
		if over.after {
			changes = run.Upon(home, changes, made, over.texts, change)
		} else {
			changes = append(changes, change)
		}
		if why == "" { // the last of those saved at one path is the word of whoever saves there
			beside = append(slices.DeleteFunc(beside, func(o overText) bool { return o.path == over.path }), over)
		}
	}
	back, err := run.Apply(home, changes...)
	switch {
	case errors.Is(err, homesettings.ErrUnread):
		return exitSettingsStood, append(said, f.say+" does not read as it was before the run, so nothing changed since is put into it"), nil
	case err != nil:
		return exitError, nil, err
	case len(none.Bytes) > 0:
		// THE PATH WAS A LINK LEADING NOWHERE, and is one again: a file in its place would hide
		// what it leads to once that is back.
		if back.Exists {
			said = append(said, keptBeside(f.file, run, homesettings.Texts{Home: home, Launched: ran.launched, Now: now, Launches: wrote},
				fmt.Sprintf("%s was a link to %s before the run, where there was nothing, and is one again", f.say, none.Bytes)))
		} else if back.RemarksLost {
			said = append(said, f.say+settingsRemark)
		}
		return stood, said, nil
	}
	if len(back.Dropped) > 0 && !ran.there {
		// NO LAUNCH WROTE THE FILE SINCE THE HOLD, which named what it held then (settings-left) and noted that text: what
		// was saved there after the hold nobody has named yet. The script moves the new note into place once the look is through.
		// WITH NO ROOM FOR A NOTE the next look names it again; the change it came with counts all the same.
		told, toldErr := settingsText(f.base + settingsTold)
		if toldErr != nil {
			told = homesettings.Text{}
		}
		if back.Dropped = run.Untold(back.Dropped, now, told); len(back.Dropped) > 0 {
			if os.WriteFile(f.base+settingsTold+".new", now.Bytes, 0o600) != nil {
				_ = os.Remove(f.base + settingsTold + ".new")
			}
			said = append(said, fmt.Sprintf("%s was saved with what a run had written there, which is taken out: %s", f.say, entriesNamed(back.Dropped)))
		}
	} else if len(back.Dropped) > 0 {
		said = append(said, fmt.Sprintf("%s was changed during the run where the run had its own entries, and there it is as it was before the run: %s",
			f.say, entriesNamed(back.Dropped)))
	}
	for _, over := range beside {
		if stood := run.Stood(home, itself, back, over.texts); len(stood) > 0 {
			said = append(said, fmt.Sprintf("%s was saved over a link to %s, and lacks what was changed there during the run, or has it as it was before. That change was kept there: %s",
				over.path, f.file, entriesNamed(stood)))
		}
	}
	if len(back.Outdone) > 0 {
		var paths []words.Said // any of them may be the one
		for _, over := range overs {
			if !slices.Contains(paths, words.Said(over.path)) {
				paths = append(paths, words.Said(over.path))
			}
		}
		said = append(said, fmt.Sprintf("%s was changed during the run both where the link at %s leads and in a file saved over that link, whose own counts: %s",
			f.say, words.Or(paths), entriesNamed(back.Outdone)))
	}
	if len(back.Overtaken) > 0 {
		said = append(said, fmt.Sprintf("%s was changed during the run, and then saved from a text older than that change, whose own counts: %s",
			f.say, entriesNamed(back.Overtaken)))
	}
	if back.RemarksLost {
		said = append(said, f.say+settingsRemark)
	}
	switch {
	case back.Exists == copied.Exists && bytes.Equal(back.Bytes, copied.Bytes):
		return stood, said, nil
	case !back.Exists:
		return exitSettingsGone, said, nil
	}
	if back.CommentsLost {
		said = append(said, f.say+" keeps what was changed in it during the run, but not its comments, which had no place beside that change")
	}
	if err = os.WriteFile(f.out, back.Bytes, 0o600); err != nil {
		// NOTHING OF WHAT WAS SAID ABOVE IS DONE, and answered as a helper that failed the change would go.
		return exitSettingsHeld, []string{fmt.Sprintf("%s was not put back: %s, the text it is to have, could not be written, so it stays as it is and is looked at again. Look whether the disk is full", f.say, f.out)}, err
	}
	return out, said, nil
}

// settingsChange is what the text t.Now, of the file at path called say, tells of the home's own,
// or that it tells nothing for sure, and why. WHAT ONE MADE FROM A HALF OF OURS LACKS may only not have been written yet
// (half, as -half says it): it changes nothing, and is kept.
func settingsChange(run homesettings.Run, t homesettings.Texts, path, say, half string) (homesettings.Change, string, error) {
	change, err := run.Changed(t)
	none := homesettings.Change{}
	switch {
	case errors.Is(err, homesettings.ErrEmpty):
		return none, say + " was left empty, as a save cut short leaves it, and is given back as it was before that", nil
	case err == nil && (half == "" || !t.Now.Exists):
		return change, "", nil
	case half == halfLaunch && t.Home.Exists && bytes.Equal(t.Now.Bytes, t.Home.Bytes):
		return none, "", nil // the launch had not written it yet, nor had anybody else
	case err == nil, errors.Is(err, homesettings.ErrUnread) && half != "":
		// SAVED BY SOMEBODY AS A RUN WAS WRITING IT, before or over which text can't be told.
		return none, keptBeside(path, run, t, fmt.Sprintf("%s %s, and is given back as it was before that", say, halves[half])), nil
	case errors.Is(err, homesettings.ErrCut):
		return none, keptBeside(path, run, t, say+" holds only the beginning of what stood there, as a save cut short leaves it, and is given back as it was before that"), nil
	case errors.Is(err, homesettings.ErrUnread):
		return none, keptBeside(path, run, t, say+" no longer reads as settings after the run, and is given back as it was before it"), nil
	}
	return none, "", err
}

// savedOvers is the directory of every file saved over a link that dir, a [settingsRan], has a record of.
func savedOvers(dir string) []string {
	entries, _ := os.ReadDir(dir)
	var overs []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), settingsOver) {
			overs = append(overs, filepath.Join(dir, e.Name()))
		}
	}
	return overs
}

// recordUnread is a record that can't be read, by the place a person can move it away from.
type recordUnread struct {
	at  string
	err error
}

func (e *recordUnread) Error() string { return e.err.Error() }
func (e *recordUnread) Unwrap() error { return e.err }

// overText is a file saved over the link at path, the texts it is held to in the record beside it.
type overText struct {
	at    string // its record
	path  string
	after bool   // saved after those before it, whose changes it knew
	half  string // [halfOver], or ""
	texts homesettings.Texts
}

// readOvers is every such file dir, a [settingsRan], has a record of.
func readOvers(dir string) ([]overText, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var overs []overText
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), settingsOver) {
			continue
		}
		at := filepath.Join(dir, e.Name())
		o := overText{at: at}
		path, err := os.ReadFile(filepath.Join(at, "path")) //nolint:gosec // the run's own script names it
		o.path = strings.TrimSuffix(string(path), "\n")
		for name, into := range map[string]*homesettings.Text{"text": &o.texts.Now, settingsBeside: &o.texts.Beside, "launched": &o.texts.Launched, "from": &o.texts.From} {
			var readErr error
			*into, readErr = settingsText(filepath.Join(at, name))
			err = errors.Join(err, readErr)
		}
		if err != nil {
			return nil, &recordUnread{at, err}
		}
		if _, halfErr := os.Stat(filepath.Join(at, settingsHalf)); halfErr == nil {
			o.half = halfOver
		}
		_, seenErr := os.Stat(filepath.Join(at, settingsSeen))
		_, afterErr := os.Stat(filepath.Join(at, settingsAfter))
		o.texts.Seen, o.texts.Over, o.after = seenErr == nil, true, afterErr == nil
		overs = append(overs, o)
	}
	return overs, nil
}

// readWrites is every launch dir, a [settingsWrites], has a record of, the oldest first; none where
// there is no dir. ONE THAT LACKS A TEXT AND THE MARK THAT THERE WAS NONE is an error: it was
// written whole, and moved to its number.
func readWrites(dir string) ([]homesettings.Launch, error) {
	entries, err := os.ReadDir(dir)
	if dir == "" || errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, &recordUnread{dir, err}
	}
	launches := map[int]homesettings.Launch{}
	for _, e := range entries {
		n, notOne := strconv.Atoi(e.Name())
		if notOne != nil {
			continue // one being written, or removed
		}
		one := homesettings.Launch{At: filepath.Join(dir, e.Name())}
		for name, into := range map[string]*homesettings.Text{"launched": &one.Launched, "from": &one.From} {
			at := filepath.Join(one.At, name)
			if *into, err = settingsText(at); err == nil && !into.Exists {
				_, err = os.Stat(at + settingsNone)
			}
			if err != nil {
				return nil, &recordUnread{one.At, err}
			}
		}
		launches[n] = one
	}
	all := make([]homesettings.Launch, 0, len(launches))
	for _, n := range slices.Sorted(maps.Keys(launches)) {
		all = append(all, launches[n])
	}
	return all, nil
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

// keptBeside keeps the file at path as it stands beside it, without what is a run's
// ([homesettings.Kept]), and is what to say of it, why first.
func keptBeside(path string, run homesettings.Run, t homesettings.Texts, why string) string {
	text, ok := homesettings.Kept(t, run)
	if !ok {
		return why + ". What stood there is not kept, since the run's own entries could not be taken out of it for sure"
	}
	at, before, err := setAside(path, text)
	switch {
	case err != nil:
		return fmt.Sprintf("%s. What stood there could not be kept beside it: %v", why, err)
	case before:
		return why + ". What stood there is " + at
	}
	return why + ". What stood there is " + at + ", without what was the run's"
}

// setAside keeps text beside path, for its owner alone, at one place however often it is asked: before says it was there.
func setAside(path string, text []byte) (at string, before bool, err error) {
	sum := sha256.Sum256(text)
	at = path + settingsKept + hex.EncodeToString(sum[:4])
	file, err := os.OpenFile(at, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // the run's own script names it
	if errors.Is(err, os.ErrExist) {
		// KEPT BEFORE, or begun by a put-back that was killed over it: finished then.
		stands, readErr := os.ReadFile(at) //nolint:gosec // as above
		if readErr != nil || len(stands) >= len(text) || !bytes.HasPrefix(text, stands) {
			return at, true, nil //nolint:nilerr // it stands, readable or not; who goes by its text reads it back
		}
		file, err = os.OpenFile(at, os.O_WRONLY|os.O_TRUNC, 0o600) //nolint:gosec // as above
	}
	if err == nil {
		_, err = file.Write(text)
		if err = errors.Join(err, file.Close()); err != nil {
			err = errors.Join(err, os.Remove(at))
		}
	}
	return at, false, err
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
