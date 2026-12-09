package artifactupload

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifacts/manifest"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/objstore"
)

// A RUN WHOSE CLAIM A RETRY TOOK WRITES NOTHING ON THE RECORD: the retry of
// its operation took the record up (its lease lapsed, or the store lost it),
// and every write the first run still makes, its files' reservation, their
// bytes stored, the undo of a refusal and the close of a version it landed,
// finds the record no longer its claim inside the compare-and-set and leaves
// it, and the object it stored, as the retry has them. Each that answers
// answers an outcome the run cannot establish, the retry's to answer.
//
// Mutation: drop the claim check from recordFresh, markStored, fail or close,
// and the record is written past the retry's claim.
func TestARunWhoseClaimARetryTookWritesNothing(t *testing.T) {
	t.Parallel()
	refusal := fmt.Errorf("%w: the head moved", ErrInvalid)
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
		"the close of its version": func(ctx context.Context, first *run, stored file) error {
			e, err := manifest.NewEntry(stored.Path, stored.ContentType, stored.object(), false)
			if err != nil {
				return err
			}
			first.close(ctx, artifactsdomain.Published{Number: 2, VersionID: uuid.New()},
				artifacts.Manifest{Files: []artifacts.Entry{e}})
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
			s := &Service{objects: bareObjects(t), leases: memory.New(), res: memory.NewFleet(),
				now: func() time.Time { return now }}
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
				Claim: "the first run", Files: []file{stored}}
			if _, err := s.writeRecord(ctx, rec, 0); err != nil {
				t.Fatal(err)
			}
			first := &run{s: s, op: rec.FinalizeKey, claim: rec.Claim, stage: rec, staged: []objstore.Key{stored.Key},
				first: true}
			if _, err := s.updateRecord(ctx, rec.ID, func(r *record) error {
				takeOver(r, "the retry")
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			before, rev, err := s.res.UploadRecord(ctx, rec.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := step(ctx, first, stored); err != nil && !errors.Is(err, ErrFinalizeLapsed) ||
				err == nil && name != "the close of its version" {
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
