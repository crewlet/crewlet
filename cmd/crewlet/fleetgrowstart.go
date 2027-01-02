package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/incarnation"
	"github.com/crewlet/crewlet/internal/nodestart"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// grows does this server's part in the growth that it is in the middle of ([engine.FleetGrowthPart]), where it is in one, and reports whether
// it is to be started anew with the settings that it has for it: its parent process is told so then, and this start is over.
func (s *engineStart) grows(ctx context.Context, read tierA, nodeID string, seed tierBSeed, stored storedReader, kept *nodestart.Kept,
	listeners *nodeListeners, log *slog.Logger) (bool, error) {

	moved, err := engine.FleetGrowthPart{
		Node:     nodeID,
		Settings: s.flags.settingsFile(read.file, engineparent.Installed(), true),
		Boot:     read.boot,
		Backup: func(ctx context.Context, dir string) error {
			return lastBackup(ctx, read.boot, nodeID, seed, stored, kept, dir, log)
		},
		At: func(doing string) {
			log.InfoContext(ctx, "fleet_growth_at", "node", nodeID, "says", doing)
			listeners.moves(doing)
		},
		Says: func(line string) { log.InfoContext(ctx, "fleet_growth_says", "node", nodeID, "says", line) },
	}.Carry(ctx)
	listeners.moves("")
	if err != nil || !moved {
		return false, err
	}
	return true, s.tell(func() error { return s.parent.Again(s.flags.startedAgain(true)...) })
}

// lastBackup takes the last backup of the company that node alone keeps, by boot, into dir ([engine.OpenForLastBackup]).
func lastBackup(ctx context.Context, boot *config.Bootstrap, node string, seed tierBSeed, stored storedReader, kept *nodestart.Kept,
	dir string, log *slog.Logger) error {

	recorder, err := metrics.New()
	if err != nil {
		return err
	}
	e, _, err := bootEngine(ctx, boot, seed, stored, func(ctx context.Context, opts engine.Options) (*engine.Engine, error) {
		opts.Metrics, opts.Kept, opts.Process = recorder, kept, incarnation.New(node)
		return engine.OpenForLastBackup(ctx, opts)
	}, log)
	if err != nil {
		return fmt.Errorf("open the company's data: %w", err)
	}
	defer e.Stop(context.WithoutCancel(ctx))
	_, err = e.Backups().Take(ctx, dir)
	return err
}
