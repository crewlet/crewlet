package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

// What settings-put and settings-mode answer beside [exitDone]. exitPutNot IS THE ONE THAT LEAVES THE CALLER ITS OWN WAY: the
// file is as it was. Any other says that it may not be, or that it is somebody's by now, so a caller looks at it again.
const (
	exitPutNot = 15 // nothing was done
	// exitPutOther: the path has another file by now, or this one another text. Nothing was written; settings-mode may have given its mode
	// to the file it was handed, which the path has no more.
	exitPutOther = 16
	// exitPutOver: the file was written, and the path has another by now. That is NO CASE FOR A NEW LOOK as after exitPutOther: it may
	// have been made of the half that stood there, and read for itself would pass for the whole of what somebody saved.
	exitPutOver = 17
)

// runSettingsPut is the settings-put adapter: it writes stdin, a file, over the file at -file, whose number is -number, ON ONE
// OPEN FILE: a program that opens the path by itself writes over whatever was saved there since somebody last looked.
// -now is the text that look read, where it read one, and -was the mode the file has to have to be given stdin's. Without -was, a
// launch's, it keeps its mode and has the time of the write: only what is given back has the time it had.
//
// THE FILE IS CUT FIRST AND WRITTEN THEN: a write cut short leaves a beginning of the text, which the executor's script
// knows for what it is; the new beginning with the old end after it would read as somebody's save.
func runSettingsPut(_ context.Context, f flags, stdin io.Reader, _, stderr io.Writer, _ func(string) string) int {
	from, ok := stdin.(*os.File)
	if !ok || f.file == "" || f.number == "" {
		fmt.Fprintln(stderr, "notehelper: it takes -file and -number, and a file at stdin")
		return exitUsage
	}
	// READ WITHOUT MOVING IN IT: the script shares what it opened, and writes it by itself after exitPutNot.
	text, err := io.ReadAll(io.NewSectionReader(from, 0, maxSettingsBytes+1))
	own, statErr := from.Stat()
	if err != nil || statErr != nil || len(text) > maxSettingsBytes {
		return exitPutNot
	}
	file, code := openNumbered(f.file, f.number, os.O_RDWR)
	if code != exitDone {
		return code
	}
	defer func() { _ = file.Close() }()
	if f.now != "" {
		read, readErr := settingsText(f.now)
		stands, standsErr := io.ReadAll(io.LimitReader(file, maxSettingsBytes+1))
		if readErr != nil || standsErr != nil || !read.Exists {
			return exitPutNot
		}
		if !bytes.Equal(stands, read.Bytes) {
			return exitPutOther
		}
	}
	if !stillAt(f.file, file) { // renamed since it was opened: its text is no longer what the path has
		return exitPutOther
	}
	if err = file.Truncate(0); err != nil {
		return exitPutNot
	}
	if _, err = file.WriteAt(text, 0); err != nil {
		fmt.Fprintf(stderr, "notehelper: writing %s: %v\n", f.file, err)
		return exitError
	}
	// What can't be given here the script gives by the path, and says where it can't either.
	if f.was != "" {
		if mode, modeErr := modeOf(file); modeErr == nil && mode == f.was {
			_ = file.Chmod(own.Mode())
		}
		_ = os.Chtimes("/proc/self/fd/"+strconv.FormatUint(uint64(file.Fd()), 10), own.ModTime(), own.ModTime())
	}
	if !stillAt(f.file, file) {
		return exitPutOver
	}
	return exitDone
}

// runSettingsMode is the settings-mode adapter: it gives the file at -file, whose number is -number, the mode -mode, as
// [runSettingsPut] writes one.
func runSettingsMode(_ context.Context, f flags, _ io.Reader, _, stderr io.Writer, _ func(string) string) int {
	mode, err := strconv.ParseUint(f.mode, 8, 32)
	if err != nil || mode > uint64(fs.ModePerm) || f.file == "" || f.number == "" {
		fmt.Fprintln(stderr, "notehelper: it takes -file, -number and -mode, three octal digits at most")
		return exitUsage
	}
	file, code := openNumbered(f.file, f.number, os.O_RDONLY)
	if code != exitDone {
		return code
	}
	defer func() { _ = file.Close() }()
	if err = file.Chmod(fs.FileMode(mode)); err != nil {
		return exitPutNot
	}
	if !stillAt(f.file, file) {
		return exitPutOther
	}
	return exitDone
}

