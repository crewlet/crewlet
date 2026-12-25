package statelogtest

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// evictionLister is what the trim asks an identity-claiming domain: every
// eviction its own applied rows hold, on its own log. Declared here as well as
// in the engine: the suite consumes it too, so a domain answers it before the
// trim ever runs against its log.
type evictionLister interface {
	Evictions(ctx context.Context, db store.ReplicatedReader) ([]statelog.EvictionRow, error)
}

// runEvictions reports what [Evictions] found.
func runEvictions(t *testing.T, new Factory) {
	t.Helper()
	t.Run("an identity-claiming domain lists the evictions on its own log",
		func(t *testing.T) {
			if err := Evictions(t, new); err != nil {
				t.Fatal(err)
			}
		})
	t.Run("a generation record's evictions count where its log says nothing else",
		func(t *testing.T) {
			if err := CarriedEvictions(t, new); err != nil {
				t.Fatal(err)
			}
		})
}

// CarriedEvictions certifies that a domain applies the evictions a generation record
// carries onto a log built again ([statelog.DecidedGates.Evicted]): each from that record on, as
// who made it when, unless the log evicted or readmitted that node before it. The log's
// readers count nodes by that rule from the records alone, so rows applied by another would
// drop what they accept. It returns the verdict for [Declaration]'s reason.
func CarriedEvictions(t *testing.T, new Factory) error {
	t.Helper()
	c := new(t)
	if !c.Domain.ClaimsIdentity() {
		return nil
	}
	name := c.Domain.Name()
	probe, probes := c.Domain.(statelog.EvictionProbe)
	lister, lists := c.Domain.(evictionLister)
	if !probes || !lists || c.EncodeGate == nil {
		return fmt.Errorf("%s claims identity and lacks an eviction probe, listing or record", name)
	}
	const away, back, again = "suite-node-away", "suite-node-back", "suite-node-again"
	base := time.Unix(1_700_000_000, 0).UTC()
	evicted := base.Add(-time.Hour)
	generation, keeps, err := probe.Generations().GenerationRecord(suiteGeneration(statelog.DecidedGates{
		Evicted: []statelog.CarriedEviction{{Node: again, By: "ops-1", At: evicted},
			{Node: away, By: "ops-1", At: evicted}, {Node: back, By: "ops-1", At: evicted}},
	}))
	if err != nil {
		return fmt.Errorf("%s can't write a generation record: %w", name, err)
	}
	if !keeps {
		return fmt.Errorf("%s keeps no generation record", name)
	}
	decided, err := probe.Generations().GenerationDecided(generation.Payload)
	if err != nil {
		return fmt.Errorf("%s can't read back what its generation record carries: %w", name, err)
	}
	if len(decided.Gates.Evicted) != 3 || decided.Gates.Evicted[1].Node != away ||
		!decided.Gates.Evicted[1].At.Equal(evicted) {
		return fmt.Errorf("%s reads back %+v as what its generation record carries", name, decided)
	}
	gate := func(node string, readmit bool) []byte {
		body, gErr := c.EncodeGate(node, readmit)
		if gErr != nil {
			t.Fatalf("encode %s's gate record: %v", name, gErr)
		}
		return body
	}
	db := openEstate(t, c)
	w, err := db.Writer(t.Context())
	if err != nil {
		t.Fatalf("pin a writer: %v", err)
	}
	defer func() { _ = w.Close() }()
	record := func(seq uint64, body []byte) statelog.Record {
		env, envErr := c.Domain.Envelope(body)
		if envErr != nil {
			t.Fatalf("envelope of %s's record: %v", name, envErr)
		}
		return statelog.Record{Envelope: env, Payload: body, StoredAt: base.Add(time.Duration(seq) * time.Minute),
			Position: statelog.Position{Stream: c.spec().Name, Generation: 2, Seq: seq}}
	}
	apply := func(seq uint64, body []byte) {
		rec := record(seq, body)
		if aErr := w.Tx(t.Context(), func(tx *sql.Tx) error {
			return applyOne(t.Context(), c, tx, rec, statelog.ApplyOptions{Now: rec.StoredAt, StoredAt: rec.StoredAt,
				ArbitratedKinds: c.spec().ArbitratedKinds, MaxVariables: db.Caps().MaxVariables})
		}); aErr != nil {
			t.Fatalf("apply %s's record at %d: %v", name, seq, aErr)
		}
	}
	rows := func() map[string]statelog.EvictionRow {
		listed, lErr := lister.Evictions(t.Context(), db.Reader())
		if lErr != nil {
			t.Fatalf("list %s's evictions: %v", name, lErr)
		}
		out := map[string]statelog.EvictionRow{}
		for _, row := range listed {
			out[row.NodeID] = row
		}
		return out
	}

	apply(1, gate(back, true))
	apply(2, gate(again, false))
	apply(3, generation.Payload)
	at := func(seq uint64) uint64 {
		return uint64(statelog.Position{Stream: c.spec().Name, Generation: 2, Seq: seq}.Packed())
	}
	got := rows()
	if row := got[away]; row.Back || row.From != at(3) || row.By != "ops-1" || !row.At.Equal(evicted) {
		return fmt.Errorf("%s lists a carried eviction as %+v, want it from the generation record on, by who made "+
			"it and when", name, row)
	}
	if row, held := got[back]; !held || !row.Back {
		return fmt.Errorf("%s lists a node readmitted before the generation record that carries its eviction as "+
			"%+v: the readmission came later", name, row)
	}
	if row := got[again]; row.Back || row.From != at(2) {
		return fmt.Errorf("%s lists a node evicted before the generation record that carries an older eviction of "+
			"it as %+v, want the one on this log", name, row)
	}
	for writer, want := range map[string]bool{away: true, back: false, again: true} {
		rec := record(4, gate("suite-node-other", false))
		rec.Writer = writer
		var gated bool
		if err = w.Tx(t.Context(), func(tx *sql.Tx) (gErr error) {
			_, gated, gErr = c.Applier.Gated(t.Context(), tx, rec)
			return gErr
		}); err != nil {
			t.Fatalf("ask %s's applier: %v", name, err)
		}
		if gated != want {
			return fmt.Errorf("%s drops a record %s wrote past the generation record: %v, want %v", name, writer,
				gated, want)
		}
	}
	apply(5, gate(away, true))
	if row := rows()[away]; !row.Back {
		return fmt.Errorf("%s keeps a carried eviction over a readmission: %+v", name, row)
	}
	set := func(evicted ...statelog.EvictionRow) error {
		if sErr := w.Tx(t.Context(), func(tx *sql.Tx) error {
			return probe.SetEvictions(t.Context(), tx, c.spec().Name, evicted)
		}); sErr != nil {
			return fmt.Errorf("%s could not set the evictions a reanchor leaves: %w", name, sErr)
		}
		if left := rows(); len(left) != len(evicted) {
			return fmt.Errorf("%s lists %d evictions where a reanchor left %d", name, len(left), len(evicted))
		}
		return nil
	}
	if err = set(statelog.EvictionRow{NodeID: back, At: evicted, By: "ops-2", From: at(4)}); err != nil {
		return err
	}
	if row := rows()[back]; row.Back || row.From != at(4) || row.By != "ops-2" || !row.At.Equal(evicted) {
		return fmt.Errorf("%s lists the eviction a reanchor left as %+v", name, row)
	}
	// ONE LEFT AS BACK holds that node's older eviction off, and none that comes after.
	if err = set(statelog.EvictionRow{NodeID: back, At: evicted, From: at(7) - 1, Readmitted: at(7), Back: true}); err != nil {
		return err
	}
	apply(6, gate(back, false))
	if row := rows()[back]; !row.Back || row.Readmitted != at(7) {
		return fmt.Errorf("%s lists a node that a reanchor left as back as %+v, over an older eviction", name, row)
	}
	apply(8, gate(back, false))
	if row := rows()[back]; row.Back || row.From != at(8) {
		return fmt.Errorf("%s lists a node evicted since a reanchor left it as back as %+v", name, row)
	}
	if err = set(statelog.EvictionRow{NodeID: back, At: evicted, By: "ops-2", From: at(4)}); err != nil {
		return err
	}
	// ONE THAT SAYS WHO STOOD EVICTED BEFORE IT adds nothing to the rows it set.
	facts := suiteGeneration(statelog.DecidedGates{Since: 6, Evicted: []statelog.CarriedEviction{
		{Node: away, By: "ops-1", At: evicted}, {Node: back, By: "ops-1", At: evicted, Lost: true, Older: true}}})
	facts.Generation++
	restored, _, err := probe.Generations().GenerationRecord(facts)
	if err != nil {
		return fmt.Errorf("%s can't write a restored log's generation record: %w", name, err)
	}
	if decided, err = probe.Generations().GenerationDecided(restored.Payload); err != nil ||
		decided.Gates.Since != 6 || !decided.Gates.Evicted[1].Lost || !decided.Gates.Evicted[1].Older {
		return fmt.Errorf("%s reads back %+v as what a restored log's generation record says (%w)", name, decided, err)
	}
	apply(6, restored.Payload)
	if left := rows(); len(left) != 1 || left[back].From != at(4) {
		return fmt.Errorf("%s adds to the evictions a reanchor of a restored log set: %+v", name, left)
	}
	return set()
}

