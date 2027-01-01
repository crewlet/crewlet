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
	"text/tabwriter"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/words"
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
	from := fs.String("from", "", "the backup: its directory, or the address -list prints of a copy in a bucket")
	list := fs.Bool("list", false,
		"print each finished backup in the bucket backup.offsite.s3 names; restore nothing")
	node := fs.String("node", "", "with -list, only this node's: what a credential of its own reaches")
	dryRun := fs.Bool("dry-run", false,
		"verify the backup and report what the restore would replace; write nothing")
	force := fs.Bool("force", false,
		"replace the store files and the backup's streams the node already holds")
	renameNode := fs.Bool("rename-node", false,
		"restore a backup taken on another node id under this node's own")
	serve := fs.Bool("serve", false,
		"run this server's broker for a restore onto its cluster, which `crewlet restore -from` on another server of it does, and end with that")
	if err := fs.Parse(args); err != nil {
		return err
	}
	const usageLine = "usage: crewlet restore [<config.yaml>] -from <backup dir | s3:// address> " +
		"[-dry-run] [-force] [-rename-node]\n" +
		"       crewlet restore [<config.yaml>] -serve\n" +
		"       crewlet restore [<config.yaml>] -list [-node <id>]"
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
	switch named := strings.TrimSpace(*from) != ""; {
	case *serve && (named || *list || *node != "" || *dryRun || *force || *renameNode):
		return errors.New("-serve goes with nothing else: the server with the backup says what is restored")
	case *serve:
	case *list && (named || *dryRun || *force || *renameNode):
		return errors.New("-list restores nothing, and goes with -node alone")
	case !*list && *node != "":
		return errors.New("-node narrows -list, and goes with nothing else")
	case !*list && !named:
		fmt.Fprintln(stderr, usageLine)
		return errors.New("name the backup with -from: its directory, or the address `crewlet restore -list` " +
			"prints of a copy in a bucket")
	}

	// TIER A FROM THE ENVIRONMENT ALONE, as `crewlet migrate` reads it: this
	// file says where the store is, so it cannot be resolved from the store.
	boot, err := config.LoadBootstrap(bootstrapPath, config.EnvOnly())
	if err != nil {
		return err
	}
	// INTERRUPTIBLE: an interrupted restore stops at its next read or write,
	// and its marker keeps the node from starting until one completes.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *list {
		return listCopies(ctx, boot, *node, stdout)
	}
	if err = refuseScratchStore(boot, "crewlet restore",
		"Restore onto a node whose store.scratch is false."); err != nil {
		return err
	}
	// The backup's key fingerprints are checked against the keyring itself.
	if err = boot.Secrets.OpenFromVault(ctx); err != nil {
		return err
	}
	progress := func(line string) { fmt.Fprintln(stdout, line) }
	if *serve {
		if err = engine.ServeRestore(ctx, boot, progress); err != nil {
			return err
		}
		return nil
	}
	report, err := engine.Restore(ctx, boot, engine.RestoreOptions{
		From: *from, DryRun: *dryRun, Force: *force, RenameNode: *renameNode, Progress: progress,
	})
	if err != nil {
		if report.Fetched != "" {
			fmt.Fprintf(stderr, "What was fetched stays at %s, for the next try to go on from. "+
				"Remove it if there is none.\n", report.Fetched)
		}
		return err
	}
	m := report.Manifest
	if *dryRun {
		wrote := "wrote nothing, opened no bucket and restored no stream."
		if report.Fetched != "" {
			wrote = "restored nothing. The copy it fetched stays at " + report.Fetched + ", for the restore to " +
				"go on from. Remove it if there is none."
		}
		fmt.Fprintf(stdout, "\nThe backup verifies and fits the node. A restore onto %s would "+
			"write the store files and %d streams from %s, taken %s. The dry run %s\n",
			bootstrapPath, len(m.Streams), *from, m.TakenAt.Format(time.RFC3339), wrote)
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
		if len(report.LeftOut) > 0 {
			fmt.Fprintf(stdout, "  leaving out of the company's servers, since the restore isn't onto them: %s\n", words.And(report.LeftOut))
		}
		return nil
	}
	if report.Already {
		fmt.Fprintf(stdout, "\n%s was restored onto %s before: nothing was restored now.\n", *from, bootstrapPath)
	} else {
		fmt.Fprintf(stdout, "\nRestored %s onto %s.\n", *from, bootstrapPath)
	}
	if boot.Stream.Cluster.Name != "" {
		next, start := afterOnCluster(report.Silent)
		fmt.Fprint(stdout, next)
		if !start {
			return nil // What is below is for a node that starts.
		}
	}
	fmt.Fprint(stdout, unreadUnchecked(report.Unlisted))
	fmt.Fprint(stdout, notToStart(report.LeftOut))
	if len(m.Streams) == 0 && !report.Already {
		// Said plainly: the stream half of such a backup is the cluster's.
		fmt.Fprintln(stdout, "The backup holds no streams: restore the stream estate at the "+
			"external NATS cluster from the same moment (`nats account restore`).")
	}
	if boot.Stream.URL != "" {
		fmt.Fprint(stdout, copiesElsewhere(report.Copies))
	}
	fmt.Fprintln(stdout, "Start the node, then run `crewlet iam invalidate-all` before anybody "+
		"is told the restore is finished: every session and token issued since the backup "+
		"was taken is valid again until then.")
	if report.EmailStopped {
		fmt.Fprintln(stdout, "The agents take and send no email until an administrator lifts the stop: "+
			"`crewlet email status` says why, and what to look at first.")
	}
	return nil
}

