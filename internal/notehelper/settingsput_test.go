package main

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// numberOf is a file's number as `ls -di` prints it.
func numberOf(t *testing.T, path string) string {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	stat, _ := statOf(info)
	return strconv.FormatUint(stat.Ino, 10)
}

// SETTINGS-PUT WRITES THE FILE THAT WAS LOOKED AT AND NO OTHER: one put at its path since, a link there, another text, and
// what is no file or can't be written all stay as they are, and only where it did nothing for a reason of its own does it
// leave the caller to write. Then the text it was handed is unread, for the caller to write whole.
//
// Mutations, each red: ask for no number; for no text; read stdin on; give the time of the text whatever -was says.
func TestSettingsPutWritesTheFileLookedAtAndNoOther(t *testing.T) {
	const was, text = "was = 1\nand = 2\n", "own = 1\n"
	for name, c := range map[string]struct {
		does   func(at, theirs string) error // since the look
		code   int
		stands string // what the path reads after
		was    string // what -was names, "" for nothing: a launch's
	}{
		"as looked at":       {func(string, string) error { return nil }, exitDone, text, "600"},
		"its mode set since": {func(string, string) error { return nil }, exitDone, text, "640"},
		"a launch's":         {func(string, string) error { return nil }, exitDone, text, ""},
		"saved by a rename":  {func(at, theirs string) error { return os.Rename(theirs, at) }, exitPutOther, "theirs = 1\n", "600"},
		"the same text by a rename": {func(at, theirs string) error {
			return errors.Join(os.WriteFile(theirs, []byte(was), 0o600), os.Rename(theirs, at))
		}, exitPutOther, was, "600"},
		"saved in place":            {func(at, _ string) error { return os.WriteFile(at, []byte("mine = 1\n"), 0o600) }, exitPutOther, "mine = 1\n", "600"},
		"a link":                    {func(at, theirs string) error { return errors.Join(os.Remove(at), os.Symlink(theirs, at)) }, exitPutOther, "theirs = 1\n", "600"},
		"a link to the file itself": {func(at, theirs string) error { return errors.Join(os.Rename(at, theirs), os.Symlink(theirs, at)) }, exitPutOther, was, "600"},
		"gone":                      {func(at, _ string) error { return os.Remove(at) }, exitPutOther, "", "600"},
		"a directory":               {func(at, _ string) error { return errors.Join(os.Remove(at), os.Mkdir(at, 0o700)) }, exitPutOther, "", "600"},
		"a named pipe":              {func(at, _ string) error { return errors.Join(os.Remove(at), syscall.Mkfifo(at, 0o600)) }, exitPutOther, "", "600"},
		"closed to writes":          {func(at, _ string) error { return os.Chmod(at, 0o400) }, exitPutNot, was, "600"},
		"closed to its owner":       {func(at, _ string) error { return os.Chmod(at, 0) }, exitPutNot, was, "600"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			at, theirs, look, copied := filepath.Join(dir, "at"), filepath.Join(dir, "theirs"), filepath.Join(dir, "look"), filepath.Join(dir, "copy")
			when := time.Unix(1e9, 123456789)
			if err := errors.Join(os.WriteFile(at, []byte(was), 0o600), os.WriteFile(theirs, []byte("theirs = 1\n"), 0o600), os.WriteFile(look, []byte(was), 0o600),
				os.WriteFile(copied, []byte(text), 0o600), os.Chmod(copied, 0o644), os.Chtimes(copied, when, when)); err != nil { //nolint:gosec // the mode a put-back is to give
				t.Fatal(err)
			}
			number := numberOf(t, at)
			if err := c.does(at, theirs); err != nil {
				t.Fatal(err)
			}
			if c.code == exitPutNot && os.Getuid() == 0 {
				t.Fatal("run as root, whom no mode keeps from a file: the suite's boxes run it as another user")
			}
			from, err := os.Open(copied)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = from.Close() }()
			var stderr bytes.Buffer
			code, once := runOnce(t.Context(), []string{"-adapter", "settings-put", "-file", at, "-number", number, "-now", look, "-was", c.was}, os.Getenv, from, io.Discard, &stderr)
			if !once || code != c.code {
				t.Fatalf("settings-put = %d (%v), want %d: %s", code, once, c.code, stderr.String())
			}
			if rest, _ := io.ReadAll(from); string(rest) != text {
				t.Errorf("of the text handed %q is left to read, want all of it", rest)
			}
			info, statErr := os.Lstat(at)
			if statErr == nil && info.Mode().Perm()&0o400 == 0 {
				if err = os.Chmod(at, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if statErr == nil && (info.Mode().IsRegular() || info.Mode()&fs.ModeSymlink != 0) || c.stands != "" {
				if got, _ := os.ReadFile(at); string(got) != c.stands {
					t.Errorf("the path reads %q, want %q", got, c.stands)
				}
			}
			if c.code != exitDone {
				return
			}
			want := fs.FileMode(0o644)
			if c.was != "600" {
				want = 0o600
			}
			if info.Mode().Perm() != want {
				t.Errorf("the file has the mode %o, want %o", info.Mode().Perm(), want)
			}
			if _, procErr := os.Stat("/proc/self/fd"); procErr == nil && info.ModTime().Equal(when) != (c.was != "") {
				t.Errorf("the file has the time %v; the text's is %v", info.ModTime(), when)
			}
		})
	}
}

