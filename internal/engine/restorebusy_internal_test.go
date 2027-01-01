package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// copiedApart is the backup at dir with from's copies of the streams that take names, both of one node: what one
// backup holds where that much was written between its copies.
func copiedApart(t *testing.T, dir, from string, take func(stream string) bool) string {
	t.Helper()
	later, err := backup.ReadManifest(from)
	if err != nil {
		t.Fatal(err)
	}
	out := copyBackup(t, dir)
	editManifest(t, out, func(m map[string]any) {
		streams := m["streams"].([]any)
		for i, s := range streams {
			name := s.(map[string]any)["name"].(string)
			at := slices.IndexFunc(later.Streams, func(a backup.StreamArtifact) bool { return a.Name == name })
			if !take(name) || at < 0 {
				continue
			}
			editManifest(t, from, func(other map[string]any) { streams[i] = other["streams"].([]any)[at] })
			body, err := os.ReadFile(filepath.Join(from, later.Streams[at].File))
			if err == nil {
				err = os.WriteFile(filepath.Join(out, later.Streams[at].File), body, 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	})
	return out
}

// A RESTORE ASKS WHAT WAS OPEN AS THE BACKUP BEGAN, AND NOTHING ELSE. The register is copied after the logs, so on a
// fleet that writes, its copy names records that the copied logs don't hold: this node would be told that its
// database had been replaced, and by a peer's row that the log had lost records, which stops its writes. A register
// from before a trim asks nothing either. ON AN EXTERNAL BROKER, where the peers' rows stay ([restoredNodes]).
//
// Mutations: put back no row, or this node's alone.
func TestARestoreOfABusyFleetsBackupAsksOnlyWhatWasOpen(t *testing.T) {
	t.Parallel()
	domain, stream := iamdomain.Domain{}.Name(), iamdomain.Domain{}.Stream().Name
	for name, tc := range map[string]struct{ trimmed, open bool }{
		"written to between the copies":                 {},
		"trimmed between them":                          {trimmed: true},
		"written to, with a question open since before": {open: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, e := t.Context(), mixedNode(t)
			s := e.core.Load().log
			writes := func(n int) {
				t.Helper()
				for i := range n {
					w, err := e.IAMWriter().InvalidateAll(ctx, statelog.NewOpID(time.Now(), fmt.Sprintf("busy-%d", i)), "busy")
					if err == nil {
						err = e.WaitReached(ctx, w.Result.Position)
					}
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			// publishes writes this node's row, and peers' that stand where it does.
			publishes := func(peers ...string) {
				t.Helper()
				s.publishPositions(ctx)
				row, _, err := e.backends.Fleet.PositionsOf(ctx, s.nodeID)
				for _, peer := range peers {
					row.NodeID = peer
					if err == nil {
						err = e.backends.Fleet.PutPositions(ctx, row)
					}
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			writes(2)
			if tc.open {
				publishes()
				s.publishing.Lock()
				was := s.stood[domain]
				was.Seq, was.StoredAt = 1_000_000, was.StoredAt.Add(time.Hour)
				s.stood[domain] = was
				s.publishing.Unlock()
			}
			publishes("node-peer")
			first, m := backUp(t, e)
			writes(3)
			publishes("node-peer", "node-new")
			if tc.trimmed {
				if err := s.Domain(domain).log.Purge(ctx, m.Domains[stream].Seq+1); err != nil {
					t.Fatal(err)
				}
			}
			second, _ := backUp(t, e)
			dir := copiedApart(t, first, second, func(name string) bool {
				if tc.trimmed {
					return name == stream
				}
				return strings.HasPrefix(name, "KV_")
			})
			boot := *e.boot
			e.Stop(context.Background())

			target := externalTarget(t, boot)
			if _, err := Restore(ctx, target, RestoreOptions{From: dir}); err != nil {
				t.Fatal(err)
			}
			r, err := New(ctx, Options{Bootstrap: target, Company: directoryConfig(t)})
			if err != nil {
				t.Fatal(err)
			}
			defer r.Stop(context.Background())
			r.core.Load().log.publishPositions(ctx)
			view, err := r.ReanchorStatus(ctx, stream)
			asks, want := strings.Contains(view.Discarding, "up to record 1000000"), statelog.ReanchorCase("")
			if tc.open {
				want = statelog.ReanchorLost
			}
			if err != nil || view.Case != want || asks != tc.open || !tc.open && view.Discarding != "" {
				t.Errorf("the status says case %q and asks %q (%v), want what was open before the backup alone: %v",
					view.Case, view.Discarding, err, tc.open)
			}
			if gives := strings.Contains(view.GivesBack, "removal"); gives != tc.open || view.LeavesOut != "" {
				t.Errorf("the status says %q and %q, want what a loss gives back where it asks alone: %v",
					view.GivesBack, view.LeavesOut, tc.open)
			}
			w, err := r.IAMWriter().InvalidateAll(ctx, statelog.NewOpID(time.Now(), "after"), "after")
			if tc.open != errors.Is(err, statelog.ErrReadBefore) || !tc.open && err != nil {
				t.Fatalf("a write after the restore is answered %v, want it refused as long as a question is open: %v", err, tc.open)
			}
			if !tc.open {
				if err = r.WaitReached(ctx, w.Result.Position); err != nil {
					t.Fatal(err)
				}
			}
			rows, _, err := r.backends.Fleet.ReadablePositions(ctx)
			has := func(node string) bool {
				return slices.ContainsFunc(rows, func(row coord.NodePositions) bool { return row.NodeID == node })
			}
			if err != nil || !has("node-peer") || has("node-new") {
				t.Errorf("the register holds %+v (%v), want node-peer's row and none of a node from after the backup began",
					rows, err)
			}
		})
	}
}
