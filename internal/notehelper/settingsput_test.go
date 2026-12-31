package main

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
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
// Mutations, each red: ask for no number; for no text; read stdin on.
func TestSettingsPutWritesTheFileLookedAtAndNoOther(t *testing.T) {
	const was, text = "was = 1\nand = 2\n", "own = 1\n"
	for name, c := range map[string]struct {
		does   func(at, theirs string) error // since the look
		code   int
		stands string // what the path reads after
		other  bool   // -was names another mode than the file's
	}{
		"as looked at":       {func(string, string) error { return nil }, exitDone, text, false},
		"its mode set since": {func(string, string) error { return nil }, exitDone, text, true},
		"saved by a rename":  {func(at, theirs string) error { return os.Rename(theirs, at) }, exitPutOther, "theirs = 1\n", false},
		"the same text by a rename": {func(at, theirs string) error {
			return errors.Join(os.WriteFile(theirs, []byte(was), 0o600), os.Rename(theirs, at))
		}, exitPutOther, was, false},
		"saved in place":            {func(at, _ string) error { return os.WriteFile(at, []byte("mine = 1\n"), 0o600) }, exitPutOther, "mine = 1\n", false},
		"a link":                    {func(at, theirs string) error { return errors.Join(os.Remove(at), os.Symlink(theirs, at)) }, exitPutOther, "theirs = 1\n", false},
		"a link to the file itself": {func(at, theirs string) error { return errors.Join(os.Rename(at, theirs), os.Symlink(theirs, at)) }, exitPutOther, was, false},
		"gone":                      {func(at, _ string) error { return os.Remove(at) }, exitPutOther, "", false},
		"a directory":               {func(at, _ string) error { return errors.Join(os.Remove(at), os.Mkdir(at, 0o700)) }, exitPutOther, "", false},
		"a named pipe":              {func(at, _ string) error { return errors.Join(os.Remove(at), syscall.Mkfifo(at, 0o600)) }, exitPutOther, "", false},
		"closed to writes":          {func(at, _ string) error { return os.Chmod(at, 0o400) }, exitPutNot, was, false},
		"closed to its owner":       {func(at, _ string) error { return os.Chmod(at, 0) }, exitPutNot, was, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			at, theirs, look, copied := filepath.Join(dir, "at"), filepath.Join(dir, "theirs"), filepath.Join(dir, "look"), filepath.Join(dir, "copy")
			when := time.Unix(1e9, 123456789)
			if err := errors.Join(os.WriteFile(at, []byte(was), 0o600), os.WriteFile(theirs, []byte("theirs = 1\n"), 0o600), os.WriteFile(look, []byte(was), 0o600),
				os.WriteFile(copied, []byte(text), 0o600), os.Chmod(copied, 0o644), os.Chtimes(copied, when, when)); err != nil { //nolint:gosec // the mode a put-back is to give
				t.Fatal(err)
			}
			number, mode := numberOf(t, at), "600"
			if err := c.does(at, theirs); err != nil {
				t.Fatal(err)
			}
			if c.other {
				mode = "640"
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
			code, once := runOnce(t.Context(), []string{"-adapter", "settings-put", "-file", at, "-number", number, "-now", look, "-was", mode}, os.Getenv, from, io.Discard, &stderr)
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
			if c.other {
				want = 0o600
			}
			if info.Mode().Perm() != want {
				t.Errorf("the file has the mode %o, want %o", info.Mode().Perm(), want)
			}
			if _, procErr := os.Stat("/proc/self/fd"); procErr == nil && !info.ModTime().Equal(when) {
				t.Errorf("the file has the time %v, want %v", info.ModTime(), when)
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