// SETTINGS-MODE GIVES THE FILE THAT WAS LOOKED AT ITS MODE, and nothing another file at its path, nor one a link there leads to.
//
// Mutations, each red: ask for no number; follow a link; wait for a pipe's other end.
func TestSettingsModeChangesTheFileLookedAtAndNoOther(t *testing.T) {
	for name, c := range map[string]struct {
		does func(at, theirs string) error
		code int
		mode string
		want fs.FileMode // of what the path leads to
	}{
		"as looked at":      {func(string, string) error { return nil }, exitDone, "600", 0o600},
		"saved by a rename": {func(at, theirs string) error { return os.Rename(theirs, at) }, exitPutOther, "600", 0o640},
		"a link":            {func(at, theirs string) error { return errors.Join(os.Remove(at), os.Symlink(theirs, at)) }, exitPutOther, "600", 0o640},
		"a link to the file itself": {func(at, theirs string) error { return errors.Join(os.Rename(at, theirs), os.Symlink(theirs, at)) },
			exitPutOther, "600", 0o644},
		"a named pipe": {func(at, _ string) error {
			return errors.Join(os.Remove(at), syscall.Mkfifo(at, 0o600), os.Chmod(at, 0o640)) //nolint:gosec // a mode no put-back closes a file with
		}, exitPutOther, "600", 0o640},
		"no mode":          {func(string, string) error { return nil }, exitUsage, "u+w", 0o644},
		"more than a mode": {func(string, string) error { return nil }, exitUsage, "4755", 0o644},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			at, theirs := filepath.Join(dir, "at"), filepath.Join(dir, "theirs")
			if err := errors.Join(os.WriteFile(at, nil, 0o600), os.WriteFile(theirs, nil, 0o600), os.Chmod(at, 0o644), os.Chmod(theirs, 0o640)); err != nil { //nolint:gosec // modes no put-back closes a file with
				t.Fatal(err)
			}
			number := numberOf(t, at)
			if err := c.does(at, theirs); err != nil {
				t.Fatal(err)
			}
			code, once := runOnce(t.Context(), []string{"-adapter", "settings-mode", "-file", at, "-number", number, "-mode", c.mode}, os.Getenv, nil, io.Discard, io.Discard)
			info, err := os.Stat(at)
			if !once || code != c.code || err != nil {
				t.Fatalf("settings-mode = %d (%v), want %d; the file: %v", code, once, c.code, err)
			}
			if info.Mode().Perm() != c.want {
				t.Errorf("the path's file has the mode %o, want %o", info.Mode().Perm(), c.want)
			}
		})
	}
}

