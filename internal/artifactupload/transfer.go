package artifactupload

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/crewlet/crewlet/internal/artifacts/manifest"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/objstore"
)

// Transfer is the engine-streamed leg: the bytes of one file of the caller's
// upload, put under the key its intent minted. The file is CLAIMED on its upload's record before a byte is read (one
// compare-and-set, so two nodes cannot both stream it), and the put is checked
// against the intent as it completes: another length or digest is deleted at
// once and the file may be sent again. A failed put gives the claim back. A
// stored file is refused ([ErrUploadConsumed]), so no key is put twice. A node
// dying mid-stream leaves its file claimed, since nothing says how much
// landed: it is sent in a new upload, the old hold covering the dead put.
// size is the length the caller was told, or -1; a known size other than the
// declared is refused before a byte is read. The put ends within the upload's
// window plus the file's pace, which the hold covers.
func (s *Service) Transfer(ctx context.Context, c artifactsdomain.Call, upload, path string,
	body io.Reader, size int64) error {

	err := s.transfer(ctx, c, upload, path, body, size)
	if err != nil && refused(err) {
		s.countRefusal(err)
	}
	return err
}

func (s *Service) transfer(ctx context.Context, c artifactsdomain.Call, upload, path string,
	body io.Reader, size int64) error {

	principal, err := principalOf(c)
	if err != nil {
		return err
	}
	if _, err := s.ownRecord(ctx, principal, upload); err != nil { //nolint:govet // shadow: scoped to this block; see .golangci.yml
		return err
	}
	p, err := manifest.CleanPath(path)
	if err != nil {
		return classify(err)
	}
	// THE WINDOW IS THE STORE'S: how long it has left, read once ahead of the
	// claim, which a window closing in between does not undo.
	left, err := s.windowLeft(ctx, upload)
	if err != nil {
		return err
	}
	var claimed file
	_, err = s.updateRecord(ctx, upload, func(r *record) error {
		switch {
		case r.State != stateOpen:
			return fmt.Errorf("%w: upload %s is claimed by a publish", ErrUploadConsumed, upload)
		}
		i := r.fileAt(p)
		if i < 0 {
			return fmt.Errorf("%w: upload %s declares no file %q", ErrInvalid, upload, p)
		}
		f := &r.Files[i]
		switch {
		case f.Transport != transportEngine:
			return fmt.Errorf("%w: %q of upload %s goes straight to the bucket on its signed URL",
				ErrInvalid, p, upload)
		case f.State == fileStreaming:
			return fmt.Errorf("%w: %q of upload %s is being transferred already", ErrUploadConsumed, p, upload)
		case f.State != filePending:
			return fmt.Errorf("%w: %q of upload %s has arrived already", ErrUploadConsumed, p, upload)
		case size >= 0 && size != f.Size:
			return &UploadMismatch{Path: p, Reason: fmt.Sprintf("the body is %d bytes and the upload "+
				"declared %d", size, f.Size)}
		}
		f.State = fileStreaming
		claimed = *f
		return nil
	})
	if err != nil {
		return err
	}

	want := claimed.object()
	// THE PUT ENDS NO LATER THAN ITS HOLD ASSUMED: the window, and the
	// file's own pace for a transfer begun at its end.
	putCtx, cancel := context.WithTimeout(ctx, left+objstore.PaceFor(claimed.Size))
	defer cancel()
	stored, err := s.objects.PutMinted(putCtx, claimed.Key, body, claimed.Size,
		objstore.PutMeta{ContentType: claimed.ContentType})
	next := fileStored
	var full *objstore.Full
	switch {
	case errors.Is(err, objstore.ErrTooLarge):
		next, err = filePending, &UploadMismatch{Path: p, Reason: fmt.Sprintf("the body is longer than "+
			"the %d bytes the upload declared", claimed.Size)}
	case errors.As(err, &full):
		// NO ROOM, which no retry makes ([StoreFull]): the claim is given
		// back, since nothing was stored, so the same file is sent again
		// once an operator has made room.
		next, err = filePending, &StoreFull{Path: p, Remedy: full.Remedy, Err: err}
	case err != nil:
		next = filePending
	case stored != want:
		// STORED, AND NOT WHAT WAS DECLARED: nothing can name these bytes,
		// and no other put of the key can be running (the claim), so they
		// go now rather than wait a day for the collector.
		next = filePending
		reason := fmt.Sprintf("the body hashes to %s over %d bytes and the upload declared %s over %d",
			stored.Hash, stored.Size, claimed.SHA256, claimed.Size)
		if derr := s.objects.Delete(context.WithoutCancel(ctx), claimed.Key); derr != nil {
			// THE CLAIM STAYS: a put that might find the bytes still there
			// would be a second put of the key.
			next = fileStreaming
			log.WarnContext(ctx, "artifact_upload_delete_failed", "upload", upload,
				"key", claimed.Key.String(), "error", derr.Error())
		}
		err = &UploadMismatch{Path: p, Reason: reason}
	}
	if next == fileStored {
		s.countBytes(stored.Size, "engine")
	}
	if _, uerr := s.updateRecord(context.WithoutCancel(ctx), upload, func(r *record) error {
		if i := r.fileAt(p); i >= 0 && r.Files[i].State == fileStreaming {
			r.Files[i].State = next
		}
		return nil
	}); uerr != nil {
		// THE CLAIM COULD NOT BE SETTLED: the file stays claimed, which
		// refuses a second transfer rather than allowing one beside bytes
		// whose state nobody recorded, and the upload's hold covers it
		// until it lapses.
		return errors.Join(err, fmt.Errorf("artifactupload: record the transfer of %q: %w", p, uerr))
	}
	return err
}
