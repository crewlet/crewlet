package statelog_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// liveStreamCreatedAt is the instant the probe stream was created, as both
// this node's live registration and its checkpoint row report it. A case that
// needs them to DISAGREE moves the file's copy, which is what a donor
// restarted onto a rebuilt stream holds.
var liveStreamCreatedAt = time.Unix(1_700_000_000, 0).UTC()

// snapHarness is a node with a replicated estate, a domain and somewhere to
// write snapshots.
type snapHarness struct {
	t      *testing.T
	db     *store.DB
	estate store.ReplicatedHandle
	dir    string
	health statelog.Health
	nodes  int
	snap   *statelog.Snapshotter

	// clock is what the snapshotter reads as "now", pinned so a take's own
	// instant — which is part of its file name — is a value a case can
	// compute. A case taking two snapshots moves it, exactly as the wall
	// clock would.
	clock time.Time

	// created is the stream instance the FILE says its checkpoint was
	// applying, which is a different value from the one the registration
	// below reports live — they agree by default and a case that pulls
	// them apart is a donor that was restarted onto a rebuilt stream.
	created time.Time

	// copied is what happens to the health once a take has copied the rows, nil for nothing.
	copied func(*statelog.Health)

	// left is whether a log went on without the newest snapshot, nil for never.
	left func(statelog.Manifest) bool

	// asked is whether a peer needs more than the newest snapshot, nil for nobody.
	asked func(newest statelog.Manifest) bool
}

func newSnapHarness(t *testing.T) *snapHarness {
	t.Helper()
	return newSnapHarnessWith(t, store.Options{})
}

// newSnapHarnessWith is newSnapHarness over a store opened with opts — a case
// holding the estate's copies at their VACUUM INTO passes its hold's wrapper.
func newSnapHarnessWith(t *testing.T, opts store.Options) *snapHarness {
	t.Helper()
	dir := t.TempDir()
	db, estate := storetest.OpenEstate(t, filepath.Join(dir, "node.db"), opts, 1)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close the store: %v", err)
		}
	})
	if err := estate.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), probeDDL)
		return err
	}); err != nil {
		t.Fatalf("create the probe domain's tables: %v", err)
	}

	h := &snapHarness{
		t:       t,
		db:      db,
		estate:  estate,
		dir:     filepath.Join(dir, "snapshots"),
		nodes:   3,
		created: liveStreamCreatedAt,
		clock:   liveStreamCreatedAt.Add(24 * time.Hour),
	}
	// THE FILE HOLDS THE POSITION. The manifest is stamped from the
	// checkpoint the copy keeps, so the harness seeds one; the health below
	// is what the GATE reads, and the two are deliberately separate values.
	h.cursor(4_200)
	lag := uint64(0)
	first := uint64(1)
	floor := uint64(1)
	h.health = statelog.Health{
		Position:  statelog.Position{Stream: probeStream, Generation: 1, Seq: 4_200},
		Drained:   true,
		Floor:     statelog.Floor{State: statelog.FloorOK, ReadAt: time.Now()},
		Lag:       &lag,
		FirstSeq:  &first,
		TrimFloor: &floor,
	}
	h.rebuild(24 * time.Hour)
	return h
}

// cursor commits the probe domain's checkpoint in the replicated estate, which
// is what a real applier does with every batch.
func (h *snapHarness) cursor(seq uint64) {
	h.t.Helper()
	if err := h.estate.Tx(h.t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(h.t.Context(), `
			INSERT INTO statelog_cursor
				(stream, generation, seq, stream_created_at, updated_at, applied_fields)
			VALUES (?, 1, ?, ?, 0, '[]')
			ON CONFLICT (stream) DO UPDATE SET
				seq = excluded.seq, stream_created_at = excluded.stream_created_at`,
			probeStream, int64(seq), store.EncodeTime(h.created))
		return err
	}); err != nil {
		h.t.Fatalf("commit the checkpoint at %d: %v", seq, err)
	}
}

func (h *snapHarness) rebuild(interval time.Duration) {
	h.t.Helper()
	h.rebuildWith(interval, probeDomain{})
}

// rebuildWith is rebuild over a stated domain set, for the cases about an
// artefact that predates one of them.
func (h *snapHarness) rebuildWith(interval time.Duration, domains ...statelog.Domain) {
	h.t.Helper()
	registered := make([]statelog.Registered, 0, len(domains))
	for _, d := range domains {
		registered = append(registered, statelog.Registered{
			Domain: d, Spec: specOf(d),
			Health: func() statelog.Health {
				if part, _ := filepath.Glob(filepath.Join(h.dir, "*.part.db")); len(part) > 0 {
					h.t.Error("the log is asked once more beside a finished copy, which it holds up where it is silent")
				}
				return h.health
			},
			Known: func() statelog.Health {
				if h.copied != nil {
					h.copied(&h.health)
				}
				return h.health
			},
		})
	}
	s, err := statelog.NewSnapshotter(statelog.SnapshotDeps{
		Domains:       registered,
		File:          h.estate,
		Dir:           h.dir,
		NodeID:        "node-a",
		EngineVersion: "v0.0.0-test",
		Recipients:    func(context.Context) (int, error) { return h.nodes - 1, nil },
		Interval:      interval,
		Asked:         func(newest statelog.Manifest) bool { return h.asked != nil && h.asked(newest) },
		Left: func(_ context.Context, newest statelog.Manifest) []string {
			if h.left != nil && h.left(newest) {
				return []string{"probe"}
			}
			return nil
		},
		Now: func() time.Time { return h.clock },
	})
	if err != nil {
		h.t.Fatalf("NewSnapshotter: %v", err)
	}
	h.snap = s
}