// A FILE NOTHING IS HELD OF ANY MORE IS REPLACED BY AN EXCHANGE, over the text that was looked at and no other: whatever somebody saves
// in the same moment is there afterwards, the newest of several, its mode with it, and a file removed stays removed.
//
// Mutations, each red: ask for no number; for no text; judge nothing that came out; ask for no mode; take any failure for no exchange.
// Not parallel: it stands in for swapSettings.
func TestSettingsSwapReplacesTheTextLookedAtAndNoOther(t *testing.T) {
	t.Cleanup(func() { swapSettings = exchangeNames })
	const own, next = "own = 1\nrun = 1\n", "own = 1\n"
	saves := func(t *testing.T, at, text string, mode fs.FileMode) {
		t.Helper()
		if err := errors.Join(os.WriteFile(at+".mine", []byte(text), mode), os.Chmod(at+".mine", mode), os.Rename(at+".mine", at)); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		before func(t *testing.T, at string)                      // since the look
		swap   func(t *testing.T, n int, staged, at string) error // in the exchange's place, its nth
		code   int
		stands string // "" for no file
		mode   fs.FileMode
	}{
		"as looked at":      {code: exitDone, stands: next, mode: 0o640},
		"saved by a rename": {before: func(t *testing.T, at string) { saves(t, at, own, 0o600) }, code: exitPutOther, stands: own, mode: 0o600},
		"saved in place": {before: func(t *testing.T, at string) {
			if err := os.WriteFile(at, []byte("mine\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, code: exitPutOther, stands: "mine\n", mode: 0o640},
		"saved at the exchange": {swap: func(t *testing.T, n int, staged, at string) error {
			if n == 1 {
				saves(t, at, "mine\n", 0o600)
			}
			return exchangeNames(staged, at)
		}, code: exitPutOther, stands: "mine\n", mode: 0o600},
		"saved at the exchange, in the mode it had": {swap: func(t *testing.T, n int, staged, at string) error {
			if n == 1 {
				saves(t, at, "mine\n", 0o640)
			}
			return exchangeNames(staged, at)
		}, code: exitPutOther, stands: "mine\n", mode: 0o640},
		"saved once more as that goes back": {swap: func(t *testing.T, n int, staged, at string) error {
			if n < 3 {
				saves(t, at, "mine "+strconv.Itoa(n)+"\n", 0o600)
			}
			return exchangeNames(staged, at)
		}, code: exitPutOther, stands: "mine 2\n", mode: 0o600},
		"removed as a save goes back": {swap: func(t *testing.T, n int, staged, at string) error {
			if n == 1 {
				saves(t, at, "mine\n", 0o600)
			} else if err := os.Remove(at); err != nil {
				t.Fatal(err)
			}
			return exchangeNames(staged, at)
		}, code: exitPutOther},
		"made private at the exchange": {swap: func(t *testing.T, n int, staged, at string) error {
			if n == 1 {
				if err := os.Chmod(at, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			return exchangeNames(staged, at)
		}, code: exitPutOther, stands: own, mode: 0o600},
		"no exchange here":       {swap: func(*testing.T, int, string, string) error { return errors.ErrUnsupported }, code: exitDone, stands: next, mode: 0o640},
		"the exchange is denied": {swap: func(*testing.T, int, string, string) error { return syscall.EACCES }, code: exitError, stands: own, mode: 0o640},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			at, now := filepath.Join(dir, "tool.json"), filepath.Join(t.TempDir(), "now")
			saves(t, at, own, 0o640)
			saves(t, now, own, 0o600)
			number := numberOf(t, at)
			if c.before != nil {
				c.before(t, at)
			}
			n := 0
			swapSettings = exchangeNames
			if c.swap != nil {
				swapSettings = func(staged, file string) error { n++; return c.swap(t, n, staged, file) }
			}
			var said strings.Builder
			code := runSettingsSwap(t.Context(), flags{file: at, number: number, now: now}, strings.NewReader(next), io.Discard, &said, os.Getenv)
			if code != c.code || (code == exitError) != (said.Len() != 0) {
				t.Errorf("it answers %d saying %q, want %d", code, said.String(), c.code)
			}
			standsAs(t, at, c.stands, c.mode)
		})
	}
}

// WHAT A RUN KILLED RIGHT BEHIND THE EXCHANGE LEFT IS SETTLED BY THE NEXT, before it does anything else: the text that was read goes, a save
// that was displaced goes back where nobody saved since, and else stays, named; one still being written goes.
//
// Mutations, each red: settle nothing; remove what is left unread.
func TestWhatASettingsSwapCutShortLeftIsSettled(t *testing.T) {
	t.Cleanup(func() { swapSettings = exchangeNames })
	const own, next = "own = 1\nrun = 1\n", "own = 1\n"
	for name, c := range map[string]struct{ displaced, later, stands, kept string }{
		"nothing saved":                          {displaced: own, stands: next},
		"a save displaced":                       {displaced: "mine\n", stands: "mine\n"},
		"a save displaced, and one since":        {displaced: "mine\n", later: "later\n", stands: "later\n", kept: "mine\n"},
		"nothing saved then, and one save since": {displaced: own, later: "later\n", stands: "later\n"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			at, now := filepath.Join(dir, "tool.json"), filepath.Join(t.TempDir(), "now")
			write := func(path, text string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			write(at, own)
			write(now, own)
			write(at+settingsStaged+writingMark+"1", "ow")
			killed := errors.New("killed")
			swapSettings = func(staged, file string) error {
				write(file, c.displaced)
				if err := exchangeNames(staged, file); err != nil {
					t.Fatal(err)
				}
				panic(killed)
			}
			func() {
				defer func() {
					if got := recover(); got != killed { //nolint:errorlint // the very value
						t.Fatalf("it wasn't cut short: %v", got)
					}
				}()
				runSettingsSwap(t.Context(), flags{file: at, number: numberOf(t, at), now: now}, strings.NewReader(next), io.Discard, io.Discard, os.Getenv)
			}()
			swapSettings = exchangeNames
			if c.later != "" {
				write(at, c.later)
			}
			var said strings.Builder
			if code := runSettingsSwap(t.Context(), flags{file: at}, strings.NewReader(""), io.Discard, &said, os.Getenv); code != exitDone {
				t.Errorf("the next answers %d saying %q", code, said.String())
			}
			left, err := filepath.Glob(at + ".*")
			if err != nil {
				t.Fatal(err)
			}
			if c.kept == "" {
				if len(left) != 0 || said.Len() != 0 {
					t.Errorf("left beside the file: %q; said %q", left, said.String())
				}
			} else if len(left) != 1 || !strings.Contains(said.String(), left[0]) {
				t.Errorf("left beside the file: %q, want the save, and it named; said %q", left, said.String())
			} else if raw, err := os.ReadFile(left[0]); err != nil || string(raw) != c.kept {
				t.Errorf("what is left holds %q (%v), want %q", raw, err, c.kept)
			}
			standsAs(t, at, c.stands, 0o600)
		})
	}
}

// standsAs holds the file at path to text and mode, or to being gone where text is "", with nothing staged beside it but where it says.
func standsAs(t *testing.T, path, text string, mode fs.FileMode) {
	t.Helper()
	raw, err := os.ReadFile(path) //nolint:gosec // the test's own
	if text == "" {
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the file reads %q (%v), want none", raw, err)
		}
		return
	}
	info, statErr := os.Stat(path)
	if err = errors.Join(err, statErr); err != nil {
		t.Fatal(err)
	}
	if string(raw) != text || info.Mode().Perm() != mode {
		t.Errorf("the file reads %q with the mode %o, want %q and %o", raw, info.Mode().Perm(), text, mode)
	}
}
