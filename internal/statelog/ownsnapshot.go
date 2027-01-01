package statelog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/store"
)

// A NODE GOES BACK TO ITS OWN SNAPSHOT where that holds what its rows and a log have lost ([LostRead]), on the
// operator's word alone. The rows then stand past the log's end, which is the restored case of a reanchor
// ([ReanchorRestored]), as if the database had never been lost since the snapshot was taken.

// OwnLog is one log of this node as [OwnSnapshotFits] weighs its snapshot against it.
type OwnLog struct {
	Log         LogReader
	Created     time.Time
	First, Last uint64 // First is what a trim left alone where each node follows its own (EachOwn)

	// Generation is the newest that it, or what this node had read of it, is known to stand in.
	Generation uint32

	// Asks is whether this node had read more of it than its rows and the log hold: rows past its end, or beside
	// another history there, are then what the operator goes back for.
	Asks bool

	// EachOwn is a log that each data node follows from its own rows ([Domain.ClaimsIdentity]).
	EachOwn bool

	// Rows is where the rows stand by all that names their last record, where their own row can't be read.
	Rows *Checkpoint

	// Trim is what the trim says it removed. RIGHT AT ITS EDGE only that says whether the record below First, which the
	// log holds no more, is the one the snapshot read there.
	Trim Removed
}

// holds is whether seq was the record stored at storedAt, on the log or right below where the trim left it.
func (l OwnLog) holds(ctx context.Context, seq uint64, storedAt time.Time) (bool, error) {
	if seq == 0 || seq+1 != l.First {
		return HoldsRecord(ctx, l.Log, seq, storedAt)
	}
	if l.Trim.LastAt.IsZero() || l.Trim.Below != l.First || !SameRecord(l.Trim.LastAt, storedAt) {
		return false, nil
	}
	return HoldsRecord(ctx, l.Log, l.Trim.Below, l.Trim.LeftAt) // or that row is of another history
}

// OwnSnapshotFits refuses to go back to the snapshot of m where that would lose something on another log. IT IS TAKEN
// WHOLE: every log goes back to where the snapshot has it, and reads on from there, so each has to hold all that lies
// between that and db's rows. The refusal names every log that doesn't. What it answers is each log on which the rows
// go on from another place than the snapshot's checkpoint ([lastHeld]).
func OwnSnapshotFits(ctx context.Context, db ReadEstate, m Manifest, logs map[string]OwnLog) (map[string]Placement, error) {
	var unfit []string
	places := map[string]Placement{}
	for _, name := range slices.Sorted(maps.Keys(logs)) {
		at, named := m.Domains[name]
		if !named {
			unfit = append(unfit, fmt.Sprintf("it has no rows of %s", name))
			continue
		}
		place, why, err := ownFits(ctx, db, at, logs[name])
		if err != nil {
			return nil, fmt.Errorf("statelog: weigh this node's snapshot against %s: %w", at.Stream, err)
		}
		if place != nil {
			places[name] = *place
		}
		if why != "" {
			unfit = append(unfit, fmt.Sprintf("on %s %s", at.Stream, why))
		}
	}
	if len(unfit) == 0 {
		return places, nil
	}
	return nil, refuseReanchor("this node's snapshot of %s is taken back whole, and it can't be: %s", m.TakenAt.UTC().Format(time.RFC3339), strings.Join(unfit, "; "))
}

// ownFits is why the snapshot, which stands at at on log, can't stand in for db's rows there, empty where it can, and
// where it goes on from, nil for its own checkpoint.
func ownFits(ctx context.Context, db ReadEstate, at DomainPosition, log OwnLog) (place *Placement, why string, err error) {
	now, held, err := CheckpointOf(ctx, db, at.Stream)
	if err != nil {
		if log.Rows == nil {
			return nil, "", err
		}
		now, held = *log.Rows, true
	}
	held = held && now.At.Seq > 0
	rebuilt := at.Seq > 0 && !SameRecord(at.StreamCreatedAt, log.Created)
	newest := log.Generation
	if held {
		newest = max(newest, now.At.Generation)
	}
	switch {
	case newest > at.Generation:
		// A REANCHOR FROM ROWS THIS OLD would void all that was written since the last one.
		return nil, fmt.Sprintf("the log was re-anchored to generation %d since, and the snapshot is of generation %d, so it "+
			"holds nothing written after that", newest, at.Generation), nil
	case log.EachOwn && Replayable(at.Seq, log.First):
		return nil, "", nil // what its rows lack is this node's own to derive again
	}
	if !log.Asks && at.Seq > 0 && (rebuilt || at.Seq+1 >= log.First) {
		onLog := false
		if !rebuilt {
			if onLog, err = log.holds(ctx, at.Seq, at.CheckpointStoredAt); err != nil {
				return nil, "", err
			}
		}
		if !onLog {
			if place, err = lastHeld(ctx, at, log, rebuilt); err != nil {
				return nil, "", err
			}
			switch {
			case place != nil:
				at, rebuilt = place.Of(at), false
			case rebuilt:
				return nil, "the snapshot is of the log that this one was built in place of", nil
			default:
				if at.Seq < log.First {
					return nil, fmt.Sprintf("the log begins at %d, and nothing shows that the record below that, which a trim "+
						"took, is the one the snapshot ends at", log.First), nil
				}
				return nil, fmt.Sprintf("the snapshot ends at record %d, which the log doesn't hold", at.Seq), nil
			}
		}
	}
	if !rebuilt && !Replayable(at.Seq, log.First) {
		return nil, fmt.Sprintf("the log begins at %d, and the snapshot ends at %d", log.First, at.Seq), nil
	}
	// WHAT THE ROWS HOLD PAST THE SNAPSHOT is read again from the log, so that has to hold it.
	if !held || !rebuilt && now.At.Seq <= at.Seq && !now.StoredAt.After(at.CheckpointStoredAt) {
		return place, "", nil
	}
	if onLog, readErr := HoldsRecord(ctx, log.Log, now.At.Seq, now.StoredAt); readErr != nil || onLog {
		return place, "", readErr
	}
	return nil, fmt.Sprintf("the rows hold record %d, which neither the snapshot nor the log does", now.At.Seq), nil
}