// A SNAPSHOT NAMES A POSITION PER DOMAIN, and the manifest is written LAST.
//
// One artefact serves every registered domain because it is a copy of one
// file — which is exactly why the manifest names each of them, and why a
// recipient refuses one that does not name every domain its own build
// registers. And the manifest's PRESENCE is the claim: a copy with no manifest
// beside it is the debris of a run that did not finish.
func TestASnapshotNamesEveryDomainAndItsManifestIsTheClaim(t *testing.T) {
	t.Parallel()
	h := newSnapHarness(t)

	m, err := h.snap.Take(t.Context())
	if err != nil {
		t.Fatalf("Take: %v", err)
	}
	if len(m.Domains) != 1 {
		t.Fatalf("the manifest names %d domain(s), want 1", len(m.Domains))
	}
	got, ok := m.Domains["probe"]
	if !ok {
		t.Fatal("the manifest does not name the domain this build registers")
	}
	if got.Seq != 4_200 || got.Generation != 1 {
		t.Errorf("the manifest names position %d/%d, want 1/4200", got.Generation, got.Seq)
	}
	if len(got.RecordFields) != 0 {
		t.Errorf("the manifest names the fields %q, want none: its rows were applied "+
			"from records in the base format", got.RecordFields)
	}
	if got.Replay != statelog.ReplayStrict {
		t.Errorf("the manifest names replay %q — a recipient whose build "+
			"declares another refuses, because adopting a compacted position "+
			"into a strict loop is a permanent stall", got.Replay)
	}
	if got.StreamCreatedAt.IsZero() {
		t.Error("the manifest carries no stream creation instant — that is what " +
			"DETECTS a recreated stream, and the generation is only the response")
	}
	if m.SHA256 == "" || m.Bytes == 0 {
		t.Errorf("the manifest carries no checksum or size: %+v", m)
	}

	// THE PAIR IS ON DISK, at the name the manifest itself carries, and
	// the manifest reads back.
	if m.Artifact == "" {
		t.Fatal("the manifest does not name its own file, so nothing can find it")
	}
	if !strings.HasPrefix(m.Artifact, "snapshot-4200-") {
		t.Errorf("the artefact is called %q — the position belongs in the name "+
			"an operator reads, and the take's own instant is what makes it "+
			"unique", m.Artifact)
	}
	base := filepath.Join(h.dir, strings.TrimSuffix(m.Artifact, ".db"))
	if _, err := os.Stat(base + ".db"); err != nil {
		t.Fatalf("the copy is not at %s: %v", base+".db", err)
	}
	back, err := statelog.ReadManifest(base + ".json")
	if err != nil {
		t.Fatalf("read the manifest back: %v", err)
	}
	if back.SHA256 != m.SHA256 {
		t.Error("the manifest on disk differs from the one returned")
	}
	// AND NO PART FILE SURVIVES: the rename is what makes the presence a
	// claim, so a leftover part would be a claim nobody made.
	if _, err := os.Stat(base + ".json.part"); err == nil {
		t.Error("a part file survives beside the manifest")
	}
}

// THE DONOR SCRUBS, ON A LIST DERIVED FROM THE DOMAIN'S DECLARATION — AND ITS
// OPERATION LEDGER IS NOT ON IT.
//
// An offered artefact carries no authority a peer does not already hold only
// once every table still in it is fleet-visible — so a table this node owns
// must be empty before the artefact exists, not after it arrives. And the list
// comes from what the domain says about its own tables: a hardcoded one would
// silently omit whatever a deployment actually has.
//
// The ledger is fleet-visible in exactly that sense: its rows are what every
// node's applier writes from the same records. Scrubbed, the adopter could not
// tell a first attempt from a retry of anything the donor applied.
func TestADonorScrubsItsOwnTablesBeforeItOffersAnything(t *testing.T) {
	t.Parallel()
	h := newSnapHarness(t)
	// A row in the replicated table, a row in the ledger, both of which
	// travel, and one in a table the domain classes Local.
	if err := h.estate.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `
			INSERT INTO probe_rows (position, kind, stored_at) VALUES (1, 'edit', 0);
			INSERT INTO probe_ops (op_id, subject, position, applied_at)
				VALUES ('op-1', 's', 1, 0);
			INSERT INTO probe_deferred_scope (position, path) VALUES (1, 'object.a');`)
		return err
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	m, err := h.snap.Take(t.Context())
	if err != nil {
		t.Fatalf("Take: %v", err)
	}
	if len(m.Scrubbed) == 0 {
		t.Fatal("the manifest claims nothing was scrubbed")
	}
	for _, want := range []string{"probe_log_deferred", "probe_deferred_scope"} {
		if !slicesContains(m.Scrubbed, want) {
			t.Errorf("the manifest does not list %s as scrubbed: %v", want, m.Scrubbed)
		}
	}
	if slicesContains(m.Scrubbed, "probe_ops") {
		t.Errorf("the manifest lists the operation ledger as scrubbed: %v — an "+
			"adopter answers every operation minted before the join `unknown`",
			m.Scrubbed)
	}
	// THE CLAIM IS TRUE, checked the way a recipient checks it.
	copyPath := filepath.Join(h.dir, m.Artifact)
	empty, err := store.EmptyTables(t.Context(), copyPath, m.Scrubbed)
	if err != nil {
		t.Fatalf("verify the scrub: %v", err)
	}
	if len(empty) != len(m.Scrubbed) {
		t.Fatalf("the artefact claims %v scrubbed and %v are actually empty — a "+
			"claim nobody checks is a claim", m.Scrubbed, empty)
	}
	// AND WHAT TRAVELS IS STILL THERE — the ledger with the rows.
	remaining, err := store.EmptyTables(t.Context(), copyPath, []string{"probe_rows", "probe_ops"})
	if err != nil {
		t.Fatalf("check the tables that travel: %v", err)
	}
	if len(remaining) != 0 {
		t.Fatalf("%v arrived empty — the artefact would carry a checkpoint and "+
			"none of the rows it covers, or a ledger that answers for nothing",
			remaining)
	}
}

// ROWS THAT ARE REPLACED WHILE A TAKE COPIES THEM leave the last snapshot in place and no other: what the copy holds can be
// the donor's already, or what a question that opened meanwhile is about.
//
// Mutations: ask before the copy alone; or ask the log again; or only whether the question is open, which each of the
// other findings can be named in place of.
func TestASnapshotOfRowsReplacedMeanwhileIsThrownAway(t *testing.T) {
	t.Parallel()
	for want, happens := range map[statelog.SkipReason]func(*statelog.Health){
		statelog.SkipUnjudged:   func(h *statelog.Health) { h.Unjudged = true },
		statelog.SkipReadBefore: func(h *statelog.Health) { h.ReadBefore = true },
		statelog.SkipAheadOfLog: func(h *statelog.Health) {
			end := h.Position.Seq - 1
			h.LastSeq = &end
		},
		statelog.SkipLogDiverged:      func(h *statelog.Health) { h.LogDiverged = true },
		statelog.SkipGenerationPassed: func(h *statelog.Health) { h.GenerationPassed = true },
		statelog.SkipRecreated:        func(h *statelog.Health) { h.StreamRecreated = true },
	} {
		t.Run(string(want), func(t *testing.T) {
			t.Parallel()
			h := newSnapHarness(t)
			first, err := h.snap.Take(t.Context())
			if err != nil {
				t.Fatalf("the first take: %v", err)
			}
			h.clock, h.copied = h.clock.Add(48*time.Hour), happens
			_, err = h.snap.Take(t.Context())
			if why, _ := statelog.Skipped(err); why != want {
				t.Errorf("a take whose rows were replaced meanwhile ends in %v, want it skipped as %q", err, want)
			}
			names := []string{}
			left, err := os.ReadDir(h.dir)
			for _, file := range left {
				names = append(names, file.Name())
			}
			if err != nil || len(names) != 2 || !slices.Contains(names, first.Artifact) {
				t.Errorf("it leaves %q (%v), want the first snapshot and its manifest alone", names, err)
			}
		})
	}
}