// swapSettings has two files change places ([exchangeNames]); a test stands in for it to save, or to be cut short.
var swapSettings = exchangeNames

// settingsStaged is what the name of a settings file's next text ends the file's own with ([exchange]).
const settingsStaged = ".crewlet-set-"

// runSettingsSwap is the settings-swap adapter: it puts stdin in the place of the file at -file, whose number is -number and whose
// text the look read is -now, in its own mode, BY AN EXCHANGE ([exchange]) AND NOT BY [runSettingsPut]: that cuts the file first, and a
// write cut short is finished from the held copy. This is for a file nothing is held of any more, all there is of what
// somebody saved. What a run cut short left beside it is settled first, and that is all where there is no -number.
func runSettingsSwap(_ context.Context, f flags, stdin io.Reader, _, stderr io.Writer, _ func(string) string) int {
	if f.file == "" || f.number != "" && f.now == "" {
		fmt.Fprintln(stderr, "notehelper: it takes -file, and -now with -number")
		return exitUsage
	}
	x := exchange{prefix: filepath.Base(f.file) + settingsStaged, did: "took what a launch had written out of it", swap: swapSettings, stage: stageBeside}
	stay, err := x.sweep(f.file)
	for _, why := range stay {
		fmt.Fprintf(stderr, "crewlet: %s\n", why)
	}
	if err != nil {
		fmt.Fprintf(stderr, "crewlet: %s was not looked at: %v\n", f.file, err)
		return exitError
	}
	if f.number == "" {
		return exitDone
	}
	next, err := io.ReadAll(io.LimitReader(stdin, maxSettingsBytes+1))
	if err != nil || len(next) > maxSettingsBytes {
		return exitPutNot
	}
	file, code := openNumbered(f.file, f.number, os.O_RDONLY)
	if code != exitDone {
		return code
	}
	defer func() { _ = file.Close() }()
	read, readErr := settingsText(f.now)
	stands, standsErr := io.ReadAll(io.LimitReader(file, maxSettingsBytes+1))
	info, statErr := file.Stat()
	if readErr != nil || standsErr != nil || statErr != nil || !read.Exists {
		return exitPutNot
	}
	if !bytes.Equal(stands, read.Bytes) {
		return exitPutOther
	}
	done, err := x.put(f.file, stands, next, info.Mode().Perm())
	switch {
	case err != nil && !errors.Is(err, errLink):
		fmt.Fprintf(stderr, "crewlet: %v\n", err)
		return exitError
	case !done:
		return exitPutOther
	}
	return exitDone
}

// openNumbered is the plain file at path opened as flag says, where its number is number, following no link there and
// waiting for nobody: opening a named pipe would wait for its other end. Else it is none, and what to answer.
func openNumbered(path, number string, flag int) (*os.File, int) {
	file, err := os.OpenFile(path, flag|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // the run's own script names it
	if errors.Is(err, syscall.ELOOP) || errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.EISDIR) {
		return nil, exitPutOther
	}
	if err != nil {
		return nil, exitPutNot
	}
	info, err := file.Stat()
	if stat, ok := statOf(info); err == nil && ok && info.Mode().IsRegular() && strconv.FormatUint(stat.Ino, 10) == number {
		return file, exitDone
	}
	_ = file.Close()
	return nil, exitPutOther
}

// stillAt is whether path itself, no link there, is the open file still: by number and device both.
func stillAt(path string, file *os.File) bool {
	open, openErr := file.Stat()
	at, atErr := os.Lstat(path)
	return openErr == nil && atErr == nil && os.SameFile(open, at)
}

// modeOf is an open file's mode as `stat` prints it, in octal.
func modeOf(file *os.File) (string, error) {
	info, err := file.Stat()
	stat, ok := statOf(info)
	if err != nil || !ok {
		return "", errors.Join(err, errors.ErrUnsupported)
	}
	return strconv.FormatUint(uint64(stat.Mode)&0o7777, 8), nil
}

func statOf(info fs.FileInfo) (*syscall.Stat_t, bool) {
	if info == nil {
		return nil, false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return stat, ok
}
