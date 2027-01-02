package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/nativelib"
	"github.com/crewlet/crewlet/internal/speech"
)

// runSpeech serves `crewlet speech prepare`: dictation's files downloaded and
// verified into a directory, for the container image to bring and for a host
// with no route to where they are published.
func runSpeech(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] != "prepare" {
		fmt.Fprintln(stderr, "usage: crewlet speech prepare -dir DIR [-languages CODE,...]")
		return errors.New("speech: expected `prepare`")
	}
	fs := flag.NewFlagSet("speech prepare", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", "", "directory to write the files into (required); name it in "+
		"dictation.recognizer_dir, or bake it beside the binary under "+speech.BesideBinary)
	languages := fs.String("languages", "en-US", "the languages to fetch, separated by commas, or `all` (about 1.4 GB); "+
		"a language brings those it shares a file with: "+strings.Join(speech.Pinned.Codes(), ", "))
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if *dir == "" || fs.NArg() != 0 {
		fs.Usage()
		return errors.New("speech prepare: -dir is required and takes no arguments")
	}
	codes := strings.FieldsFunc(*languages, func(r rune) bool { return r == ',' || r == ' ' })
	if len(codes) == 0 {
		return errors.New("speech prepare: -languages names no language")
	}
	if len(codes) == 1 && codes[0] == "all" {
		codes = speech.Pinned.Codes()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	began := time.Now()
	fmt.Fprintf(stderr, "preparing dictation in %s\n", *dir)
	last := -1
	var read int64
	err := speech.Prepare(ctx, *dir, codes, func(done, total int64) {
		read = done
		if pct := int(done * 100 / max(total, 1)); pct/10 != last/10 {
			last = pct
			fmt.Fprintf(stderr, "  %d%% of %d MB\n", pct, total/1e6)
		}
	})
	if err != nil {
		return fmt.Errorf("speech prepare: %w", err)
	}
	fmt.Fprintf(stdout, "prepared dictation in %s (%d MB read in %s)\n",
		*dir, read/1e6, time.Since(began).Round(time.Second))
	return nil
}

// speechDataDir is where a node keeps the files it fetched: beside its
// database, on the data volume; a node with no database file keeps them in
// the native-library cache.
func speechDataDir(storePath string) string {
	if storePath == "" || strings.HasPrefix(storePath, ":memory:") {
		return filepath.Join(nativelib.CacheRoot(), "crewlet-speech")
	}
	return filepath.Dir(storePath)
}

// dictationFiles are the recognizer's files this node hands out, or nil where
// `dictation.enabled` is false.
func dictationFiles(boot *config.Bootstrap) *speech.Files {
	if !boot.Dictation.On() {
		return nil
	}
	return speech.New(speech.Config{
		Dir:     boot.Dictation.RecognizerDirFor(boot.Store),
		DataDir: speechDataDir(boot.Store.Path),
	})
}