// EVERY PRECONDITION PUBLISHES ITS OWN REASON.
//
// A fleet that has silently stopped snapshotting is invisible until a node
// needs one, and three of these are routine rather than exotic: a rolling
// upgrade produces `deferred`, a full volume produces `insufficient_space`,
// and a two-node fleet after one eviction produces `sole_node`.
func TestEverySnapshotPreconditionSaysWhyItSkipped(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		arrange func(*snapHarness)
		want    statelog.SkipReason
	}{
		"nobody to donate to": {
			arrange: func(h *snapHarness) { h.nodes = 1 },
			want:    statelog.SkipSoleNode,
		},
		"holding a record it cannot decode": {
			arrange: func(h *snapHarness) {
				h.health.Deferred = 2
				h.health.DeferredFrom = 7
			},
			want: statelog.SkipDeferred,
		},
		"never drained the log": {
			arrange: func(h *snapHarness) { h.health.Drained = false },
			want:    statelog.SkipUnhydrated,
		},
		// THE ONE THE OTHER TERMS CANNOT SEE. Lag is clamped at zero, so
		// a checkpoint PAST the log's end reports zero records behind and
		// caught up, and every other precondition here passes a node
		// whose rows are keyed to a sequence space the stream no longer
		// has — which is exactly what a deleted-and-recreated stream
		// leaves behind, and exactly the artefact a joiner must never be
		// handed.
		"its checkpoint is past the log's end": {
			arrange: func(h *snapHarness) {
				end := uint64(100)
				h.health.LastSeq = &end
			},
			want: statelog.SkipAheadOfLog,
		},
		// AND THE ONE THAT ONE STOPS SEEING: a restored log written back
		// past the checkpoint ends where a caught-up node's does, and
		// holds another history from there.
		"the log diverged from its rows": {
			arrange: func(h *snapHarness) { h.health.LogDiverged = true },
			want:    statelog.SkipLogDiverged,
		},
		"it had read more than its rows and the log hold": {
			arrange: func(h *snapHarness) { h.health.ReadBefore = true },
			want:    statelog.SkipReadBefore,
		},
		"nothing has judged the rows a snapshot brought": {
			arrange: func(h *snapHarness) { h.health.Unjudged = true },
			want:    statelog.SkipUnjudged,
		},
		// DRAINED AND LEVEL, as a caught-up node is for a stall grace after its
		// peer's reanchor: a copy would take the room that peer's snapshot needs.
		"a peer re-anchored the log past its rows": {
			arrange: func(h *snapHarness) { h.health.GenerationPassed = true },
			want:    statelog.SkipGenerationPassed,
		},
		"the log was built again under its rows": {
			arrange: func(h *snapHarness) { h.health.StreamRecreated = true },
			want:    statelog.SkipRecreated,
		},
		"too far behind to be worth transferring": {
			arrange: func(h *snapHarness) {
				lag := uint64(statelog.SnapshotLagSlack + 1)
				h.health.Lag = &lag
			},
			want: statelog.SkipLagging,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newSnapHarness(t)
			tc.arrange(h)
			_, err := h.snap.Take(t.Context())
			reason, ok := statelog.Skipped(err)
			if !ok {
				t.Fatalf("Take = %v, want a skip", err)
			}
			if reason != tc.want {
				t.Fatalf("reason = %q, want %q", reason, tc.want)
			}
			var skip *statelog.ErrSkipped
			if errors.As(err, &skip) && skip.Detail == "" {
				t.Error("the skip says nothing an operator could act on")
			}
			if _, err := os.Stat(h.dir); err == nil {
				entries, _ := os.ReadDir(h.dir)
				if len(entries) != 0 {
					t.Errorf("a skipped tick left %d file(s) behind", len(entries))
				}
			}
		})
	}

	// Mutation: go by its age and its generations alone.
	t.Run("one was taken recently and its log went on without it", func(t *testing.T) {
		t.Parallel()
		h := newSnapHarness(t)
		first, err := h.snap.Take(t.Context())
		if err != nil {
			t.Fatalf("the first take: %v", err)
		}
		h.clock = h.clock.Add(time.Minute)
		h.left = func(newest statelog.Manifest) bool { return newest.Artifact == first.Artifact }
		if second, err := h.snap.Take(t.Context()); err != nil || second.Artifact == first.Artifact {
			t.Errorf("a snapshot no joiner can use anymore isn't replaced: %q (%v)", second.Artifact, err)
		}
		if _, err = h.snap.Take(t.Context()); err == nil {
			t.Error("the one that replaced it is replaced as well")
		}
	})

	// AND THE INTERVAL, which needs a snapshot to already exist.
	t.Run("one was taken recently", func(t *testing.T) {
		t.Parallel()
		h := newSnapHarness(t)
		if _, err := h.snap.Take(t.Context()); err != nil {
			t.Fatalf("the first take: %v", err)
		}
		_, err := h.snap.Take(t.Context())
		reason, ok := statelog.Skipped(err)
		if !ok || reason != statelog.SkipRecent {
			t.Fatalf("a second take inside the interval = %v, want a recent skip", err)
		}
	})

	// BUT RECENT MEANS ADOPTABLE: once a reanchor has moved a domain to a new
	// generation, the artefact from before it is one no joiner can take —
	// they ask at the generation the domain is on — so the next take runs
	// inside the interval, or every peer the reanchor left behind has no
	// donor until the interval runs out.
	t.Run("the recent one is from a generation a domain has left", func(t *testing.T) {
		t.Parallel()
		h := newSnapHarness(t)
		if _, err := h.snap.Take(t.Context()); err != nil {
			t.Fatalf("the first take: %v", err)
		}
		seedCursor(t, h.estate, probeStream,
			statelog.Position{Stream: probeStream, Generation: 2, Seq: 10}, h.created)
		h.health.Position = statelog.Position{Stream: probeStream, Generation: 2, Seq: 10}
		h.clock = h.clock.Add(time.Minute)
		m, err := h.snap.Take(t.Context())
		if err != nil {
			t.Fatalf("a take after the domain moved generation = %v, want a snapshot "+
				"— the one held is from generation 1, which nobody can adopt", err)
		}
		if got := m.Domains["probe"].Generation; got != 2 {
			t.Fatalf("the new artefact names generation %d, want 2", got)
		}
		// AND ONE AT THE CURRENT GENERATION IS RECENT AGAIN.
		h.clock = h.clock.Add(time.Minute)
		if _, err := h.snap.Take(t.Context()); !isRecent(err) {
			t.Fatalf("a third take = %v, want a recent skip", err)
		}
	})
}

