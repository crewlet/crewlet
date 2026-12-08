package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
)

// runRestore is `crewlet restore`: a backup put back onto this node while its
// engine is stopped. It talks to FILES, unlike `crewlet backup`: the store and
// the embedded broker are reachable from outside the engine only when it is not
// running, which is when a restore may run at all ([engine.Restore]).
func runRestore(args []string, stdout, stderr io.Writer) error {
	bootstrapPath, args := splitSubject(args)

	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", defaultBootstrapPath,
		"Tier A config: the node to restore onto")
	from := fs.String("from", "", "the backup directory `crewlet backup` wrote; required")
	dryRun := fs.Bool("dry-run", false,
		"verify the backup and report what the restore would replace; write nothing")
	force := fs.Bool("force", false,
		"replace the store files and the backup's streams the node already holds")
	renameNode := fs.Bool("rename-node", false,
		"restore a backup taken on another node id under this node's own")
	if err := fs.Parse(args); err != nil {
		return err
	}
	const usageLine = "usage: crewlet restore [<config.yaml>] -from <backup dir> [-dry-run] [-force] [-rename-node]"
	bootstrapPath, given := onePositional(fs, bootstrapPath)
	if given > 1 {
		fmt.Fprintln(stderr, usageLine)
		return errors.New("name at most one config document")
	}
	if bootstrapPath != "" && isFlagSet(fs, "config") {
		return errors.New("the config document is named twice, as a positional argument " +
			"and as -config; they would have to agree and nothing checks that they do")
	}
	if bootstrapPath == "" {
		bootstrapPath = *configPath
	}
	if strings.TrimSpace(*from) == "" {
		fmt.Fprintln(stderr, usageLine)
		return errors.New("name the backup directory with -from")
	}

	// TIER A FROM THE ENVIRONMENT ALONE, as `crewlet migrate` reads it: this
	// file says where the store is, so it cannot be resolved from the store.
	boot, err := config.LoadBootstrap(bootstrapPath, config.EnvOnly())
	if err != nil {
		return err
	}
	if err = refuseScratchStore(boot, "crewlet restore",
		"Restore onto a node whose store.scratch is false."); err != nil {
		return err
	}

	// INTERRUPTIBLE: an interrupted restore stops at its next read or write,
	// and its marker keeps the node from starting until one completes.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// The backup's key fingerprints are checked against the keyring itself.
	if err = boot.Secrets.OpenFromVault(ctx); err != nil {
		return err
	}
	progress := func(line string) { fmt.Fprintln(stdout, line) }
	report, err := engine.Restore(ctx, boot, engine.RestoreOptions{
		From: *from, DryRun: *dryRun, Force: *force, RenameNode: *renameNode, Progress: progress,
	})
	if err != nil {
		return err
	}
	m := report.Manifest
	if *dryRun {
		fmt.Fprintf(stdout, "\nThe backup verifies and fits the node. A restore onto %s would "+
			"write the store files and %d streams from %s, taken %s. The dry run wrote nothing, "+
			"opened no bucket and restored no stream.\n", bootstrapPath, len(m.Streams), *from,
			m.TakenAt.Format("2006-01-02T15:04:05Z07:00"))
		for _, h := range report.Held {
			fmt.Fprintf(stdout, "  replacing %s\n", h)
		}
		for _, l := range report.Leftover {
			if l.Replaced {
				fmt.Fprintf(stdout, "  the backup does not name the stream %s; -force deletes it\n", l.Name)
			} else {
				fmt.Fprintf(stdout, "  the stream %s is not this engine's; left untouched\n", l.Name)
			}
		}
		return nil
	}
	fmt.Fprintf(stdout, "\nRestored %s onto %s.\n", *from, bootstrapPath)
	if len(m.Streams) == 0 {
		// Said plainly: the stream half of such a backup is the cluster's.
		fmt.Fprintln(stdout, "The backup holds no streams: restore the stream estate at the "+
			"external NATS cluster from the same moment (`nats account restore`).")
	}
	fmt.Fprintln(stdout, "Start the node, then run `crewlet iam invalidate-all` before anybody "+
		"is told the restore is finished: every session and token issued since the backup "+
		"was taken is valid again until then.")
	return nil
}
