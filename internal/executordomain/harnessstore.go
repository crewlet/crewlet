package executordomain

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/secrets"
)

// A HARNESS FILE'S CONTENT, WHERE ITS RECORD HAD NO ROOM FOR IT: one sealed
// object per file written, under the keyring as a session is (package doc,
// "Sealed, bounded, and gone with the conversation"), its associated data
// binding it to the seat, the harness, the object's key and the path
// ([HarnessAAD]), so it opens only under the row that names it.

// HarnessFileReferences is the table whose rows keep harness files' objects
// alive: the declaration internal/objstore/references collects.
//
// REQUIRED, for [SessionObjectReferences]' reason: a harness's memory, skill
// or instruction file is what its seat learned, which nothing builds again.
// Only a harness record names one ([applyHarness]); it goes when a later
// record rewrites or removes its file, or with the seat.
var HarnessFileReferences = objstore.ReferenceTable{
	Domain: Domain{}.Name(), Table: "executor_harness_files",
	Key: "object", Hash: "object_hash", Size: "object_size",
	Owner:    []string{"agent_handle", "harness", "path"},
	Standing: objstore.Required,
	Log:      Domain{}.Stream().Name,
	Deferred: Domain{}.DeferredTable(),
	Records:  harnessRecordReferences,
}

// harnessRecordReferences is [HarnessFileReferences]' Records: the
// executor_harness_files rows one harness record writes naming an object,
// answered whether or not the apply would admit it, as
// [sessionRecordReferences] answers a capture. A record this build cannot read
// is [objstore.ErrRecordUnreadable] where [mayWriteSessions] says it may write
// a row.
func harnessRecordReferences(payload []byte) ([]objstore.RecordReference, error) {
	env, err := DecodeEnvelope(payload)
	if err != nil {
		return nil, fmt.Errorf("executordomain: a record no build reads: %w", err)
	}
	if env.V > RecordVersion || !env.Subject.Kind.Valid() || !env.Op.Valid() {
		if !mayWriteSessions(env) {
			return nil, nil
		}
		return nil, fmt.Errorf("%w: the record on %s is version %d (this build reads %d) "+
			"of a kind or op this build may not know, and the scope its writer stated "+
			"reaches a seat's harness files", objstore.ErrRecordUnreadable, env.Subject, env.V,
			RecordVersion)
	}
	if env.Subject.Kind != KindHarness {
		return nil, nil
	}
	rec, err := Decode(payload)
	if err != nil {
		return nil, err
	}
	payloadValue, err := DecodeMutation(rec)
	if err != nil {
		return nil, err
	}
	p, ok := payloadValue.(HarnessFiles)
	if !ok {
		return nil, fmt.Errorf("executordomain: the harness record on %s carries a %T", env.Subject, payloadValue)
	}
	if rec.Subject != HarnessSubject(p.Handle, p.Harness) {
		return nil, nil
	}
	var out []objstore.RecordReference
	for _, put := range p.Put {
		if put.Inline() || !nameable(put.Object, put.ObjectHash) {
			continue
		}
		o, parseErr := parsedObject(put.Object, put.ObjectHash, put.ObjectSize)
		if parseErr != nil {
			return nil, fmt.Errorf("executordomain: %s's %s file %q: %w", p.Handle, p.Harness, put.Path, parseErr)
		}
		out = append(out, objstore.RecordReference{
			NamedBy: objstore.JoinOwner(p.Handle, p.Harness, put.Path), Object: o, Names: true,
		})
	}
	return out, nil
}

// HarnessAAD is the associated data a harness file's object is sealed under:
// the seat, the harness, the object's key and the file's path, last, since a
// path may hold a slash and nothing before it does.
func HarnessAAD(handle, harness string, key objstore.Key, path string) []byte {
	return []byte("executor-harness/" + handle + "/" + harness + "/" + key.String() + "/" + path)
}