// A TAKE KEEPS ROOM FOR THE LOG ITS COPY HOLDS BACK, as well as for the copy.
//
// A copy stops every checkpoint for its whole run, so the live file's
// write-ahead log grows by what the node writes meanwhile, on the applier's
// volume (store.DB.CopyHoldsBack); a copy and a tenth is not enough for a node
// writing faster than a tenth of the copy's read rate. A copy is held while the
// estate is written, then the gate declines one volume one byte short of copy,
// tenth and log; declines the live file's volume one byte short of the log
// alone, with snapshots elsewhere; and takes one volume with exactly enough.
func TestASnapshotKeepsRoomForTheLogItsCopyHoldsBack(t *testing.T) {
	t.Parallel()
	hold := storetest.NewCopyHold()
	h := newSnapHarnessWith(t, store.Options{WrapDriver: hold.Wrap})
	ctx := t.Context()
	if err := h.estate.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`CREATE TABLE crewlet_snapshot_held (id INTEGER PRIMARY KEY, pad BLOB NOT NULL)`)
		return err
	}); err != nil {
		t.Fatalf("create the table written beside the copy: %v", err)
	}
	live := storetest.ReplicatedDB(t, h.estate)
	storetest.HoldCopy(t, live, hold, func() {
		for i := range snapshotHeldWrites {
			if err := h.estate.Tx(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, `INSERT INTO crewlet_snapshot_held (id, pad)
					VALUES (?, zeroblob(4096))`, i)
				return err
			}); err != nil {
				t.Fatalf("write row %d beside the copy: %v", i, err)
			}
		}
	})
	info, err := os.Stat(live.Path())
	if err != nil {
		t.Fatalf("measure the replicated estate: %v", err)
	}
	held := live.CopyHoldsBack(info.Size())
	if held <= 0 {
		t.Fatalf("the estate's handle measured a copy holding back %d after one held its "+
			"log under %d commits", held, snapshotHeldWrites)
	}
	want := int64(float64(info.Size())*statelog.SnapshotFreeSpaceFactor) + held
	liveDir := filepath.Dir(live.Path())
	declined := func(what string) string {
		t.Helper()
		_, err := h.snap.Take(ctx)
		var skip *statelog.ErrSkipped
		if !errors.As(err, &skip) || skip.Reason != statelog.SkipInsufficientSpace {
			t.Fatalf("%s: Take = %v, want insufficient_space", what, err)
		}
		return skip.Detail
	}

	// ONE VOLUME, the default's, one byte short of the copy, its tenth and
	// the log.
	statelog.MeasureVolumesWith(h.snap, func(string) (int64, error) { return want - 1, nil })
	if detail := declined("one volume short of the log"); !strings.Contains(detail,
		fmt.Sprintf("%d of it the write-ahead log", held)) {
		t.Errorf("the skip does not name the log the copy holds back: %s", detail)
	}

	// THE SNAPSHOTS ON A VOLUME OF THEIR OWN, with every room, and the live
	// file's one byte short of the log alone.
	h.dir = filepath.Join(t.TempDir(), "snapshots")
	h.rebuild(24 * time.Hour)
	statelog.MeasureVolumesWith(h.snap, func(dir string) (int64, error) {
		if dir == liveDir {
			return held - 1, nil
		}
		return 1 << 40, nil
	})
	if detail := declined("the live volume short of the log"); !strings.Contains(detail, liveDir) {
		t.Errorf("the skip does not name the live file's volume %s: %s", liveDir, detail)
	}

	// AND EXACTLY WHAT THE TAKE NEEDS on one volume is room.
	statelog.MeasureVolumesWith(h.snap, func(string) (int64, error) { return want, nil })
	if _, err := h.snap.Take(ctx); err != nil {
		t.Fatalf("a volume with room for the copy, its tenth and the log the copy holds "+
			"back declined the take: %v", err)
	}
}

// A TAKE RUNNING AS A JOIN CLOSES THE ESTATE IS A SKIP, with no file left.
//
// A join closes the estate to replace it, waiting out a take that is copying
// it, and the register must not say this node's snapshots fail. The next take,
// with the estate open again, succeeds. Mutation, red: answer the closed estate
// as the take's error.
func TestATakeTheEstateClosedUnderIsASkip(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		hold := storetest.NewCopyHold()
		h := newSnapHarnessWith(t, store.Options{WrapDriver: hold.Wrap})
		taken, closed := make(chan error, 1), make(chan error, 1)
		hold.Arm()
		defer hold.Release(errors.New("the case ended"))
		go func() {
			_, err := h.snap.Take(t.Context())
			taken <- err
		}()
		if held := hold.Wait(1, storetest.CopyHoldWait); held != 1 {
			t.Fatalf("%d takes are held at their copy, want one", held)
		}
		go func() { closed <- h.db.CloseReplicated() }()
		// The close has marked the estate closed and waits for the copy.
		synctest.Wait()
		hold.Release(nil)
		if err := <-closed; err != nil {
			t.Fatalf("CloseReplicated: %v", err)
		}
		if err := <-taken; !isUnhydrated(err) {
			t.Errorf("the take the estate closed under = %v, want an unhydrated skip", err)
		}
		if left := entryNames(t, h.dir); len(left) != 0 {
			t.Errorf("the take left %v", left)
		}
		if _, err := h.snap.Take(t.Context()); !isUnhydrated(err) {
			t.Errorf("a take with the estate closed = %v, want an unhydrated skip", err)
		}
		if _, err := h.db.OpenReplicated(t.Context(), 1); err != nil {
			t.Fatalf("reopen: %v", err)
		}
		if _, err := h.snap.Take(t.Context()); err != nil {
			t.Errorf("the take after the reopen: %v", err)
		}
	})
}

// isUnhydrated reports a take skipped because the node holds no whole estate.
func isUnhydrated(err error) bool {
	reason, ok := statelog.Skipped(err)
	return ok && reason == statelog.SkipUnhydrated
}

// snapshotHeldWrites is how many rows, four kibibytes each and one commit
// apiece, are written while a copy holds the log: enough that the log it holds
// back is hundreds of kibibytes, far past what one stray commit accounts for.
const snapshotHeldWrites = 64

// isRecent reports a take skipped because the newest artefact is recent.
func isRecent(err error) bool {
	reason, ok := statelog.Skipped(err)
	return ok && reason == statelog.SkipRecent
}

// A RECENT SNAPSHOT A PEER NEEDS MORE THAN IS TOO OLD WHATEVER ITS AGE: the peer refuses
// it, and the next would be the interval away.
//
// Mutation: leave the ask out of the gate, and the second take is skipped as recent.
func TestASnapshotAPeerNeedsMoreThanIsTakenAgainAtOnce(t *testing.T) {
	t.Parallel()
	h := newSnapHarness(t)
	first, err := h.snap.Take(t.Context())
	if err != nil {
		t.Fatalf("the first take: %v", err)
	}
	h.cursor(4_300)
	if _, err := h.snap.Take(t.Context()); !isRecent(err) {
		t.Fatalf("a second take nobody asked for = %v, want it skipped as recent", err)
	}
	h.asked = func(newest statelog.Manifest) bool {
		return newest.Domains[probeDomain{}.Name()].Seq < 4_300
	}
	again, err := h.snap.Take(t.Context())
	if err != nil {
		t.Fatalf("the take a peer asked for: %v", err)
	}
	was, now := first.Domains[probeDomain{}.Name()].Seq, again.Domains[probeDomain{}.Name()].Seq
	if was != 4_200 || now != 4_300 {
		t.Errorf("the snapshots stand at %d and %d, want 4200 and 4300", was, now)
	}
	// EVERY LATER ASK IT COVERS IS SERVED FROM IT: a peer that fails to install and asks
	// again, or a second one, has the database copied no second time.
	for range 3 {
		if _, err := h.snap.Take(t.Context()); !isRecent(err) {
			t.Errorf("a take once the ask is covered = %v, want it skipped as recent", err)
		}
	}
}

