package executordomain

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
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

// OpenHarnessFile reads a harness file's content back out of the object its
// row names, every chunk authenticated against [HarnessAAD] and the whole held
// to the row's digest. A file kept inline is answered as it is; an object
// gone, bytes that do not open or do not match are [ErrUnreadable].
func (s *SessionStore) OpenHarnessFile(ctx context.Context, f HarnessFile) (string, error) {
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