// Evictions certifies that a domain which claims identity answers, from its
// own applied rows, which nodes are evicted on its own log, and that one which
// claims none does not pretend to.
//
// The trim stops counting a node on a log only once its tombstone there is
// older than the fence window, and the floor theorem binds every identity
// log, so each needs its own answer: without one, an evicted node is counted
// for ever and the log grows to its ceiling. Asserted is the whole cycle the
// trim and node gate rely on: the eviction's own position (the gate's
// comparand) and the broker's instant (the fence window's start), a
// readmission kept as a row, and a re-eviction that clears it. It returns the
// verdict for [Declaration]'s reason.
func Evictions(t *testing.T, new Factory) error {
	t.Helper()
	c := new(t)
	name := c.Domain.Name()
	lister, lists := c.Domain.(evictionLister)
	if !c.Domain.ClaimsIdentity() {
		if lists {
			return fmt.Errorf("%s claims no identity and lists evictions — the "+
				"trim never asks a domain that does not count nodes, so the "+
				"answer is a second opinion nothing reads", name)
		}
		return nil
	}
	switch {
	case !lists:
		return fmt.Errorf("%s claims identity and lists no evictions, so the "+
			"trim can never stop counting an evicted node on its log — the log "+
			"grows behind a node that is not coming back until its ceiling "+
			"refuses writes", name)
	case c.EncodeGate == nil:
		return fmt.Errorf("%s claims identity and supplies no eviction record, "+
			"so nothing can show its rows answer for one", name)
	}

	db := openEstate(t, c)
	w, pinErr := db.Writer(t.Context())
	if pinErr != nil {
		t.Fatalf("pin a writer: %v", pinErr)
	}
	defer func() { _ = w.Close() }()

	const node = "suite-node-away"
	base := time.Unix(1_700_000_000, 0).UTC()
	var seq uint64
	apply := func(readmit bool) (statelog.Position, time.Time) {
		t.Helper()
		seq++
		body, err := c.EncodeGate(node, readmit)
		if err != nil {
			t.Fatalf("encode %s's gate record: %v", name, err)
		}
		env, err := c.Domain.Envelope(body)
		if err != nil {
			t.Fatalf("envelope of %s's gate record: %v", name, err)
		}
		if !c.Domain.InstallsGate(env) {
			t.Fatalf("%s's gate record is not declared as installing a gate, "+
				"so a build that cannot decode it would defer it", name)
		}
		at := statelog.Position{Stream: c.spec().Name, Generation: 1, Seq: seq}
		stored := base.Add(time.Duration(seq) * time.Minute)
		rec := statelog.Record{Envelope: env, Position: at, Payload: body, StoredAt: stored}
		opts := statelog.ApplyOptions{
			Now: stored, StoredAt: stored,
			ArbitratedKinds: c.spec().ArbitratedKinds,
			MaxVariables:    db.Caps().MaxVariables,
		}
		if err := w.Tx(t.Context(), func(tx *sql.Tx) error {
			return applyOne(t.Context(), c, tx, rec, opts)
		}); err != nil {
			t.Fatalf("apply %s's gate record at %s: %v", name, at, err)
		}
		return at, stored
	}
	standing := func() (statelog.EvictionRow, error) {
		rows, err := lister.Evictions(t.Context(), db.Reader())
		if err != nil {
			return statelog.EvictionRow{}, fmt.Errorf("%s could not list its "+
				"evictions: %w", name, err)
		}
		var found []statelog.EvictionRow
		for _, row := range rows {
			if row.NodeID == node {
				found = append(found, row)
			}
		}
		if len(found) != 1 {
			return statelog.EvictionRow{}, fmt.Errorf("%s lists %d eviction "+
				"row(s) for %s, want exactly one — a node's standing on a log "+
				"is one fact", name, len(found), node)
		}
		return found[0], nil
	}

	evicted, at := apply(false)
	row, err := standing()
	switch {
	case err != nil:
		return err
	case row.Back:
		return fmt.Errorf("%s lists %s as back straight after its eviction", name, node)
	case row.From != uint64(evicted.Packed()):
		return fmt.Errorf("%s lists %s's eviction above %d, want its own "+
			"position %d — the gate drops records by comparing against exactly "+
			"this", name, node, row.From, evicted.Packed())
	case !row.At.Equal(at):
		return fmt.Errorf("%s lists %s's eviction at %s, want the broker's "+
			"own instant %s — the fence window is measured from it, and a "+
			"clock any one node read would give every node a different "+
			"window", name, node, row.At, at)
	}

	readmitted, _ := apply(true)
	if row, err = standing(); err != nil {
		return err
	}
	if !row.Back || row.Readmitted != uint64(readmitted.Packed()) ||
		row.From != uint64(evicted.Packed()) {
		return fmt.Errorf("%s lists %s after its readmission as %+v, want its "+
			"row kept, the eviction at %d and the readmission at %d — a "+
			"readmission is an inverse commit, not a delete",
			name, node, row, evicted.Packed(), readmitted.Packed())
	}

	again, _ := apply(false)
	if row, err = standing(); err != nil {
		return err
	}
	if row.Back || row.From != uint64(again.Packed()) {
		return fmt.Errorf("%s lists %s after a second eviction as %+v, want "+
			"evicted again above %d — a re-eviction clears the readmission",
			name, node, row, again.Packed())
	}
	return nil
}