// THE PREVIOUS SNAPSHOT GOES LAST.
//
// Deleting first leaves a window in which this node can donate nothing at all,
// which costs the fleet a donor for the length of a full copy. The price is
// transiently twice the store, and it is the right way round.
func TestTheOldSnapshotIsRemovedOnlyAfterTheNewOneIsComplete(t *testing.T) {
	t.Parallel()
	h := newSnapHarness(t)
	if _, err := h.snap.Take(t.Context()); err != nil {
		t.Fatalf("the first take: %v", err)
	}
	// A second take at a later position, with the interval out of the way
	// and the clock moved on — a take's own instant is part of its name,
	// so two takes at one instant are one take.
	h.cursor(9_000)
	h.health.Position.Seq = 9_000
	h.clock = h.clock.Add(time.Hour)
	h.rebuild(time.Nanosecond)
	if _, err := h.snap.Take(t.Context()); err != nil {
		t.Fatalf("the second take: %v", err)
	}

	names := entryNames(t, h.dir)
	if len(names) != 2*statelog.SnapshotsKept {
		t.Fatalf("the directory holds %v, want one pair — the fleet is the "+
			"redundancy, so a second copy on this disk protects against nothing "+
			"the first does not", names)
	}
	for _, n := range names {
		if !strings.HasPrefix(n, "snapshot-9000-") {
			t.Fatalf("the directory holds %q, which is not the newest pair", n)
		}
	}
}

// AND A TAKE THAT FAILS LEAVES THE PREVIOUS SNAPSHOT INTACT.
//
// This is the half the end state cannot show. Rotating first would cost the
// fleet a donor for the whole length of a copy — and for ever, if the copy
// then fails. The staging makes the manifest's own publish fail, which is the
// last step: everything before it succeeded, so what survives is decided
// entirely by the order.
func TestAFailedTakeLeavesThePreviousSnapshotWhereItIs(t *testing.T) {
	t.Parallel()
	h := newSnapHarness(t)
	if _, err := h.snap.Take(t.Context()); err != nil {
		t.Fatalf("the first take: %v", err)
	}
	before := entryNames(t, h.dir)

	// A directory where the next manifest has to go, so its rename fails
	// after the copy and the scrub have both succeeded.
	h.cursor(9_000)
	h.health.Position.Seq = 9_000
	h.clock = h.clock.Add(time.Hour)
	h.rebuild(time.Nanosecond)
	blocked := filepath.Join(h.dir, fmt.Sprintf("snapshot-9000-%d.json",
		h.clock.UTC().UnixNano()))
	if err := os.Mkdir(blocked, 0o700); err != nil {
		t.Fatalf("stage the failure: %v", err)
	}
	// Not empty, so the take's own cleanup of a previous part file cannot
	// remove it and the rename genuinely has nowhere to go.
	if err := os.WriteFile(filepath.Join(blocked, "occupied"), []byte("x"), 0o600); err != nil {
		t.Fatalf("stage the failure: %v", err)
	}

	if _, err := h.snap.Take(t.Context()); err == nil {
		t.Fatal("a take whose manifest could not be published reported success")
	}
	after := entryNames(t, h.dir)
	for _, n := range after {
		if strings.HasPrefix(n, "snapshot.part") {
			t.Fatalf("a failed take left %q behind — a part file is debris, and "+
				"its sidecars would be applied to the next copy written under "+
				"that name", n)
		}
	}
	for _, want := range before {
		if !slicesContains(after, want) {
			t.Fatalf("%s is gone after a failed take — the previous snapshot is "+
				"this node's only donation until a new one is COMPLETE, and "+
				"removing it first costs the fleet a donor for the whole length "+
				"of a copy", want)
		}
	}
}

func entryNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// A COPY WITH NO MANIFEST IS DEBRIS, not a snapshot.
//
// Treating one as a snapshot would let a single crashed attempt suppress every
// later one through the interval gate — a node that silently stops donating
// because one run died.
func TestACopyWithNoManifestDoesNotCountAsASnapshot(t *testing.T) {
	t.Parallel()
	h := newSnapHarness(t)
	if err := os.MkdirAll(h.dir, 0o700); err != nil {
		t.Fatalf("create the snapshot directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(h.dir, "snapshot-1.db"), []byte("debris"), 0o600); err != nil {
		t.Fatalf("stage the debris: %v", err)
	}

	if _, err := h.snap.Take(t.Context()); err != nil {
		t.Fatalf("Take with a manifest-less copy present = %v, want a snapshot — "+
			"a crashed attempt must not suppress every later one", err)
	}
}

func slicesContains(in []string, want string) bool {
	for _, s := range in {
		if s == want {
			return true
		}
	}
	return false
}

// THE MANIFEST NAMES THE POSITION THE FILE KEEPS, not the one the node was
// at when it decided to take a snapshot.
//
// A recipient refuses a manifest that differs from the checkpoint inside the
// copy, and the checkpoint commits with the rows, so on a node that is
// applying the file is ahead of any earlier health reading. Stamped from
// health, every snapshot taken under write load is refused by its joiner.
// Staged deterministically: the health the gate reads says 4 200 while the
// file the copy is taken from already holds 4 207.
func TestASnapshotNamesThePositionTheFileKeeps(t *testing.T) {
	t.Parallel()
	h := newSnapHarness(t)
	h.cursor(4_207)

	m, err := h.snap.Take(t.Context())
	if err != nil {
		t.Fatalf("Take: %v", err)
	}
	copyPath := filepath.Join(h.dir, m.Artifact)
	// THE ARTEFACT IS ONE FILE, checked BEFORE this test opens it: the
	// donor read the copy's checkpoint, which grows a -wal and a lock
	// beside it, and neither may travel or be digested around.
	for _, n := range entryNames(t, h.dir) {
		if strings.Contains(n, ".db-") || strings.HasSuffix(n, ".lock") {
			t.Fatalf("the snapshot directory holds %q beside the artefact", n)
		}
	}
	digest, err := store.FileDigest(t.Context(), copyPath)
	if err != nil {
		t.Fatal(err)
	}
	if digest != m.SHA256 {
		t.Fatal("the manifest's checksum does not cover the bytes on disk")
	}

	inFile, err := statelog.CursorsInFile(t.Context(), copyPath)
	if err != nil {
		t.Fatalf("read the copy's checkpoint the way a recipient does: %v", err)
	}
	kept, ok := inFile[probeStream]
	if !ok {
		t.Fatalf("the copy holds no checkpoint for %s", probeStream)
	}
	named := m.Domains["probe"]
	if named.Seq != kept.Position.Seq || named.Generation != kept.Position.Generation {
		t.Fatalf("the manifest names %d/%d and the file keeps %d/%d — a recipient "+
			"refuses exactly this, so a snapshot taken while the applier commits "+
			"would be unadoptable", named.Generation, named.Seq,
			kept.Position.Generation, kept.Position.Seq)
	}
	if named.Seq != 4_207 {
		t.Fatalf("the manifest names %d, want the file's 4207", named.Seq)
	}
}

// A SNAPSHOT HOLDS EVERY COMMIT THAT RETURNED BEFORE IT WAS TAKEN, whichever
// connection its copy draws.
//
// The donor judges from its live state that it is caught up and holds nothing
// deferred, and a recipient resumes from the checkpoint the copy keeps — so the
// copy has to be the estate as of the take, never the estate as the connection
// it happens to draw last read it. Here the applier's commit lands on the
// pinned writer's own connection, which no copy draws, after the pool's last
// read; a copy that took its connection's last view would be offered at the
// checkpoint before that commit.
func TestASnapshotHoldsEveryCommitThatReturnedBeforeItWasTaken(t *testing.T) {
	t.Parallel()
	h := newSnapHarness(t)
	ctx := t.Context()
	w, err := h.estate.Writer(ctx)
	if err != nil {
		t.Fatalf("pin the applier's writer: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })
	var stood int64
	if err := h.estate.Read(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT seq FROM statelog_cursor WHERE stream = ?`,
			probeStream).Scan(&stood)
	}); err != nil || stood != 4_200 {
		t.Fatalf("the pool's last read before the commit: %d, %v", stood, err)
	}
	if err := w.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE statelog_cursor SET seq = 4207 WHERE stream = ?`,
			probeStream)
		return err
	}); err != nil {
		t.Fatalf("the applier's commit: %v", err)
	}

	m, err := h.snap.Take(ctx)
	if err != nil {
		t.Fatalf("Take: %v", err)
	}
	if got := m.Domains["probe"]; got.Seq != 4_207 {
		t.Fatalf("the snapshot is offered at %d, want the 4207 whose commit returned "+
			"before it was taken — its copy took the view its connection last read",
			got.Seq)
	}
}

// A DOMAIN THAT HAS APPLIED NOTHING IS AT THE ZERO POSITION, in the manifest
// and in the file alike.
//
// A fleet's newest domain has no checkpoint row until its first record. Its
// snapshots are still real artefacts — a joiner adopting one is at zero on
// that domain exactly as a fresh node is — and a manifest that named it as
// anything else, or a recipient that refused the absent row, would leave every
// snapshot unadoptable until somebody wrote to that log.
func TestADomainWithNoCheckpointIsSnapshottedAtZero(t *testing.T) {
	t.Parallel()
	h := newSnapHarness(t)
	if err := h.estate.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `DELETE FROM statelog_cursor`)
		return err
	}); err != nil {
		t.Fatalf("clear the checkpoint: %v", err)
	}
	h.health.Position = statelog.Position{Stream: probeStream}
	m, err := h.snap.Take(t.Context())
	if err != nil {
		t.Fatalf("Take: %v", err)
	}
	got := m.Domains["probe"]
	if got.Seq != 0 || got.Generation != 0 {
		t.Fatalf("the manifest names %d/%d for a domain that applied nothing, "+
			"want 0/0", got.Generation, got.Seq)
	}
	if !strings.HasPrefix(m.Artifact, "snapshot-0-") {
		t.Fatalf("the artefact is called %q, want a name carrying its zero "+
			"position", m.Artifact)
	}
	if _, err := os.Stat(filepath.Join(h.dir, m.Artifact)); err != nil {
		t.Fatalf("the artefact the manifest names is not there: %v", err)
	}
}

// A COPY WITHOUT THE CHECKPOINT OF A LOG THIS NODE APPLIED IS NO SNAPSHOT OF IT.
//
// So looks an empty database that opened where somebody removed the copy during the
// take, as a second taker in the same directory does first. At zero on every log it
// would pass for this node's newest snapshot for a whole interval, and the last good
// one would be rotated away for it.
//
// Mutation: place every absent row at zero.
func TestACopyWithoutTheCheckpointOfAnAppliedLogIsNoSnapshot(t *testing.T) {
	t.Parallel()
	h := newSnapHarness(t)
	if _, err := h.snap.Take(t.Context()); err != nil {
		t.Fatalf("the first take: %v", err)
	}
	before := entryNames(t, h.dir)
	if err := h.estate.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `DELETE FROM statelog_cursor`)
		return err
	}); err != nil {
		t.Fatalf("clear the checkpoint: %v", err)
	}
	h.clock = h.clock.Add(time.Hour)
	h.rebuild(time.Nanosecond)

	m, err := h.snap.Take(t.Context())
	if err == nil {
		t.Fatalf("a take whose copy lost the checkpoint answers %+v, want an error", m.Domains)
	}
	if reason, skipped := statelog.Skipped(err); skipped {
		t.Errorf("it skips as %q, want a failure that somebody is told of", reason)
	}
	for _, said := range []string{probeStream, "store.snapshot_dir"} {
		if !strings.Contains(err.Error(), said) {
			t.Errorf("the error doesn't name %s: %v", said, err)
		}
	}
	if after := entryNames(t, h.dir); !slices.Equal(after, before) {
		t.Errorf("the directory holds %q after it, want the last good snapshot alone: %q", after, before)
	}
}

// A SNAPSHOT NAMES THE STREAM THE FILE WAS APPLYING, NOT THE ONE ITS DONOR IS
// LIVE ON.
//
// Every checkpoint field is read out of the copy, the identity included: the
// donor's live registration and the file's stream differ once a stream is
// rebuilt. A donor restarted onto a recreated stream would stamp OLD rows with
// the NEW stream's identity, an artefact that passes every check a recipient
// can make (position matches the file, identity matches its live stream) and
// whose history no longer exists.
func TestASnapshotNamesTheStreamItsFileWasApplying(t *testing.T) {
	t.Parallel()
	h := newSnapHarness(t)
	// The checkpoint in the file was committed against the stream this
	// node was applying BEFORE the rebuild; the registration reports the
	// one it is live on now.
	h.created = liveStreamCreatedAt.Add(-72 * time.Hour)
	h.cursor(4_200)

	m, err := h.snap.Take(t.Context())
	if err != nil {
		t.Fatalf("Take: %v", err)
	}
	got := m.Domains["probe"]
	if !got.StreamCreatedAt.Equal(h.created) {
		t.Errorf("the manifest names the stream created at %s and the file was "+
			"applying the one created at %s — an identity from the donor's live "+
			"handle describes a stream the rows in this copy never saw",
			got.StreamCreatedAt.UTC(), h.created.UTC())
	}
	if got.StreamCreatedAt.Equal(liveStreamCreatedAt) {
		t.Error("the manifest took its identity from the donor's live " +
			"registration, which is the defect: the artefact then matches a " +
			"recipient's live stream while carrying another one's history")
	}
}

