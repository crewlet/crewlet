package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/crewlet/crewlet/internal/engine"
)

// retentionVerify is `crewlet retention verify --restore`.
//
// # Why it is LOCAL where every other verb talks to a node
//
// It restores a backup ARTEFACT and opens the copy. Nothing about that needs a
// running engine — the point is precisely to establish that the artefact
// alone is enough — and running it through a node would be asking the thing
// under test to test itself.
//
// It writes nothing to the live store and takes no lock on it.
func retentionVerify(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("retention verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	restore := fs.Bool("restore", false,
		"restore the newest artefact's store copies into a scratch directory and open them")
	scratch := fs.String("scratch", "",
		"where to restore the store copies, with room for the largest; defaults to -dir")
	dir := fs.String("dir", "",
		"the backup root to verify; defaults to the newest artefact under it")
	cadence := fs.Duration("cadence", defaultRestoreCadence,
		"how stale a verified restore may be before this exits non-zero")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !*restore {
		fmt.Fprintln(stderr, "usage: crewlet retention verify --restore "+
			"[-dir <backup root>] [-scratch <dir>] [-cadence 720h]")
		return errors.New("--restore is the only verification this verb does")
	}
	if strings.TrimSpace(*dir) == "" {
		return errors.New("name the backup root with -dir: this reads an " +
			"artefact from disk rather than asking a node, so there is no " +
			"configured path for it to fall back on")
	}
	// INTERRUPTIBLE, and its scratch copy is removed either way.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	where := *scratch
	if strings.TrimSpace(where) == "" {
		where = *dir
	}
	return verifyRestore(ctx, *dir, where, *cadence, time.Now().UTC(), stdout)
}

// defaultRestoreCadence is how often a restore has to be proved.
//
// MONTHLY, and it is derived rather than chosen: the trim's own age floor is
// seven days, so a restore path broken for longer than one replay window means
// the log can no longer bridge the gap between an artefact and the present.
// Monthly gives four of those windows of margin.
const defaultRestoreCadence = 30 * 24 * time.Hour

// verifyRestore verifies the newest artefact under root as a restore would
// ([engine.VerifyBackup]: every digest, and whether this build can restore it),
// restores its store copies one at a time into a scratch directory under
// scratchIn and opens them, and reports what it found.
func verifyRestore(ctx context.Context, root, scratchIn string, cadence time.Duration,
	now time.Time, stdout io.Writer) error {

	newest, finished, err := newestArtefact(root)
	if err != nil {
		return err
	}
	if newest == "" {
		return fmt.Errorf("no backup with a manifest was found under %s: a "+
			"directory without one is the debris of a run that did not finish "+
			"rather than a partial backup", root)
	}
	progress := func(line string) { fmt.Fprintln(stdout, line) }
	v, err := engine.VerifyBackup(ctx, newest, progress)
	if err != nil {
		return err
	}
	// BESIDE THE BACKUP, never the system's temporary directory, whose
	// volume is rarely sized for a store copy. A dot name, so it is never
	// read as an artefact.
	scratch, err := os.MkdirTemp(scratchIn, ".restore-verify-")
	if err != nil {
		return fmt.Errorf("make a scratch directory under %s to restore the store copies into "+
			"(-scratch names another): %w", scratchIn, err)
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	if err := v.OpenStores(ctx, scratch, progress); err != nil {
		return err
	}
	manifest := v.Manifest()

	w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintf(w, "\nARTEFACT\t%s\t\n", newest)
	fmt.Fprintf(w, "TAKEN\t%s\tby %s\n", stampOrDash(manifest.TakenAt), manifest.NodeID)
	fmt.Fprintf(w, "ENGINE\t%s\t\n", manifest.EngineVersion)
	for _, store := range manifest.Stores {
		fmt.Fprintf(w, "STORE %s\t%s\t%d migration(s)\n",
			store.Estate, humanBytes(store.Bytes), len(store.Migrations))
	}
	for stream, at := range manifest.Domains {
		fmt.Fprintf(w, "DOMAIN\t%s\tgeneration %d sequence %d\n",
			stream, at.Generation, at.Seq)
	}
	if err := w.Flush(); err != nil {
		return err
	}

	age := now.Sub(finished)
	fmt.Fprintf(stdout, "\nThe newest artefact is %s old.\n", age.Round(time.Minute))
	if age > cadence {
		// NON-ZERO PAST THE CADENCE, which is what turns a lapsed
		// restore test into a failing check somebody's cron notices
		// rather than a paragraph in a runbook nobody read.
		return fmt.Errorf("the newest verified restore is %s old and the cadence "+
			"is %s: a restore path broken for longer than one replay window "+
			"means the log can no longer bridge the gap",
			age.Round(time.Hour), cadence)
	}
	return nil
}

// restoreManifest is what this command reads of a manifest to find the newest
// artefact; [engine.VerifyBackup] reads the rest.
type restoreManifest struct {
	FinishedAt time.Time `json:"finished_at"`
}

// newestArtefact is the most recently finished backup under root.
//
// THE MANIFEST IS THE CLAIM: a directory without one is debris, so it is not a
// candidate however new it is.
func newestArtefact(root string) (string, time.Time, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("read the backup root %s: %w", root, err)
	}
	var newest string
	var finished time.Time
	candidates := []string{root}
	for _, entry := range entries {
		if entry.IsDir() {
			candidates = append(candidates, filepath.Join(root, entry.Name()))
		}
	}
	for _, dir := range candidates {
		manifest, err := readManifest(dir)
		if err != nil {
			continue
		}
		if newest == "" || manifest.FinishedAt.After(finished) {
			newest, finished = dir, manifest.FinishedAt
		}
	}
	return newest, finished, nil
}

// readManifest reads one artefact's manifest.
func readManifest(dir string) (restoreManifest, error) {
	body, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return restoreManifest{}, err
	}
	var manifest restoreManifest
	if err := json.Unmarshal(body, &manifest); err != nil {
		return restoreManifest{}, fmt.Errorf("the manifest in %s does not "+
			"decode: %w", dir, err)
	}
	return manifest, nil
}