// afterOnCluster is what to do after a restore onto a cluster of which the servers silent didn't say that it is over there, and whether to
// start any engine now.
//
// OF TWO OR MORE NOBODY KNOWS whether they went down or were only cut off, and without them a stream may have no leader: no engine comes up
// then, and each of them waits for the others. NOTHING WAS WRITTEN SINCE, as no engine has run, so the restore done again gives up nothing.
func afterOnCluster(silent []string) (next string, start bool) {
	switch len(silent) {
	case 0:
		return "That is done here. Start each server's engine once it has said so there.\n", true
	case 1:
		return "That is done here. Start each server's engine once it has said so there.\n" + words.And(silent) + " didn't say that the restore is over " +
			"there. Start the engines of the others: `crewlet restore -serve` ends by itself once it reaches them. Run it there again where it " +
			"was stopped.\n", true
	}
	return "That is done here. " + words.And(silent) + " didn't say that the restore is over there. Start no engine on any server before each of " +
		"them has said that it is done there. If one doesn't, restore again: run `crewlet restore -serve` on each of the others where it ended, " +
		"and the same command with -force here. Every server starts empty for that, the backup is untouched, and nothing was written since.\n", false
}

// notToStart is what to know of the servers that the restored company no longer has, empty for none: they still hold the company as it was,
// and what is a majority of them runs it, beside the restored one and as the same agents.
func notToStart(gone []string) string {
	if len(gone) == 0 {
		return ""
	}
	return "Left out of the company's servers, since the restore wasn't onto them: " + words.And(gone) + ". Don't start any of these on what it " +
		"holds now: enough of them together would run the company as it was, beside this one. Empty its directories before you use it again.\n"
}

// unreadUnchecked is what a restore couldn't tell of streams, whose messages the backup doesn't list, empty for none.
func unreadUnchecked(streams []string) string {
	if len(streams) == 0 {
		return ""
	}
	return fmt.Sprintf("Not checked: whether every message that nobody had read yet is there in %s. The backup, taken of a NATS server before "+
		"2.15, doesn't list its messages.\n", words.And(streams))
}

// copiesElsewhere is what a restore onto a broker that somebody else runs doesn't know of streams that it made in so many copies each, empty
// where nothing is kept twice there.
func copiesElsewhere(copies int) string {
	if copies < 2 {
		return ""
	}
	return "Whether every copy of the streams is whole isn't known: the restore knows what each stream's leader holds. Before a server of " +
		"the NATS cluster stops, compare what each counts itself, with its system account: `nats server request jetstream --all`.\n"
}

// listCopies prints the backups in the bucket boot names, each with the address -from
// takes.
func listCopies(ctx context.Context, boot *config.Bootstrap, node string, stdout io.Writer) error {
	copies, err := engine.BackupCopies(ctx, boot, node)
	if err != nil {
		return err
	}
	if len(copies) == 0 {
		fmt.Fprintln(stdout, "The bucket holds no finished backup there.")
		return nil
	}
	w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "TAKEN\tNODE\tSIZE\tADDRESS")
	for _, c := range copies {
		taken := "—"
		if !c.Taken.IsZero() {
			taken = c.Taken.Format(time.RFC3339)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", taken, c.Node, humanBytes(c.Bytes), c.Address)
	}
	return w.Flush()
}