// AND AN OFFER FROM ANOTHER STREAM INSTANCE IS REFUSED BEFORE THE TRANSFER.
//
// A rebuilt stream comes back at generation 0 counting from 1, so it matches
// on generation, on record fields and on replay protocol. The broker's own
// creation instant is the only term that separates them — which is why it is
// stamped into every checkpoint and carried in every manifest.
func TestAnOfferFromAnotherStreamInstanceIsRefused(t *testing.T) {
	t.Parallel()
	offer := statelog.Offer{Manifest: statelog.Manifest{
		V: statelog.ManifestVersion,
		Domains: map[string]statelog.DomainPosition{"probe": {
			Stream:          probeStream,
			Generation:      1,
			Seq:             9_000,
			StreamCreatedAt: liveStreamCreatedAt.Add(-72 * time.Hour),
			RecordFields:    []string{},
			Replay:          statelog.ReplayStrict,
		}},
	}}
	build := map[string]statelog.Registered{"probe": {Domain: probeDomain{}, Spec: specOf(probeDomain{})}}

	req := statelog.OfferRequest{
		Need:            map[string]uint64{"probe": 1},
		Generations:     map[string]uint32{"probe": 1},
		StreamCreatedAt: map[string]time.Time{"probe": liveStreamCreatedAt},
	}
	err := offer.Usable(req, build, nil)
	if err == nil {
		t.Fatal("an artefact from a stream this node's log is not was accepted " +
			"— its sequences name a history this stream does not have, and " +
			"nothing else in the manifest can say so")
	}
	if !strings.Contains(err.Error(), "rebuilt") {
		t.Errorf("the refusal does not say what happened: %v", err)
	}

	// AND THE SAME OFFER IS USABLE when the instants agree, so this is a
	// refusal of a mismatch rather than of the term's presence.
	req.StreamCreatedAt["probe"] = liveStreamCreatedAt.Add(-72 * time.Hour)
	if err := offer.Usable(req, build, nil); err != nil {
		t.Errorf("an artefact from this node's own stream was refused: %v", err)
	}

	// AND AN INSTANT THAT DIFFERS ONLY BELOW THE STORED RESOLUTION IS THE
	// SAME STREAM.
	//
	// The artefact's copy came back through a microsecond column and the
	// joiner's came straight from the broker in nanoseconds, so an exact
	// comparison calls every honest artefact a recreation — which is the
	// same trap the applier's own identity check documents, and the
	// reason both go through one rule.
	offer.Manifest.Domains["probe"] = statelog.DomainPosition{
		Stream: probeStream, Generation: 1, Seq: 9_000,
		StreamCreatedAt: liveStreamCreatedAt,
		RecordFields:    []string{},
		Replay:          statelog.ReplayStrict,
	}
	req.StreamCreatedAt["probe"] = liveStreamCreatedAt.Add(37 * time.Nanosecond)
	if err := offer.Usable(req, build, nil); err != nil {
		t.Errorf("an artefact whose instant differs by 37ns was refused: %v — "+
			"the column keeps microseconds and the broker reports "+
			"nanoseconds, so this refuses every real snapshot", err)
	}

	// AND A JOINER THAT COULD NOT READ ITS OWN INSTANT ASKS WITHOUT ONE
	// rather than refusing every donor.
	delete(req.StreamCreatedAt, "probe")
	if err := offer.Usable(req, build, nil); err != nil {
		t.Errorf("a joiner naming no instant refused an otherwise usable "+
			"artefact: %v", err)
	}
}

// A SECOND TAKE AT THE SAME POSITION PUBLISHES ITS OWN PAIR, NOT OVER THE
// FIRST.
//
// A company quiet for a whole interval takes its next snapshot at the same
// position, so a pair named for its position would publish THROUGH the only
// artefact this node has, and a disk that filled between the copy and the
// manifest would destroy the last usable snapshot. The names must differ, so
// the new pair is written beside the old and the old rotated away only once
// the new manifest is durable.
func TestASecondTakeAtTheSamePositionDoesNotPublishOverTheFirst(t *testing.T) {
	t.Parallel()
	h := newSnapHarness(t)
	first, err := h.snap.Take(t.Context())
	if err != nil {
		t.Fatalf("the first take: %v", err)
	}

	// NO NEW RECORDS: the checkpoint has not moved, which is the ordinary
	// state of a quiet company at its next interval.
	h.clock = h.clock.Add(time.Hour)
	h.rebuild(time.Nanosecond)
	second, err := h.snap.Take(t.Context())
	if err != nil {
		t.Fatalf("the second take: %v", err)
	}

	if second.Artifact == first.Artifact {
		t.Fatalf("both takes published as %q — publishing over the only "+
			"artefact this node has means removing its manifest and renaming "+
			"over its database before the replacement is durable, so a disk "+
			"that fills in between leaves the node with neither", second.Artifact)
	}
	if second.Domains["probe"].Seq != first.Domains["probe"].Seq {
		t.Fatalf("the case did not exercise a re-take at one position: %d then %d",
			first.Domains["probe"].Seq, second.Domains["probe"].Seq)
	}

	// AND WHAT SURVIVES IS ONE COMPLETE PAIR: the new one, with its
	// manifest readable and its bytes where the manifest says.
	names := entryNames(t, h.dir)
	if len(names) != 2*statelog.SnapshotsKept {
		t.Fatalf("the directory holds %v, want one complete pair", names)
	}
	if _, err := os.Stat(filepath.Join(h.dir, second.Artifact)); err != nil {
		t.Fatalf("the artefact the newest manifest names is not there: %v", err)
	}
	back, err := statelog.ReadManifest(filepath.Join(h.dir,
		strings.TrimSuffix(second.Artifact, ".db")+".json"))
	if err != nil {
		t.Fatalf("read the newest manifest back: %v", err)
	}
	if back.Artifact != second.Artifact {
		t.Errorf("the manifest on disk names %q and the take reported %q",
			back.Artifact, second.Artifact)
	}
}

// TestAFreshArtefactShortOfADomainDoesNotSuppressATake is the rollout hazard,
// at its source.
//
// On the day a domain is added, every artefact on every node's disk was taken
// by the build before it and names one domain too few. [statelog.Offer.Usable]
// refuses such an artefact WHOLESALE, so no joiner can adopt any of them — and
// judged on its age alone, each node then declines to take a complete one for
// a whole interval, while the trim goes on counting the useless artefacts as
// snapshots.
func TestAFreshArtefactShortOfADomainDoesNotSuppressATake(t *testing.T) {
	t.Parallel()
	h := newSnapHarness(t)
	if _, err := h.snap.Take(t.Context()); err != nil {
		t.Fatalf("the first take: %v", err)
	}

	// THE CONTROL FIRST: an artefact naming every domain this node runs
	// still suppresses, or this change would simply disable the interval.
	if _, err := h.snap.Take(t.Context()); !isRecentSkip(err) {
		t.Fatalf("a second take against a complete artefact = %v, want a recent skip", err)
	}

	// Now the build registers a second domain. The artefact on disk is
	// young and names only the first.
	h.rebuildWith(24*time.Hour, probeDomain{}, secondDomain{})
	if _, err := h.snap.Take(t.Context()); isRecentSkip(err) {
		t.Fatal("a young artefact that names no position for a domain this node runs " +
			"suppressed a take, so the fleet would hold nothing adoptable for a " +
			"whole interval")
	}
}