// PutHarnessFile seals one harness file's content into a new object under a
// key it mints now and [HarnessAAD] names, and uploads it, answering what a
// record names it by. Content past [executorkeep.HarnessFileMaxBytes] is
// refused before it is sealed.
func (s *SessionStore) PutHarnessFile(ctx context.Context, handle, harness, path, content string) (
	executorkeep.SealedObject, error) {

	if err := checkHarnessFile(handle, harness, path); err != nil {
		return executorkeep.SealedObject{}, err
	}
	if len(content) > executorkeep.HarnessFileMaxBytes {
		return executorkeep.SealedObject{}, invalid("the file is %d bytes and the maximum is %d", len(content),
			executorkeep.HarnessFileMaxBytes)
	}
	key := s.objects.Mint()
	var sealed bytes.Buffer
	w, keyID, err := s.sealer.Seal(&sealed, HarnessAAD(handle, harness, key, path))
	if err != nil {
		return executorkeep.SealedObject{}, err
	}
	if _, err = io.WriteString(w, content); err == nil {
		err = w.Close()
	}
	if err != nil {
		return executorkeep.SealedObject{}, fmt.Errorf("executordomain: seal %s's %s file %q: %w", handle,
			harness, path, err)
	}
	object, err := s.objects.PutMinted(ctx, key, &sealed, executorkeep.HarnessSealedMaxBytes,
		objstore.PutMeta{ContentType: "application/octet-stream"})
	if err != nil {
		return executorkeep.SealedObject{}, fmt.Errorf("executordomain: upload %s's %s file %q: %w", handle,
			harness, path, err)
	}
	return executorkeep.SealedObject{Object: object, ContentKey: keyID}, nil
}

// HarnessFileSealed is the content key [SessionStore.PutHarnessFile] seals a text
// of size bytes under, and how many bytes its object is.
func (s *SessionStore) HarnessFileSealed(size int64) (contentKey string, sealed int64) {
	contentKey = s.sealer.ActiveKeyID()
	return contentKey, secrets.SealedStreamSize(size, contentKey)
}

// OpenHarnessFile reads a harness file's content back out of the object its
// row names, every chunk authenticated against [HarnessAAD] and the whole held
// to the row's digest. A file kept inline is answered as it is; an object
// gone, bytes that do not open or do not match are [ErrUnreadable].
func (s *SessionStore) OpenHarnessFile(ctx context.Context, f HarnessFile) (string, error) {
	if f.Binary {
		return "", invalid("%s's %s file %q is a store, which is never read as text: open it as one",
			f.Handle, f.Harness, f.Path)
	}
	if f.Inline {
		return f.Content, nil
	}
	fail := func(err error) error {
		if unreadableCause(err) {
			return fmt.Errorf("%w: %s's %s file %q: %w", ErrUnreadable, f.Handle, f.Harness, f.Path, err)
		}
		return err
	}
	body, err := s.openSealed(ctx, f.Object, f.Object.Size,
		HarnessAAD(f.Handle, f.Harness, f.Object.Key, f.Path), fail)
	if err != nil {
		return "", err
	}
	defer func() { _ = body.Close() }()
	plain, err := io.ReadAll(io.LimitReader(body, executorkeep.HarnessFileMaxBytes+1))
	switch {
	case err != nil:
		return "", err
	case int64(len(plain)) != f.Size || executorkeep.FileDigest(string(plain)) != f.Digest ||
		!utf8.Valid(plain):
		return "", fmt.Errorf("%w: %s's %s file %q is not the content its row names", ErrUnreadable,
			f.Handle, f.Harness, f.Path)
	}
	return string(plain), nil
}

// HoldsHarnessObject reports whether this node's object store holds anything
// under key, unread. An error is a store that did not say.
func (s *SessionStore) HoldsHarnessObject(ctx context.Context, key objstore.Key) (bool, error) {
	switch _, err := s.objects.Stat(ctx, key); {
	case errors.Is(err, objstore.ErrNotFound):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("executordomain: %w", err)
	}
	return true, nil
}

// PutHarnessStore seals a store's content, the size bytes r yields, into a
// new object as [SessionStore.PutHarnessFile] does, streamed: sealed as it
// uploads, never held whole. Content that is not size bytes of digest, or past
// [executorkeep.HarnessStoresMaxBytes], fails the upload, which stores nothing.
func (s *SessionStore) PutHarnessStore(ctx context.Context, handle, harness, path string, r io.Reader,
	size int64, digest string) (executorkeep.SealedObject, error) {

	if err := checkHarnessFile(handle, harness, path); err != nil {
		return executorkeep.SealedObject{}, err
	}
	if size < 0 || size > executorkeep.HarnessStoresMaxBytes {
		return executorkeep.SealedObject{}, invalid("the store is %d bytes and the maximum is %d", size,
			executorkeep.HarnessStoresMaxBytes)
	}
	key := s.objects.Mint()
	pr, pw := io.Pipe()
	var keyID string
	sealed := make(chan error, 1)
	go func() {
		sealed <- s.sealStore(pw, HarnessAAD(handle, harness, key, path), r, size, digest, &keyID)
	}()
	object, err := s.objects.PutMinted(ctx, key, pr, executorkeep.HarnessStoreSealedMaxBytes,
		objstore.PutMeta{ContentType: "application/octet-stream"})
	_ = pr.CloseWithError(errors.Join(err, io.ErrClosedPipe)) // a sealer the upload left is unblocked
	if sealErr := <-sealed; err == nil {
		err = sealErr
	}
	if err != nil {
		return executorkeep.SealedObject{}, fmt.Errorf("executordomain: upload %s's %s store %q: %w", handle,
			harness, path, err)
	}
	return executorkeep.SealedObject{Object: object, ContentKey: keyID}, nil
}

