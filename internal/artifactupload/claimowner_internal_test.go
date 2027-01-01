package artifactupload

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifacts/manifest"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
)

// landedAt answers every landed read with its version found.
type landedAt struct {
	Reads
	version artifactsdomain.Version
}

func (l landedAt) Landed(context.Context, artifacts.ID, string, statelog.Freshness) (artifactsdomain.Landed, error) {
	return artifactsdomain.Landed{Found: true, Version: l.version}, nil
}

// A RUN WHOSE CLAIM A RETRY TOOK WRITES NOTHING ON THE RECORD: the retry of
// its operation took the record up (its lease lapsed, or the store lost it),
// and every write the first run still makes (its files' reservation, their
// bytes stored, the undo of a refusal, a give-back the log's refusal binds,
// the close of a version it landed or one a landed read found) finds the
// record no longer its claim inside the compare-and-set and leaves it, and
// the object it stored, as the retry has them, answering an outcome it cannot
// establish; a landed read answers the version it found, the operation's own.
//
// Mutation: drop the claim check from recordFresh, markStored, undo or close,
// and the record is written past the retry's claim; or let landed answer its
// refused close, and a version the operation landed is answered 503.
func TestARunWhoseClaimARetryTookWritesNothing(t *testing.T) {
	t.Parallel()
	refusal := fmt.Errorf("%w: the head moved", ErrInvalid)
	unknown := fmt.Errorf("%w: no data node serves the read", coord.ErrUnavailable)
	answers := map[string]error{"the undo of an outcome nobody established": unknown,
		"the close a landed read answers": nil}
	for name, step := range map[string]func(ctx context.Context, first *run, stored file) error{
		"its files' reservation": func(ctx context.Context, first *run, stored file) error {
			more := stored
			more.Key, more.State = first.s.objects.Mint(), filePending
			return first.recordFresh(ctx, []file{more}, first.s.now())
		},
		"its files stored": func(ctx context.Context, first *run, stored file) error {
			return first.markStored(ctx, []file{stored})
		},
		"the undo of its refusal": func(ctx context.Context, first *run, _ file) error {
			return first.fail(ctx, refusal)
		},
		"the give-back of a refusal binding every attempt": func(ctx context.Context, first *run, _ file) error {
			return first.undo(ctx, refusal, true, true)
		},
		"the undo of an outcome nobody established": func(ctx context.Context, first *run, _ file) error {
			return first.undo(ctx, unknown, false, false)
		},
		"the close a landed read answers": func(ctx context.Context, first *run, stored file) error {
			e, err := manifest.NewEntry(stored.Path, stored.ContentType, stored.object(), false)
			if err != nil {
				return err
			}
			first.s.reads = landedAt{version: artifactsdomain.Version{Number: 2, VersionID: uuid.New(),
				Manifest: artifacts.Manifest{Files: []artifacts.Entry{e}}}}
			c := artifactsdomain.Call{OpKey: statelog.NewOpID(first.s.now(), "publish")}
			got, landed, err := first.s.landed(ctx, c, first, artifacts.IDFor("an artifact"),
				strings.Repeat("ab", 32))
			if err == nil && (!landed || got.Number != 2) {
				return fmt.Errorf("the landed read answered version %d, landed %t; want version 2",
					got.Number, landed)
			}
			return err
		},
		"the close of its version": func(ctx context.Context, first *run, stored file) error {
			e, err := manifest.NewEntry(stored.Path, stored.ContentType, stored.object(), false)
			if err != nil {
				return err
			}
			return first.close(ctx, artifactsdomain.Published{Number: 2, VersionID: uuid.New()},
				artifacts.Manifest{Files: []artifacts.Entry{e}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
			s := &Service{objects: bareObjects(t), leases: memory.New(), mono: time.Now, res: memory.NewFleet(),
				now:   func() time.Time { return now },
				fleet: fleettime.New(func() time.Time { return now }, nil)}
			body := []byte("notes")
			stored := file{Path: "notes.txt", ContentType: "text/plain; charset=utf-8",
				SHA256: objstore.HashOf(body), Size: int64(len(body)), Key: s.objects.Mint(),
				Transport: transportGenerated, State: fileStored}
			if _, err := s.objects.PutMinted(ctx, stored.Key, bytes.NewReader(body), stored.Size,
				objstore.PutMeta{ContentType: stored.ContentType}); err != nil {
				t.Fatal(err)
			}
			rec := &record{ID: uuid.NewString(), Principal: "ada", Purpose: purposePublish, Created: now,
				Expires: now.Add(time.Hour), State: stateFinalizing, FinalizeKey: "a-key\nasked",
				Claim: claimant{Run: "the first run", Epoch: 1}, Files: []file{stored}}
			if _, err := s.writeRecord(ctx, rec, 0); err != nil {
				t.Fatal(err)
			}
			first := &run{s: s, op: rec.FinalizeKey, claim: rec.Claim, stage: rec, staged: []objstore.Key{stored.Key},
				first: true}
			if _, err := s.updateRecord(ctx, rec.ID, func(r *record) error {
				r.offerStored()
				r.Claim = claimant{Run: "the retry", Epoch: 2}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			before, rev, err := s.res.UploadRecord(ctx, rec.ID)
			if err != nil {
				t.Fatal(err)
			}
			want, told := answers[name]
			switch err := step(ctx, first, stored); {
			case told && !errors.Is(err, want):
				t.Errorf("the run whose claim was taken answered %v, want %v", err, want)
			case !told && !errors.Is(err, ErrFinalizeLapsed):
				t.Errorf("the run whose claim was taken answered %v, want an outcome it cannot establish", err)
			}
			after, revAfter, err := s.res.UploadRecord(ctx, rec.ID)
			if err != nil {
				t.Fatal(err)
			}
			if revAfter != rev || !bytes.Equal(after, before) {
				t.Errorf("the run whose claim was taken wrote the record:\n%s\nthe retry had it:\n%s", after, before)
			}
			rc, err := s.objects.Open(ctx, stored.object())
			if err != nil {
				t.Fatalf("the object the first run stored: %v, want it stored for the retry", err)
			}
			_ = rc.Close()
		})
	}
}

// AN UNKEYED CLAIM KEEPS THE EPOCH FLOOR: a keyed run gave an upload back at
// its tenure, and a publish under no key, which holds no tenure of its own,
// claims it under the record's and gives it back there. A keyed run stalled
// under an older tenure is still refused by the epoch, not by its own clock
// alone, which a suspended host stops.
//
// Mutation: let an unkeyed claim write its own epoch, 0, and the floor drops.
func TestAnUnkeyedClaimKeepsTheEpochFloor(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Now().UTC()
	s := &Service{objects: bareObjects(t), leases: memory.New(), mono: time.Now, res: memory.NewFleet(),
		now:   func() time.Time { return now },
		fleet: fleettime.New(func() time.Time { return now }, nil)}
	id := artifacts.IDFor("an artifact")
	given := claimant{Epoch: 7}
	rec := &record{ID: uuid.NewString(), Principal: "ada", Purpose: purposePublish,
		Artifact: artifactString(id), Created: now, Expires: now.Add(time.Hour), State: stateOpen,
		Claim: given}
	if _, err := s.writeRecord(ctx, rec, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.openWindow(ctx, rec.ID, time.Hour); err != nil {
		t.Fatal(err)
	}
	r := &run{s: s, principal: "ada", id: id, claim: claimant{Run: "a run under no key"}}
	claimed, first, err := r.claimUpload(ctx, rec.ID, purposePublish)
	if err != nil || !first {
		t.Fatalf("premise: the unkeyed claim answered first %t, %v", first, err)
	}
	if want := (claimant{Run: r.claim.Run, Epoch: given.Epoch}); claimed.Claim != want || !r.holds(claimed) {
		t.Errorf("the unkeyed claim recorded %+v, held %t; want %+v", claimed.Claim, r.holds(claimed), want)
	}
	r.upload, r.stage, r.first = claimed, claimed, true
	refusal := fmt.Errorf("%w: the head moved", ErrInvalid)
	if err := r.undo(ctx, refusal, true, true); !errors.Is(err, refusal) {
		t.Fatalf("premise: the give-back answered %v", err)
	}
	back, _, err := s.readRecord(ctx, rec.ID)
	if err != nil || back == nil || back.State != stateOpen || back.Claim != given {
		t.Errorf("the unkeyed give-back left %+v, %v; want it open at %+v", back, err, given)
	}
}