func isRecentSkip(err error) bool {
	reason, ok := statelog.Skipped(err)
	return ok && reason == statelog.SkipRecent
}

// secondDomain is a domain the harness's artefacts predate, for the rollout
// case. It declares nothing the snapshotter needs beyond its name and stream.
type secondDomain struct{ probeDomain }

func (secondDomain) Name() string { return "second" }

// Stream is the probe's own declaration under another name, so it is a
// complete spec — a record ceiling included, which every domain declares —
// and the one it is registered with ([specOf]) instantiates it.
func (secondDomain) Stream() statelog.StreamSpec {
	spec := probeDomain{}.Stream()
	spec.Name = "CREWLET_SECOND"
	spec.Subjects = []string{"crewlet.second.log.>"}
	spec.SubjectPrefix = "crewlet.second.log"
	return spec
}

// A TAKE WRITES THE MANIFEST EVERY BUILD READS, AND NAMES EVERY LOG.
//
// The manifest is a peer's payload as much as this node's file: a donor offers
// it to a joiner of whichever build shares the fleet through a rolling upgrade,
// and a node upgraded in place offers the one it wrote before. So what a take
// writes is pinned field for field — the ten keys of the artefact's claim and
// the position fields of each log — rather than whatever the struct happens to
// hold, because a field added here is one every reader of an earlier shape
// meets, and one removed is a refusal a recipient could no longer make. And a
// snapshotter over no estate file has nothing to copy, so it is refused.
func TestATakeWritesTheManifestEveryBuildReads(t *testing.T) {
	t.Parallel()
	h := newSnapHarness(t)
	m, err := h.snap.Take(t.Context())
	if err != nil {
		t.Fatalf("Take: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(h.dir, strings.TrimSuffix(m.Artifact, ".db")+".json"))
	if err != nil {
		t.Fatalf("read the manifest: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("decode the manifest: %v", err)
	}
	want := []string{"artifact", "bytes", "domains", "engine_version", "migrations",
		"node_id", "scrubbed", "sha256", "taken_at", "v"}
	if got := slices.Sorted(maps.Keys(fields)); !slices.Equal(got, want) {
		t.Errorf("a take writes the manifest keys %v, want exactly %v", got, want)
	}
	var domains map[string]map[string]json.RawMessage
	if err := json.Unmarshal(fields["domains"], &domains); err != nil {
		t.Fatalf("decode the manifest's logs: %v", err)
	}
	if got := slices.Sorted(maps.Keys(domains)); !slices.Equal(got, []string{"probe"}) {
		t.Fatalf("the manifest names the logs %v, want every registered one: [probe]", got)
	}
	wantPos := []string{"first_seq_at_take", "generation", "last_seq_at_take",
		"record_fields", "replay", "seq", "stream", "stream_created_at"}
	if got := slices.Sorted(maps.Keys(domains["probe"])); !slices.Equal(got, wantPos) {
		t.Errorf("a log's position is written as %v, want exactly %v", got, wantPos)
	}

	reg := statelog.Registered{Domain: probeDomain{}, Spec: specOf(probeDomain{}),
		Health: func() statelog.Health { return h.health }}
	if _, err := statelog.NewSnapshotter(statelog.SnapshotDeps{
		Domains: []statelog.Registered{reg}, Dir: h.dir, NodeID: "node-a", Interval: time.Hour,
		Recipients: func(context.Context) (int, error) { return 2, nil },
	}); err == nil {
		t.Error("a snapshotter over no estate file was built")
	}
}

// A MANIFEST IS READ ONLY AT THE VERSION THIS BUILD READS.
//
// The version is what a reader must refuse, so one of another version is
// nobody's artefact here — no donor offers it and no loop counts it as this
// node's current one — and so is one that does not decode. One at this
// version is read whatever else it carries: fields are added within a
// version, so a later build reads what this one took, and a node upgraded in
// place still offers what it took before.
func TestAManifestIsReadOnlyAtTheVersionThisBuildReads(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, tc := range map[string]struct {
		body string
		read bool
	}{
		"this version": {read: true,
			body: `{"v":3,"artifact":"snapshot-1-1.db","domains":{"probe":{"seq":1}}}`},
		"version 2": {body: `{"v":2,"domains":{}}`},
		"version 4": {body: `{"v":4,"artifact":"snapshot-1-1.db","domains":{}}`},
		"no JSON":   {body: `snapshot`},
	} {
		path := filepath.Join(dir, strings.ReplaceAll(name, " ", "-")+".json")
		if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := statelog.ReadManifest(path); (err == nil) != tc.read {
			t.Errorf("a manifest of %s was read %v (%v), want %v", name, err == nil, err, tc.read)
		}
	}
}

// WHAT A PROCESS KNOWS OF ITS ROWS NAMES EVERY FINDING, where the identity names the first of
// them: the question of what a node had read stands behind any other.
//
// Mutation: read it off [statelog.Runner.StreamIdentity].
func TestWhatAProcessKnowsHidesNoFinding(t *testing.T) {
	t.Parallel()
	h := newApplyHarness(t, probeDomain{})
	h.fetch.offer(1, env(1, "edit", "1", "op-1", nil))
	if err := h.run(1); err != nil {
		t.Fatalf("run: %v", err)
	}
	if known := h.runner.KnownHealth(); known.AheadOfLog() || known.LogDiverged || known.ReadBefore ||
		known.GenerationPassed || known.StreamRecreated || known.Position.Seq != 1 {
		t.Fatalf("the control, rows nothing was found about: %+v", known)
	}
	stance := h.runner.Stance()
	if _, _, err := h.runner.ObserveRead(stance, &statelog.LostRead{Read: statelog.HeldRecord{Seq: 9},
		By: statelog.WitnessNode}); err != nil {
		t.Fatalf("open the question: %v", err)
	}
	h.runner.ObserveFleetGeneration(stance.At.Generation + 1)
	h.runner.ObserveEnd(stance, 0)
	if err := h.runner.StreamIdentity(); !errors.Is(err, statelog.ErrGenerationPassed) || errors.Is(err, statelog.ErrReadBefore) {
		t.Fatalf("the identity answers %v, want the passed generation alone, or this shows nothing", err)
	}
	known := h.runner.KnownHealth()
	if !known.ReadBefore || !known.GenerationPassed || !known.AheadOfLog() || known.LastSeq == nil || *known.LastSeq != 0 {
		t.Errorf("it knows %+v, want the question, the passed generation and the log's end at 0", known)
	}
}