// sealStore seals the size bytes of r into w under aad, its key id into keyID,
// and closes w with what went wrong: bytes that are not size of digest among
// it, so the upload reading w fails rather than store them.
func (s *SessionStore) sealStore(w *io.PipeWriter, aad []byte, r io.Reader, size int64, digest string,
	keyID *string) error {
	seal, id, err := s.sealer.Seal(w, aad)
	if err == nil {
		*keyID = id
		sum := sha256.New()
		var n int64
		n, err = io.Copy(io.MultiWriter(seal, sum), io.LimitReader(r, size+1))
		switch {
		case err != nil:
		case n != size || hex.EncodeToString(sum.Sum(nil)) != digest:
			err = fmt.Errorf("the store read is %d bytes not of its digest, where %d of %s were taken", n, size,
				digest)
		default:
			err = seal.Close()
		}
	}
	_ = w.CloseWithError(err)
	return err
}

// OpenHarnessStore opens a store's content out of the object its row names,
// streamed: every chunk authenticated against [HarnessAAD], and the whole held
// to the row's size and digest at its end, a read that does not match failing
// [ErrUnreadable] there, so its reader keeps nothing it wrote from it.
func (s *SessionStore) OpenHarnessStore(ctx context.Context, f HarnessFile) (io.ReadCloser, error) {
	if !f.Binary || f.Inline {
		return nil, invalid("%s's %s file %q is no store kept in an object", f.Handle, f.Harness, f.Path)
	}
	fail := func(err error) error {
		if unreadableCause(err) {
			return fmt.Errorf("%w: %s's %s store %q: %w", ErrUnreadable, f.Handle, f.Harness, f.Path, err)
		}
		return err
	}
	body, err := s.openSealed(ctx, f.Object, f.Object.Size,
		HarnessAAD(f.Handle, f.Harness, f.Object.Key, f.Path), fail)
	if err != nil {
		return nil, err
	}
	return &heldStore{f: f, body: body, sum: sha256.New()}, nil
}

// heldStore is a store's content as [SessionStore.OpenHarnessStore] reads it,
// held to its row's size and digest.
type heldStore struct {
	f    HarnessFile
	body io.ReadCloser
	sum  hash.Hash
	n    int64
}

func (h *heldStore) Read(p []byte) (int, error) {
	n, err := h.body.Read(p)
	h.n += int64(n)
	h.sum.Write(p[:n])
	if h.n > h.f.Size || (errors.Is(err, io.EOF) && (h.n != h.f.Size ||
		hex.EncodeToString(h.sum.Sum(nil)) != h.f.Digest)) {
		return n, fmt.Errorf("%w: %s's %s store %q is not the content its row names", ErrUnreadable,
			h.f.Handle, h.f.Harness, h.f.Path)
	}
	return n, err
}

func (h *heldStore) Close() error { return h.body.Close() }

// checkHarnessFile refuses a seat, harness or path no row can hold.
func checkHarnessFile(handle, harness, path string) error {
	if err := checkHarness(handle, harness); err != nil {
		return err
	}
	if !executorkeep.ValidHarnessPath(path) {
		return invalid("%q is not a harness file's path: relative, clean, at most %d bytes of UTF-8 "+
			"with no control character", path, executorkeep.HarnessPathMaxBytes)
	}
	return nil
}

// checkHarness refuses a seat or a harness no subject can name.
func checkHarness(handle, harness string) error {
	if err := checkSeat(handle, ""); err != nil {
		return err
	}
	if !executorkeep.ValidHarness(harness) {
		return invalid("%q is not a harness's name: lowercase letters, digits and inner dashes, at most %d "+
			"bytes", harness, executorkeep.HarnessMaxBytes)
	}
	return nil
}
