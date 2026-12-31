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
	"syscall"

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
	settingsMine    = ".mine"   // as settingsWrites, at -mine: the box's own launches
	settingsTurned  = ".turned" // beside that: a path the run held as a file before it held this one ([stoodThere])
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
	settingsWord    = "word"  // the file's own as a path that led there was last known to have it
	settingsWhen    = "when"  // of a file saved over a link: how far from the file it is, and its times ([overText])
	settingsTimes   = ".when" // of the file itself: its times
	settingsRuns    = ".runs"
	settingsHalf    = "half"
	settingsBefore  = "before" // where that path led until the file was one, as launched, from and when: the file's times as of its last save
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

// settingsGivenBack ends what is said of a file whose text told nothing, for a save over a link to say after it what that lacks too.
const settingsGivenBack = "and is given back as it was before that"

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

// launchesOf is what every launch recorded at -mine, the box's own, beside it ([settingsTurned]), and at -wrote, the file's, wrote there.
func launchesOf(f flags) ([]homesettings.Launch, error) {
	mine, err := readWrites(f.mine)
	var turned []homesettings.Launch
	if copied, ok := strings.CutSuffix(f.mine, settingsMine); ok {
		var turnedErr error
		turned, turnedErr = readWrites(filepath.Join(copied+settingsTurned, "wrote"))
		err = errors.Join(err, turnedErr)
	}
	wrote, wroteErr := readWrites(f.wrote)
	return slices.Concat(mine, turned, wrote), errors.Join(err, wroteErr)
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
	word, wordErr := settingsText(filepath.Join(f.base+settingsRan, settingsWord))
	if wordErr != nil {
		wordErr = &recordUnread{filepath.Join(f.base+settingsRan, settingsWord), wordErr}
	}
	f.wrote = f.base + settingsWrites
	wrote, wroteErr := launchesOf(f)
	if err = errors.Join(ranErr, oversErr, wordErr, wroteErr); err != nil {
		return held(err)
	}
	if !ran.there {
		// NO LAUNCH HAS WRITTEN THE FILE: whatever stands there is the person's.
		ran.launched, ran.from = home, home
	}
	own := ran.from
	if !own.Exists { // nor has a launch, though a look has recorded a save
		own = home
	}
	overs = heldToReadable(run, ran, heldToLink(run, own, overs))
	// EVERY LOOK STARTS AT THE COPY THE LAUNCH LEFT, not at what an earlier look made of it: a save that
	// takes a change back would read as the launch's own text, and the change stay.
	copied := home
	if ran.looked {
		home = ran.first
	}
	keep := keeping{f.file, strings.TrimSuffix(f.mine, settingsMine), home, run.Form}
	stood, out := exitDone, exitSettingsOut // or exitSettingsStood and exitSettingsOver, where a text told nothing for sure
	var changes []homesettings.Change
	// WHERE NO RUN HELD THE FILE for a while, what was changed there meanwhile is in home already: told of the text before.
	in, taken, itself := home, copied, f.now != ""
	// Where that reads as a save cut short, or not at all, it tells nothing, and the text before is what is written into.
	_, untold := run.Changed(homesettings.Texts{Home: word, From: word, Launched: word, Now: in})
	cut := run.Unfinished(in, word) != nil
	if word.Exists && (untold == nil || cut) {
		if !itself {
			now, itself = in, true
		}
		if home, ran.launched, ran.from = word, word, word; cut {
			in, taken = word, word
		}
	}
	stands := home // the file as it is
	if itself {
		stands = now
	}
	saves := overs
	if itself {
		// THE FILE IS ONE TEXT AMONG THEM, the furthest on: it counts by when it was saved, as each of them does.
		saves = append([]overText{{path: f.file, file: true, way: -1, times: fileTimes(f)}}, overs...)
	}
	saves = inOrder(saves)
	var heard []overText        // the texts that tell something
	var whole homesettings.Text // the file before a text of it that told nothing, which said[told] says
	told := -1
	for i, over := range saves {
		if over.file {
			over.texts = homesettings.Texts{Home: home, From: ran.from, Launched: ran.launched, Now: now, Launches: wrote}
			change, why, changeErr := settingsChange(run, over.texts, keep, f.file, f.say, f.half)
			if _, unread := errors.AsType[*homesettings.RecordError](changeErr); unread {
				return held(changeErr)
			}
			if none, ok := errors.AsType[*unkept](changeErr); ok {
				return exitSettingsHeld, none.said(), changeErr
			}
			if changeErr != nil {
				return exitError, nil, changeErr
			}
			if why != "" {
				// WHAT AN EARLIER LOOK TOOK UP STAYS, where this one finds nothing to go by.
				told, said, stood, out = len(said), append(said, why), exitSettingsStood, exitSettingsOver
				if over.texts.Now = taken; ran.last.Exists {
					over.texts.Now = ran.last
				}
				if change, changeErr = run.Changed(over.texts); changeErr != nil {
					change = homesettings.Change{}
				}
			}
			over.change = change
			changes, heard = append(changes, change), append(heard, over)
			if whole = home; told >= 0 {
				if made, madeErr := run.Apply(home, changes...); madeErr == nil {
					whole = made.Text
				}
			}
			continue
		}
		over.texts.Home, over.texts.Launches = home, wrote
		made, madeErr := run.Apply(home, changes...)
		if over.after = over.after && madeErr == nil; over.after {
			over.texts.Home = made.Text
		}
		var short error
		if over.whole = word; !word.Exists {
			over.whole = over.texts.From
			short = run.Unfinished(home, over.whole)
		}
		over.told = short != nil
		kept, keptErr := keep.short(over, run, short)
		if keptErr != nil {
			return exitSettingsHeld, kept, keptErr
		}
		said = append(said, kept...)
		if errors.Is(short, homesettings.ErrUnread) { // nothing can be put into it
			stood = exitSettingsStood
			continue
		}
		change, why, changeErr := settingsChange(run, over.texts, keep, over.path, over.path, over.half)
		if one, unread := errors.AsType[*homesettings.RecordError](changeErr); unread {
			if one.At == "" {
				changeErr = &recordUnread{over.at, changeErr}
			}
			return held(changeErr)
		}
		if why != "" && !run.Reads(over.texts.Now) && slices.ContainsFunc(saves[i+1:], func(p overText) bool { return p.path == over.path }) {
			// A LATER SAVE STANDS THERE by now, so the path isn't given back for this one.
			why, changeErr = keep.asItStands(over.path, run, over.texts, fmt.Sprintf("an earlier file saved over the link at %s does not read as settings, so nothing of it counts", over.path))
		}
		if none, ok := errors.AsType[*unkept](changeErr); ok {
			return exitSettingsHeld, none.said(), changeErr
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
			aside, asideErr := keep.text(f.file, before)
			if stands, readErr := os.ReadFile(aside.at); asideErr != nil || readErr != nil || !bytes.Equal(stands, aside.text) { //nolint:gosec // the run's own script names it
				change = *change.Left
			} else {
				said = append(said, fmt.Sprintf("%s was saved over a link to %s, and what it lacks was taken out there. That file as it was before is %s", over.path, f.file, aside.named))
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
		over.change, over.spared = change, change.Spared
		if over.after {
			changes = run.Upon(changes, made, change)
		} else {
			changes = append(changes, change)
		}
		if why == "" {
			heard = append(heard, over)
		}
	}
	back, err := run.ApplyIn(in, home, changes...)
	switch {
	case errors.Is(err, homesettings.ErrUnread):
		return exitSettingsStood, append(said, f.say+" does not read as it was before the run, so nothing changed since is put into it"), nil
	case err != nil:
		return exitError, nil, err
	case len(none.Bytes) > 0:
		// THE PATH WAS A LINK LEADING NOWHERE, and is one again: a file in its place would hide
		// what it leads to once that is back.
		if back.Exists {
			why, keptErr := keep.asItStands(f.file, run, homesettings.Texts{Home: home, Launched: ran.launched, Now: now, Launches: wrote},
				fmt.Sprintf("%s was a link to %s before the run, where there was nothing, and is one again", f.say, none.Bytes))
			if none, ok := errors.AsType[*unkept](keptErr); ok {
				return exitSettingsHeld, none.said(), keptErr
			}
			said = append(said, why)
		} else if back.RemarksLost {
			said = append(said, f.say+settingsRemark)
		}
		return stood, said, nil
	}
	if told >= 0 {
		// A SAVE MADE FROM A FILE CUT SHORT LACKS WHAT THAT DID, and so does the file by it: as it was before, it stands beside it.
		// ONE THAT CHANGED THE ENTRY ITSELF looks the same from here, so the words claim no more than that it's held otherwise.
		if lacks := run.Short(whole, now, back.Text); len(lacks) > 0 {
			aside, wholeErr := keep.text(f.file, whole)
			if wholeErr != nil {
				none := &unkept{f.file, f.file, wholeErr}
				return exitSettingsHeld, none.said(), none
			}
			said[told] = strings.Replace(said[told], settingsGivenBack, fmt.Sprintf(
				"%s, but for what a text saved over a link to it holds otherwise or not at all: %s. That file as it was before is %s", settingsGivenBack, entriesNamed(lacks), aside.named), 1)
		}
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
	said = append(said, lacking(f.file, run, heard, back)...)
	fewer, fewerErr := keep.fewer(run, heard, stands, back.Text)
	if fewerErr != nil {
		return exitSettingsHeld, fewer, fewerErr
	}
	said = append(said, fewer...)
	if heard, err = stoodThere(f, home, heard); err != nil {
		return held(err)
	}
	unsure, unsureErr := unsureOf(keep, run, heard, back.Text)
	if unsureErr != nil {
		return exitSettingsHeld, unsure, unsureErr
	}
	said = append(said, unsure...)
	lost, lostErr := unheard(keep, run, heard, back.Text)
	if lostErr != nil {
		return exitSettingsHeld, lost, lostErr
	}
	said = append(said, lost...)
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

// unheard is what to say of every change one of saves, in their order, makes of the text it was made from and that back, the file as
// it is to stand, has not: THE CHECK ON ALL THAT WAS DONE BEFORE, whatever case led there. Its text is kept beside the file, without
// what is the run's, and named, WHERE A LATER ONE CHANGED THE SAME TOO: a file's times may be a harness's save of something else, or a
// run's end's. One that can't be kept is an error, and nothing is to change. What was only taken out, and is named, takes no file.
func unheard(keep keeping, run homesettings.Run, saves []overText, back homesettings.Text) (said []string, err error) {
	file := keep.file
	tells := make([][]homesettings.Told, len(saves))
	for i, save := range saves {
		tells[i] = run.Tells(save.texts)
	}
	// A CHANGE THE HOME HAD TAKEN UP BEFORE, as another run launched, is no text's among them any more: the last to change that again is named.
	var again []homesettings.Told
	for i, save := range slices.Backward(saves) {
		var before []string
		for _, one := range run.Overtaken(tells[i], save.texts.Home, back) {
			if !slices.ContainsFunc(again, one.Touches) {
				before = append(before, one.Path)
			}
		}
		if again = append(again, tells[i]...); len(before) == 0 || len(bytes.TrimSpace(save.texts.Home.Bytes)) == 0 {
			continue
		}
		aside, keptErr := keep.text(file, save.texts.Home)
		if keptErr != nil {
			none := &unkept{file, file, keptErr}
			return none.said(), none
		}
		said = append(said, fmt.Sprintf("%s was saved from a text older than another change of the same, and counts: %s. %s with that other change is %s", save.name(), entriesNamed(before), file, aside.named))
	}
	for i, save := range saves {
		var order []int // the texts that have it otherwise, the last to change each entry
		by, wrote := map[int][]string{}, map[int]bool{}
		for _, one := range run.Missing(tells[i], back, save.texts.Beside) {
			later := -1
			for j := range saves {
				if j > i && slices.ContainsFunc(tells[j], one.Touches) {
					later = j
				}
			}
			if later < 0 && one.Out && slices.Contains(save.spared, one.Path) || later >= 0 && saves[later].path == save.path {
				continue
			}
			wrote[later] = wrote[later] || later < 0 || !one.Out
			if by[later] = append(by[later], one.Path); !slices.Contains(order, later) {
				order = append(order, later)
			}
		}
		for _, later := range order {
			var say string
			switch entries := entriesNamed(by[later]); {
			case later < 0:
				say = fmt.Sprintf("%s was changed where %s has something else now: %s", save.name(), file, entries)
			case save.file:
				say = fmt.Sprintf("%s was changed during the run, and so was the file saved over the link at %s, which leads there: %s. What was saved at %s counts", file, saves[later].path, entries, saves[later].path)
			case saves[later].file:
				say = fmt.Sprintf("%s was changed during the run, and so was the file saved over the link at %s, which leads there: %s. What %s itself had counts", file, save.path, entries, file)
			default:
				say = fmt.Sprintf("files were saved over the links at %s and %s, both to %s, and each changed: %s. What %s has counts", save.path, saves[later].path, file, entries, saves[later].path)
			}
			if !wrote[later] {
				said = append(said, say)
				continue
			}
			kept, keptErr := keep.save(save, run, say)
			if keptErr != nil {
				return kept, keptErr
			}
			said = append(said, kept...)
		}
	}
	return said, nil
}

// unkept is a text of the file at path, not to be the settings file's, that has no place: NOTHING IS TO CHANGE THEN, since it
// stands nowhere else, and the next look tries again.
type unkept struct {
	file, path string
	err        error
}

func (u *unkept) Error() string {
	return "no place for what stands at " + u.path + ": " + u.err.Error()
}
func (u *unkept) Unwrap() error { return u.err }

// said is what to say of it: where it was to be kept, why it is not, and what would help.
func (u *unkept) said() []string {
	at, help := []words.Said{words.Said(u.err.Error())}, ""
	if none, ok := errors.AsType[*noPlace](u.err); ok {
		at, help = none.said(), ". It is kept once one of those is in a directory that is there and takes a new file"
		if none.full() {
			help = ". Make room on that disk, or in your quota"
		}
	}
	return []string{fmt.Sprintf("%s was not put back: %s, where what was saved at %s is to be kept, could not be written, so it stays as it is and is looked at again%s", u.file, words.And(at), u.path, help)}
}

// noPlace is each place a text was to be kept at, in their order, and why it is not there.
type noPlace struct{ tried []error }

func (n *noPlace) Error() string   { return words.And(n.said()) }
func (n *noPlace) Unwrap() []error { return n.tried }

// full is whether the last one had no room.
func (n *noPlace) full() bool { return noRoom(n.tried[len(n.tried)-1]) }

func (n *noPlace) said() (at []words.Said) {
	for _, err := range n.tried {
		one, ok := errors.AsType[*os.PathError](err)
		if !ok {
			at = append(at, words.Said(err.Error()))
			continue
		}
		at = append(at, words.Said(fmt.Sprintf("%s (%v)", one.Path, one.Err)))
	}
	return at
}

// noRoom is whether err is a disk's, or a quota's, that is full.
func noRoom(err error) bool { return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) }

// unsureOf is what to say of each of saves that nothing tells whether it was made from the file or from what its path led to before
// (unsure), where back, the file as it is to stand, has the file's own text and the save has not: SOMEBODY MAY HAVE SET IT BACK THERE, so the
// save's text is kept beside the file, and named. What the save changed itself is [unheard]'s to say, or counts.
func unsureOf(keep keeping, run homesettings.Run, saves []overText, back homesettings.Text) (said []string, err error) {
	for _, save := range saves {
		lost := run.Missing(save.unsure, back)
		var entries []string
		for _, one := range save.unsure {
			if !slices.ContainsFunc(lost, one.Touches) {
				entries = append(entries, one.Path)
			}
		}
		if len(entries) == 0 {
			continue
		}
		kept, keptErr := keep.save(save, run, fmt.Sprintf("%s was saved over a link to %s, which was saved since, and lacks what was changed there, or has it as it was before: %s. "+
			"Whether it was set back is not known, so what %s has counts", save.path, keep.file, entriesNamed(entries), keep.file))
		if keptErr != nil {
			return kept, keptErr
		}
		said = append(said, kept...)
	}
	return said, nil
}

// lacking is what to say of what one of saves changed, back has, and one nearer the home's path lacks, or has as it was: SOMEBODY MAY
// HAVE SET IT BACK THERE, which looks the same as a save from an older text, so it stays.
func lacking(file string, run homesettings.Run, saves []overText, back homesettings.Result) (said []string) {
	for _, save := range saves {
		for i, nearer := range saves {
			if nearer.file || nearer.path == save.path || nearer.way <= save.way || nearer.before(save) ||
				slices.ContainsFunc(saves[i+1:], func(o overText) bool { return o.path == nearer.path }) {
				continue
			}
			texts := nearer.texts
			where, when, kept := save.path, "", "in "+file
			if save.file {
				where, when, kept = file, " during the run", "there"
			} else {
				texts.Beside = homesettings.Text{}
			}
			if stood := run.Stood(save.texts.Home, save.change, back, texts); len(stood) > 0 {
				said = append(said, fmt.Sprintf("%s was saved over a link to %s, and lacks what was changed there%s, or has it as it was before. That change was kept %s: %s",
					nearer.path, where, when, kept, entriesNamed(stood)))
			}
		}
	}
	return said
}

// settingsChange is what the text t.Now, of the file at path called say, tells of the home's own,
// or that it tells nothing for sure, and why. WHAT ONE MADE FROM A HALF OF OURS LACKS may only not have been written yet
// (half, as -half says it): it changes nothing, and is kept.
func settingsChange(run homesettings.Run, t homesettings.Texts, keep keeping, path, say, half string) (homesettings.Change, string, error) {
	change, err := run.Changed(t)
	none := homesettings.Change{}
	switch {
	case errors.Is(err, homesettings.ErrEmpty):
		return none, say + " was left empty, as a save cut short leaves it, " + settingsGivenBack, nil
	case err == nil && (half == "" || !t.Now.Exists):
		return change, "", nil
	case half == halfLaunch && t.Home.Exists && bytes.Equal(t.Now.Bytes, t.Home.Bytes):
		return none, "", nil // the launch had not written it yet, nor had anybody else
	case err == nil, errors.Is(err, homesettings.ErrUnread) && half != "":
		// SAVED BY SOMEBODY AS A RUN WAS WRITING IT, before or over which text can't be told.
		why, keptErr := keep.asItStands(path, run, t, fmt.Sprintf("%s %s, "+settingsGivenBack, say, halves[half]))
		return none, why, keptErr
	case errors.Is(err, homesettings.ErrCut):
		why, keptErr := keep.asItStands(path, run, t, say+" holds only the beginning of what stood there, as a save cut short leaves it, "+settingsGivenBack)
		return none, why, keptErr
	case errors.Is(err, homesettings.ErrUnread):
		why, keptErr := keep.asItStands(path, run, t, say+" no longer reads as settings after the run, and is given back as it was before it")
		return none, why, keptErr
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
	way   int      // how many links on is the file: more, the nearer the home's own path
	times [2]int64 // of its last write and of its entry's last change, in seconds; none where they could not be asked
	file  bool     // the file itself, no link to it
	// change is what it says, of texts.Home.
	change homesettings.Change
	// spared is what it lacks and the file keeps, said ([homesettings.Change.Spared]).
	spared []string
	whole  homesettings.Text // the file as it was when this was saved
	told   bool              // that the file was cut short since is said, and this kept
	// link is what the path led to until the file was one, where this was saved before the file was last, and unsure each
	// place the file has otherwise than that, where nothing in this tells which of the two it was made from ([heldToLink]).
	link   *homesettings.Texts
	unsure []homesettings.Told
}

// before reports that o was saved before p for sure: earlier, or at the same path and taken up before it.
func (o overText) before(p overText) bool { return o.earlier(p) || o.path == p.path && !p.earlier(o) }

// name is the file saved there, for a sentence to begin with.
func (o overText) name() string {
	if o.file {
		return o.path
	}
	return "the file saved over the link at " + o.path
}

// earlier reports that o was saved before p for sure: BOTH OF ITS TIMES say so. One written by a program that keeps a file's
// time, or within the same second, can't be told; nor can a clock set back be seen, so what is outdone is named either way.
func (o overText) earlier(p overText) bool {
	return o.times[0] < p.times[0] && o.times[1] < p.times[1] && o.times[0] > 0 && o.times[1] > 0
}

// inOrder is overs with those saved earlier first, each path's own as they are. Where that can't be told, one further on
// the home's way goes first: who opens the home's own path reads what was saved there.
func inOrder(overs []overText) []overText {
	var paths [][]overText
	for _, o := range overs {
		if i := slices.IndexFunc(paths, func(p []overText) bool { return p[0].path == o.path }); i >= 0 {
			paths[i] = append(paths[i], o)
		} else {
			paths = append(paths, []overText{o})
		}
	}
	last := func(p []overText) overText { return p[len(p)-1] }
	slices.SortStableFunc(paths, func(a, b []overText) int { return last(a).way - last(b).way })
	ordered := make([]overText, 0, len(overs))
	for len(paths) > 0 {
		// THE FIRST THAT NONE IS EARLIER THAN: there always is one, the earliest write.
		i := slices.IndexFunc(paths, func(p []overText) bool {
			return !slices.ContainsFunc(paths, func(q []overText) bool { return last(q).earlier(last(p)) })
		})
		ordered, paths = append(ordered, paths[i]...), slices.Delete(paths, i, i+1)
	}
	return ordered
}

// timesIn is the two times text begins with: none where a program could not say, or answered something else.
func timesIn(text string) (times [2]int64) {
	if _, err := fmt.Sscan(text, &times[0], &times[1]); err != nil {
		return [2]int64{}
	}
	return times
}

// fileTimes is those noted of the file as the text -now names was read of it: the look's own, or the last one's that it goes by.
func fileTimes(f flags) [2]int64 {
	at := f.base + settingsTimes
	if last := filepath.Join(f.base+settingsRan, settingsLast); f.now == last {
		at = last + settingsTimes
	}
	text, err := settingsText(at)
	if err != nil {
		return [2]int64{}
	}
	return timesIn(string(text.Bytes))
}

// stoodThere is saves with what stood at a path as the run's hold of it became one of the file's (the executor's `hzturn`), or what
// had been taken up of the file as its hold became one of the path (`hzmoved`), before those saved there since: FOR THE CHECK ALONE,
// held to what the person had there, where no look has taken that text up. None of saves need say so, since one made from it holds
// what it added as any of its launches wrote it.
func stoodThere(f flags, home homesettings.Text, saves []overText) ([]overText, error) {
	copied, ok := strings.CutSuffix(f.mine, settingsMine)
	if !ok {
		return saves, nil
	}
	at := copied + settingsTurned
	text, err := settingsText(filepath.Join(at, "text"))
	own, ownErr := settingsText(filepath.Join(at, "own"))
	if err = errors.Join(err, ownErr); err != nil {
		return nil, &recordUnread{at, err}
	}
	if !text.Exists {
		return saves, nil
	}
	path, err := os.ReadFile(filepath.Join(at, "path")) //nolint:gosec // the run's own script names it
	if err != nil {
		return nil, &recordUnread{at, err}
	}
	stood := overText{at: at, path: strings.TrimSuffix(string(path), "\n"), texts: homesettings.Texts{Home: home, From: own, Launched: own, Now: text, Seen: true, Over: true}}
	first := 0
	for i, save := range slices.Backward(saves) {
		if save.path != stood.path {
			continue
		}
		if save.texts.Now.Exists && bytes.Equal(save.texts.Now.Bytes, text.Bytes) {
			return saves, nil
		}
		first = i
	}
	return slices.Insert(slices.Clone(saves), first, stood), nil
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
		if when, whenErr := os.ReadFile(filepath.Join(at, settingsWhen)); whenErr == nil { //nolint:gosec // as above
			way, times, _ := strings.Cut(string(when), "\n")
			o.way, _ = strconv.Atoi(way)
			o.times = timesIn(times)
		}
		if err = o.readLink(); err != nil {
			return nil, &recordUnread{at, err}
		}
		overs = append(overs, o)
	}
	return overs, nil
}

// readLink reads what o's path led to until the file was one, where o was saved before the file was last ([settingsBefore]). One a launch
// has since written the text of is held to that.
func (o *overText) readLink() error {
	if o.texts.Seen {
		return nil
	}
	at := filepath.Join(o.at, settingsBefore)
	since, err := os.ReadFile(filepath.Join(at, settingsWhen)) //nolint:gosec // the run's own script names it
	if errors.Is(err, os.ErrNotExist) || err == nil && !o.earlier(overText{times: timesIn(string(since))}) {
		return nil
	}
	if err != nil {
		return err
	}
	launched, launchedErr := settingsText(filepath.Join(at, "launched"))
	from, fromErr := settingsText(filepath.Join(at, "from"))
	if err = errors.Join(launchedErr, fromErr); err != nil {
		return err
	}
	o.link = &homesettings.Texts{Launched: launched, From: from}
	return nil
}

// heldToLink is overs, each saved before the file was last held to what its path led to till then (link), own being the file as it stood then.
// THAT IT WAS MADE FROM THAT IS ONLY PROBABLE: somebody may have saved the file, then this one from it, and the file again. One with the
// file's own text in a place where that differs from what the link led to was made from the file, and stays held to it. One that has it in none
// looks the same either way, and says which places those are (unsure).
func heldToLink(run homesettings.Run, own homesettings.Text, overs []overText) []overText {
	for i := range overs {
		o := &overs[i]
		if o.link == nil {
			continue
		}
		differs := run.Tells(homesettings.Texts{Launched: o.link.Launched, From: o.link.From, Now: own})
		if len(run.Missing(differs, o.texts.Now)) < len(differs) {
			continue
		}
		o.texts.Launched, o.texts.From, o.unsure = o.link.Launched, o.link.From, differs
	}
	return overs
}

// heldToReadable is overs, each that was saved where one stood that doesn't read held to what that one was: SOMEBODY'S SLIP TELLS NOTHING
// of what they changed since. A LAUNCH'S RECORD HAS NO [settingsSeen], and is waited for where it doesn't read. The slip is the nearest before,
// as the same one may stand there twice; where its record is gone, the last launch it is.
func heldToReadable(run homesettings.Run, ran ranTexts, overs []overText) []overText {
	for i := range overs {
		o := &overs[i]
		if !o.texts.Seen || run.Reads(o.texts.Launched) {
			continue
		}
		slip := overText{texts: homesettings.Texts{Launched: ran.launched, From: ran.from}}
		for _, p := range slices.Backward(overs[:i]) { // each held to what reads by now
			if p.path == o.path && p.texts.Now.Exists && bytes.Equal(p.texts.Now.Bytes, o.texts.Launched.Bytes) {
				slip = p
				break
			}
		}
		o.texts.Launched, o.texts.From, o.texts.Seen, o.after = slip.texts.Launched, slip.texts.From, slip.texts.Seen, slip.after
	}
	return overs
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

// short keeps a file saved over a link whole beside file, which is home and short of what it had: WHAT THAT LACKS IS IN THE SAVE
// ALONE, and nothing shows that anybody took it out. Nothing where the save lacks it too, or nobody has saved there.
func (k keeping) short(save overText, run homesettings.Run, short error) ([]string, error) {
	file, t := k.file, save.texts
	if short == nil || !t.Now.Exists || bytes.Equal(t.Now.Bytes, t.Launched.Bytes) {
		return nil, nil
	}
	say := "%s was cut short after %s was saved over a link to it, and may lack what that had"
	if errors.Is(short, homesettings.ErrUnread) {
		say = "%s does not read as settings, so what was saved at %s, a link to it, is not put into it"
	}
	return k.save(save, run, fmt.Sprintf(say, file, save.path))
}

// fewer keeps such a save beside the file where that, stands, lacks entries it had as the save was made and the save has, and back is not to
// have them either: SOMEBODY TOOK THEM OUT THERE, or a save of the file was cut short between two entries, whatever it changed above that.
func (k keeping) fewer(run homesettings.Run, saves []overText, stands, back homesettings.Text) (said []string, err error) {
	for _, save := range saves {
		if save.file || save.told || !save.texts.Now.Exists || len(run.Gone(save.whole, stands, back, save.texts.Now)) == 0 {
			continue
		}
		kept, keptErr := k.save(save, run, fmt.Sprintf(
			"%s lacks entries it had before %s was saved over a link to it, and whether somebody took them out or a save was cut short cannot be told", k.file, save.path))
		if keptErr != nil {
			return kept, keptErr
		}
		said = append(said, kept...)
	}
	return said, nil
}

// save keeps what was saved at save's path beside the file, without what is a run's, and is what to say of it, say first.
func (k keeping) save(save overText, run homesettings.Run, say string) ([]string, error) {
	// WHAT IT WAS READ FROM IS NO TEXT OF THE HOME'S: that may hold a run's too, as an earlier look took it up. It counts as one more launch's, whose
	// own are what it wrote beyond that.
	t := save.texts
	t.Launches = append(slices.Clone(t.Launches), homesettings.Launch{From: t.From, Launched: t.Launched})
	t.Home = homesettings.Text{}
	if run.Reads(k.own) {
		t.Home = k.own
	}
	t.Launched = t.Home
	text, ok := homesettings.Kept(t, run)
	if !ok {
		return []string{say + ". What " + save.path + " had is not kept, since the run's own entries could not be taken out of it for sure"}, nil
	}
	aside, err := k.text(k.file, homesettings.Text{Bytes: text, Exists: true})
	if err != nil {
		none := &unkept{k.file, save.path, err}
		return none.said(), none
	}
	return []string{say + ". What " + save.path + " had is " + aside.named + settingsLess}, nil
}

// settingsLess is what is said of a text kept by [homesettings.Kept].
const settingsLess = ", without what was the run's"

// asItStands keeps the file at path as it stands beside it, without what is a run's
// ([homesettings.Kept]), and is what to say of it, why first.
func (k keeping) asItStands(path string, run homesettings.Run, t homesettings.Texts, why string) (string, error) {
	text, ok := homesettings.Kept(t, run)
	if !ok {
		return why + ". What stood there is not kept, since the run's own entries could not be taken out of it for sure", nil
	}
	aside, err := k.text(path, homesettings.Text{Bytes: text, Exists: true})
	switch {
	case err != nil:
		return "", &unkept{k.file, path, err}
	case aside.before:
		return why + ". What stood there is " + aside.named, nil
	}
	return why + ". What stood there is " + aside.named + settingsLess, nil
}

// keeping is where a text of the settings file that is not to be its own is kept ([keeping.place]): file is that file, home the
// run's own copy of it in the box's home, own what the home had there, form how it is written. The file's own directory, closed during the run, never gets
// here: the put-back's lock beside the file fails first.
type keeping struct {
	file, home string
	own        homesettings.Text
	form       homesettings.Form
}

// asideText is a text kept: where, that place as it is said, and whether it stood there already.
type asideText struct {
	at, named string
	before    bool
	text      []byte
}

// text keeps one beside path, without what has the form of a run's in it ([homesettings.Form.WithoutFormed]), wherever it is kept.
func (k keeping) text(path string, text homesettings.Text) (asideText, error) {
	aside := asideText{text: k.form.WithoutFormed(text).Bytes}
	at, before, err := k.place(path, aside.text, setAside)
	if err != nil {
		return aside, err
	}
	if aside.at, aside.named, aside.before = at, at, before; k.home != "" && strings.HasPrefix(at, k.home+settingsKept) {
		aside.named += ", until this box is removed"
	}
	return aside, nil
}

// place has text kept beside path, else beside the settings file, else beside the run's copy in the box's home: WHATEVER FAILS AT ONE,
// THE NEXT IS TRIED, since a directory that is gone, or closed, stays so and would hold the file for good. It is never made again.
// ALONE A PLACE WITH NO ROOM ENDS IT, though a later one may have some: room comes back by itself, and what the box's home keeps goes
// with the box.
func (k keeping) place(path string, text []byte, keep func(path string, text []byte) (string, bool, error)) (string, bool, error) {
	none := &noPlace{}
	for i, beside := range []string{path, k.file, k.home} {
		if beside == "" || i == 1 && beside == path {
			continue
		}
		at, before, err := keep(beside, text)
		if err == nil {
			return at, before, nil
		}
		if none.tried = append(none.tried, err); noRoom(err) {
			break
		}
	}
	return "", false, none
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