// lastHeld is where the rows of the snapshot, which states at, stand on log once the reads' barriers that moved its
// checkpoint on are left out: at the newest record they hold, which log holds too, or before log's first where they hold
// none, as on a log built again (rebuilt). The log is read again from there, so nothing is lost, and nothing written since
// is passed over. Nil where log doesn't go back that far.
func lastHeld(ctx context.Context, at DomainPosition, log OwnLog, rebuilt bool) (*Placement, error) {
	held := at.Holds
	switch {
	case held.Seq == 0:
		if at.Generation > 0 || !Replayable(0, log.First) {
			return nil, nil
		}
	case rebuilt || held.Generation != at.Generation:
		return nil, nil
	default:
		if on, err := log.holds(ctx, held.Seq, held.StoredAt); err != nil || !on {
			return nil, err
		}
	}
	return &Placement{At: Position{Stream: at.Stream, Generation: at.Generation, Seq: held.Seq}, KeyedTo: log.Created,
		Names: held.StoredAt, From: at.Generation}, nil
}

// AdoptOwn installs this node's own snapshot of m, whose bytes are at artefact, by the steps of [Adopter.Join] but for
// the transfer: the file is copied, so the snapshot stays. The caller weighed it, which said places ([OwnSnapshotFits]),
// and halted every applier, or [AdoptDeps.Still] does. What it answers is as [Adopter.Join]'s, a fault of this node's own among it ([ErrJoinerFault]).
func (a *Adopter) AdoptOwn(ctx context.Context, m Manifest, places map[string]Placement, artefact string) (Adoption, error) {
	known, err := store.KnownMigrations(store.EstateReplicated)
	if err != nil {
		return Adoption{}, fmt.Errorf("statelog: read this binary's schema: %w", err)
	}
	offer := Offer{Donor: a.deps.NodeID, Manifest: m}
	if err = offer.Usable(OfferRequest{}, a.deps.Domains, known); err != nil {
		return Adoption{}, fmt.Errorf("statelog: this node's own snapshot can't be used: %w", err)
	}
	keep, err := a.adopt(ctx, offer, OfferRequest{}, places, a.now(),
		func(ctx context.Context, dest string) (Fetched, error) { return copyArtefact(ctx, artefact, dest) })
	if keep != nil {
		return Adoption{Manifest: m, Release: keep}, err
	}
	if fault := (*nodeFault)(nil); errors.As(err, &fault) && ctx.Err() == nil && !errors.Is(err, ErrEstateNotRestored) {
		return Adoption{}, fmt.Errorf("%w, met going back to its own: %w", ErrJoinerFault, err)
	}
	return Adoption{}, err
}

// copyArtefact copies the artefact at src to dest, which must not exist, hashed as it is written. A failure at dest is this
// node's own disk ([ownFault]), one at src the snapshot's.
func copyArtefact(ctx context.Context, src, dest string) (_ Fetched, err error) {
	in, err := os.Open(src)
	if err != nil {
		return Fetched{}, fmt.Errorf("statelog: open this node's own snapshot: %w", err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return Fetched{}, ownFault(fmt.Errorf("statelog: create %s: %w", dest, err))
	}
	defer func() { err = errors.Join(err, ownFault(out.Close())) }()
	hash, unread := sha256.New(), error(nil)
	n, err := io.Copy(io.MultiWriter(out, hash), readFunc(func(p []byte) (n int, readErr error) {
		if readErr = ctx.Err(); readErr == nil { // a copy of gigabytes ends when its caller does
			n, readErr = in.Read(p)
		}
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			unread = readErr
		}
		return n, readErr
	}))
	switch {
	case unread != nil:
		return Fetched{}, fmt.Errorf("statelog: read this node's own snapshot: %w", unread)
	case err != nil:
		return Fetched{}, ownFault(fmt.Errorf("statelog: copy this node's own snapshot to %s: %w", dest, err))
	}
	if err := out.Sync(); err != nil {
		return Fetched{}, ownFault(fmt.Errorf("statelog: write %s: %w", dest, err))
	}
	return Fetched{Bytes: n, SHA256: hex.EncodeToString(hash.Sum(nil))}, nil
}

// readFunc is an [io.Reader] in one func.
type readFunc func([]byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }
