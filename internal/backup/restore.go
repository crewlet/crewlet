package backup

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"

	"golang.org/x/sync/errgroup"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/words"
)

// ErrUnverified refuses a backup whose files are not the ones its manifest
// describes: no manifest (an unfinished run), a file missing, or one whose size
// or SHA-256 differs from what the backup recorded. Nothing is restored.
var ErrUnverified = errors.New("restore: the backup does not verify")

// ErrIncompatible refuses a backup a newer build wrote: its manifest carries a
// field, a store copy a schema version, or a state log this build does not
// know. Restore it with the build that took it or a newer one.
var ErrIncompatible = errors.New("restore: this build cannot restore the backup")

// Progress receives one line per step a restore finishes, for a person
// watching it. Nil reports nothing.
type Progress func(line string)

// Say reports one line, formatted as fmt.Sprintf does.
func (p Progress) Say(format string, args ...any) {
	if p != nil {
		p(fmt.Sprintf(format, args...))
	}
}

// Verified is a backup directory whose every file matched its manifest when
// [Verify] read it, and whose contents this build can restore. Each restore
// step is a method, so nothing restores a backup that was not verified.
type Verified struct {
	dir      string
	manifest Manifest
}

// Dir is the backup directory.
func (v Verified) Dir() string { return v.dir }

// Manifest is what the backup holds.
func (v Verified) Manifest() Manifest { return v.manifest }

// restoreConcurrency is how many objects a restore verifies or writes at once.
// Thirty-two, the backup's own depth ([backupFetchConcurrency]) for the same
// reason: a bucket's put is bound by its first-byte latency, not the link.
const restoreConcurrency = backupFetchConcurrency

// Verify reads the backup in dir and refuses it unless every file is the one
// its manifest recorded ([ErrUnverified]) and this build can restore it
// ([ErrIncompatible]). logs is every state log this build registers.
//
// It reads every byte (each store copy, snapshot and object is hashed) and
// writes nothing, so it is also the dry run.
func Verify(ctx context.Context, dir string, logs []string, progress Progress) (Verified, error) {
	m, err := readManifest(dir)
	if err != nil {
		return Verified{}, err
	}
	progress.Say("read %s: taken %s on %s by engine %s", ManifestName,
		m.TakenAt.Format("2006-01-02T15:04:05Z07:00"), m.NodeID, versionOf(m))
	if err := compatible(m, logs); err != nil {
		return Verified{}, err
	}
	if err := verifyStores(ctx, dir, m, progress); err != nil {
		return Verified{}, err
	}
	if err := verifyStreams(ctx, dir, m, progress); err != nil {
		return Verified{}, err
	}
	if err := verifyObjects(ctx, dir, m, progress); err != nil {
		return Verified{}, err
	}
	return Verified{dir: dir, manifest: m}, nil
}

// readManifest decodes dir's manifest STRICTLY: a field this build does not
// know is a newer build's, describing something this one would leave behind.
func readManifest(dir string) (Manifest, error) {
	body, err := os.ReadFile(filepath.Join(dir, ManifestName))
	if errors.Is(err, os.ErrNotExist) {
		return Manifest{}, fmt.Errorf("%w: %s holds no %s, so it is not a finished backup "+
			"(a backup writes its manifest last); name the directory of a finished one",
			ErrUnverified, dir, ManifestName)
	}
	if err != nil {
		return Manifest{}, fmt.Errorf("restore: read %s: %w", filepath.Join(dir, ManifestName), err)
	}
	var loose Manifest
	if err := json.Unmarshal(body, &loose); err != nil {
		return Manifest{}, fmt.Errorf("%w: %s is not a manifest: %w", ErrUnverified,
			filepath.Join(dir, ManifestName), err)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var m Manifest
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, fmt.Errorf("%w: %s records something this build does not know "+
			"(%w); it was written by engine %s, so restore it with that build or a newer one",
			ErrIncompatible, ManifestName, err, versionOf(loose))
	}
	return m, nil
}

// versionOf names the build that took m, for a person reading a refusal.
func versionOf(m Manifest) string {
	if m.EngineVersion == "" {
		return "of no recorded version"
	}
	return m.EngineVersion
}

// compatible refuses a backup carrying a schema version or a state log this
// build does not. An OLDER backup passes: the engine migrates its copies
// forward at boot and creates a log it registers and the backup lacks.
func compatible(m Manifest, logs []string) error {
	for _, st := range m.Stores {
		if !st.Estate.Valid() {
			return fmt.Errorf("%w: the manifest names a store copy of estate %q; this build's "+
				"estates are %s. It was written by engine %s", ErrIncompatible, st.Estate,
				words.And(store.Estates), versionOf(m))
		}
		known, err := store.KnownMigrations(st.Estate)
		if err != nil {
			return fmt.Errorf("restore: %w", err)
		}
		var foreign []string
		for _, v := range st.Migrations {
			if !slices.Contains(known, v) {
				foreign = append(foreign, v)
			}
		}
		if len(foreign) > 0 {
			return fmt.Errorf("%w: its %s store copy is at schema %s, which this build does not "+
				"carry; it was taken by engine %s, so restore it with that build or a newer one",
				ErrIncompatible, st.Estate, words.And(foreign), versionOf(m))
		}
	}
	for domain := range m.Domains {
		if !slices.Contains(logs, domain) {
			return fmt.Errorf("%w: it holds a position on the state log %s, which this build "+
				"does not register; it was taken by engine %s, so restore it with that build "+
				"or a newer one", ErrIncompatible, domain, versionOf(m))
		}
	}
	return nil
}

// verifyStores checks both store copies a data node's backup carries.
func verifyStores(ctx context.Context, dir string, m Manifest, progress Progress) error {
	seen := map[store.Estate]bool{}
	for _, st := range m.Stores {
		if seen[st.Estate] {
			return fmt.Errorf("%w: the manifest names two copies of the %s store", ErrUnverified, st.Estate)
		}
		seen[st.Estate] = true
		if err := verifyFile(ctx, dir, st.File, st.Bytes, st.SHA256); err != nil {
			return err
		}
		progress.Say("verified store (%s) %s: %s, %d migrations", st.Estate, st.File,
			sizeWords(st.Bytes), len(st.Migrations))
	}
	for _, estate := range store.Estates {
		if !seen[estate] {
			return fmt.Errorf("%w: the manifest names no copy of the %s store, and a restore "+
				"needs both of a data node's databases from one backup", ErrUnverified, estate)
		}
	}
	if len(m.Domains) == 0 {
		return fmt.Errorf("%w: the manifest names no position on any state log, so a "+
			"restore has no sequence to replay each log from", ErrUnverified)
	}
	return nil
}

// verifyStreams checks every stream snapshot against its recorded digest.
func verifyStreams(ctx context.Context, dir string, m Manifest, progress Progress) error {
	seen := map[string]bool{}
	for _, s := range m.Streams {
		if s.Name == "" || seen[s.Name] {
			return fmt.Errorf("%w: the manifest names the stream %q twice or not at all",
				ErrUnverified, s.Name)
		}
		seen[s.Name] = true
		if s.SHA256 == "" {
			return fmt.Errorf("%w: the manifest records no digest for %s's snapshot", ErrUnverified, s.Name)
		}
		if len(s.Config) == 0 || len(s.State) == 0 {
			return fmt.Errorf("%w: the manifest records no configuration or state for %s, "+
				"which a restore hands back to the broker", ErrUnverified, s.Name)
		}
		if err := verifyFile(ctx, dir, s.File, s.Bytes, s.SHA256); err != nil {
			return err
		}
	}
	if len(m.Streams) > 0 {
		progress.Say("verified %d stream snapshots: %s", len(m.Streams), sizeWords(snapshotSize(m.Streams)))
	}
	return nil
}

// verifyObjects checks the objects a backup carries: on a stream, that the
// stream is among its snapshots; in a directory, every object against the
// index and the index against the manifest.
func verifyObjects(ctx context.Context, dir string, m Manifest, progress Progress) error {
	o := m.Objects
	switch {
	case o == nil:
		return nil
	case o.Stream != "":
		if !slices.ContainsFunc(m.Streams, func(s StreamArtifact) bool { return s.Name == o.Stream }) {
			return fmt.Errorf("%w: its files ride the stream %s, of which it holds no snapshot",
				ErrUnverified, o.Stream)
		}
		progress.Say("verified %d objects: they ride the %s snapshot", o.Objects, o.Stream)
		return nil
	case o.Dir == "":
		return fmt.Errorf("%w: the manifest's objects name neither a directory nor a stream", ErrUnverified)
	}
	index, err := inside(dir, filepath.Join(o.Dir, ObjectIndexName))
	if err != nil {
		return err
	}
	digest, err := store.FileDigest(ctx, index)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnverified, err)
	}
	if digest != o.IndexSHA256 {
		return fmt.Errorf("%w: %s has SHA-256 %s and the backup recorded %s", ErrUnverified,
			index, digest, o.IndexSHA256)
	}
	var count, total atomic.Int64
	err = eachObject(ctx, dir, o, func(ctx context.Context, e indexEntry) error {
		n, verifyErr := e.verify(ctx)
		if verifyErr != nil {
			return verifyErr
		}
		count.Add(1)
		total.Add(n)
		return nil
	})
	if err != nil {
		return err
	}
	if int(count.Load()) != o.Objects || total.Load() != o.Bytes {
		return fmt.Errorf("%w: %s lists %d objects of %s and the manifest records %d of %s",
			ErrUnverified, index, count.Load(), sizeWords(total.Load()), o.Objects, sizeWords(o.Bytes))
	}
	progress.Say("verified %d objects: %s", o.Objects, sizeWords(o.Bytes))
	return nil
}

// indexEntry is one line of [ObjectIndexName]: an object's name in the bucket,
// its file in the backup, and the digest it was carried at.
type indexEntry struct {
	name string
	path string
	hash objstore.Hash
}

// verify reads the object's file whole and answers its size, or
// [ErrUnverified] when its digest is not the indexed one.
func (e indexEntry) verify(ctx context.Context) (int64, error) {
	f, err := os.Open(e.path)
	if err != nil {
		return 0, fmt.Errorf("%w: the object %s: %w", ErrUnverified, e.name, err)
	}
	defer func() { _ = f.Close() }()
	sum := sha256.New()
	n, err := io.Copy(sum, objstore.ContextReader(ctx, f))
	if err != nil {
		return 0, fmt.Errorf("restore: read the object %s: %w", e.path, err)
	}
	if got := objstore.Hash(hex.EncodeToString(sum.Sum(nil))); got != e.hash {
		return 0, fmt.Errorf("%w: the object %s has SHA-256 %s and the backup carried it at %s",
			ErrUnverified, e.path, got, e.hash)
	}
	return n, nil
}

// eachObject calls fn for every object the index lists, [restoreConcurrency]
// at once, stopping at the first error.
func eachObject(ctx context.Context, dir string, o *ObjectArtifact,
	fn func(context.Context, indexEntry) error) error {
	index, err := inside(dir, filepath.Join(o.Dir, ObjectIndexName))
	if err != nil {
		return err
	}
	f, err := os.Open(index)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnverified, err)
	}
	defer func() { _ = f.Close() }()
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(restoreConcurrency)
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		e, err := parseIndexLine(dir, o.Dir, lines.Text())
		if err != nil {
			_ = g.Wait()
			return err
		}
		if gctx.Err() != nil {
			break
		}
		g.Go(func() error { return fn(gctx, e) })
	}
	if err := g.Wait(); err != nil {
		return err
	}
	if err := lines.Err(); err != nil {
		return fmt.Errorf("restore: read %s: %w", index, err)
	}
	return ctx.Err()
}

// parseIndexLine reads one `<sha256>  files/<key>` line.
func parseIndexLine(dir, objectsDir, line string) (indexEntry, error) {
	digest, name, ok := strings.Cut(line, "  ")
	hash, hashErr := objstore.ParseHash(digest)
	_, keyErr := objstore.KeyOfName(name)
	if !ok || hashErr != nil || keyErr != nil {
		return indexEntry{}, fmt.Errorf("%w: %s has the line %q, which names no object",
			ErrUnverified, ObjectIndexName, line)
	}
	path, err := inside(dir, filepath.Join(objectsDir, filepath.FromSlash(name)))
	if err != nil {
		return indexEntry{}, err
	}
	return indexEntry{name: name, path: path, hash: hash}, nil
}

// inside joins rel to dir, refusing a path that leaves it: the manifest is a
// file anybody may have edited, and a restore reads only the backup.
func inside(dir, rel string) (string, error) {
	if rel == "" || filepath.IsAbs(rel) || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("%w: the manifest names %q, which is not a file inside the backup",
			ErrUnverified, rel)
	}
	return filepath.Join(dir, rel), nil
}

// verifyFile checks one file of the backup against its recorded size and digest.
func verifyFile(ctx context.Context, dir, rel string, size int64, digest string) error {
	path, err := inside(dir, rel)
	if err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnverified, err)
	}
	if info.Size() != size {
		return fmt.Errorf("%w: %s is %d bytes and the backup recorded %d", ErrUnverified,
			path, info.Size(), size)
	}
	got, err := store.FileDigest(ctx, path)
	if err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	if got != digest {
		return fmt.Errorf("%w: %s has SHA-256 %s and the backup recorded %s", ErrUnverified,
			path, got, digest)
	}
	return nil
}

// sizeWords is n as a person reads a size.
func sizeWords(n int64) string { return objstore.SizeWords(n) }

// PlaceStores puts the backup's two store copies at the node's paths: each is
// copied beside its destination, checked again against its digest, opened and
// integrity-checked, then renamed over whatever is there with no stale -wal
// left beside it ([store.AdoptFile]). The caller holds both paths' locks.
func (v Verified) PlaceStores(ctx context.Context, nodePath, replicatedPath string, progress Progress) error {
	for _, st := range v.manifest.Stores {
		live := nodePath
		if st.Estate == store.EstateReplicated {
			live = replicatedPath
		}
		if err := v.placeStore(ctx, st, live); err != nil {
			return err
		}
		progress.Say("restored store (%s) to %s", st.Estate, live)
	}
	return nil
}

// placeStore stages and adopts one store copy at live.
func (v Verified) placeStore(ctx context.Context, st StoreArtifact, live string) error {
	if err := os.MkdirAll(filepath.Dir(live), 0o700); err != nil {
		return fmt.Errorf("restore: create the directory of %s: %w", live, err)
	}
	staged := live + ".restoring"
	err := v.stage(ctx, st, staged)
	if err == nil {
		err = store.AdoptFile(ctx, live, staged)
	}
	if err != nil {
		_ = store.RemoveCopy(staged)
		return fmt.Errorf("restore: the %s store: %w", st.Estate, err)
	}
	return nil
}

// stage copies one store copy to staged, checks it against its digest again,
// then opens and integrity-checks it at the schema the manifest records.
func (v Verified) stage(ctx context.Context, st StoreArtifact, staged string) error {
	src, err := inside(v.dir, st.File)
	if err != nil {
		return err
	}
	// A crashed attempt's staged copy, with any sidecar an open left.
	if err = store.RemoveCopy(staged); err != nil {
		return fmt.Errorf("restore: clear %s: %w", staged, err)
	}
	digest, err := copyFile(ctx, src, staged)
	if err != nil {
		return err
	}
	if digest != st.SHA256 {
		return fmt.Errorf("%w: %s read as SHA-256 %s while it was copied, and the backup "+
			"recorded %s", ErrUnverified, src, digest, st.SHA256)
	}
	if err := store.VerifyCopy(ctx, staged, st.Migrations); err != nil {
		return fmt.Errorf("%w: %w", ErrUnverified, err)
	}
	return nil
}

// OpenStores restores each store copy into scratch, a directory of the
// caller's, opens and integrity-checks it there, and removes it: the proof a
// restore would open what the backup holds, without touching any node.
func (v Verified) OpenStores(ctx context.Context, scratch string, progress Progress) error {
	for _, st := range v.manifest.Stores {
		staged := filepath.Join(scratch, filepath.Base(st.File))
		err := v.stage(ctx, st, staged)
		if rmErr := store.RemoveCopy(staged); err == nil && rmErr != nil {
			err = fmt.Errorf("restore: remove %s: %w", staged, rmErr)
		}
		if err != nil {
			return fmt.Errorf("restore: the %s store: %w", st.Estate, err)
		}
		progress.Say("opened store (%s): integrity checked, %d migrations", st.Estate, len(st.Migrations))
	}
	return nil
}

// copyFile copies src to a new file dst, synced, and answers the SHA-256 of
// the bytes it wrote.
func copyFile(ctx context.Context, src, dst string) (string, error) {
	in, err := os.Open(src)
	if err != nil {
		return "", fmt.Errorf("restore: open %s: %w", src, err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", fmt.Errorf("restore: create %s: %w", dst, err)
	}
	sum := sha256.New()
	_, err = io.Copy(io.MultiWriter(out, sum), objstore.ContextReader(ctx, in))
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", fmt.Errorf("restore: copy %s to %s: %w", src, dst, err)
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// ObjectsRestored is what [Verified.RestoreObjects] did.
type ObjectsRestored struct {
	// Put is how many objects it wrote to the store, Held how many the store
	// already held at their size (a key never names other bytes).
	Put, Held int
}

// RestoreObjects writes every object the backup's directory carries into
// target under its own name, skipping one the store already holds at its size.
// Each put reads the file through its indexed digest, so a file that changed
// since [Verify] fails its put and the store keeps nothing of it. A backup
// whose objects ride a stream has nothing to write here.
func (v Verified) RestoreObjects(ctx context.Context, target objstore.Backend, progress Progress) (ObjectsRestored, error) {
	o := v.manifest.Objects
	if o == nil || o.Dir == "" {
		return ObjectsRestored{}, nil
	}
	var put, held atomic.Int64
	err := eachObject(ctx, v.dir, o, func(ctx context.Context, e indexEntry) error {
		info, err := os.Stat(e.path)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrUnverified, err)
		}
		have, err := target.Stat(ctx, e.name)
		switch {
		case err == nil && have.Size == info.Size():
			held.Add(1)
			return nil
		case err != nil && !errors.Is(err, objstore.ErrNotFound):
			return fmt.Errorf("restore: ask the object store about %s: %w", e.name, err)
		}
		f, err := os.Open(e.path)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrUnverified, err)
		}
		defer func() { _ = f.Close() }()
		body := &digestReader{r: f, sum: sha256.New(), want: e.hash, name: e.path}
		if err := target.Put(ctx, e.name, body, objstore.PutMeta{}); err != nil {
			return fmt.Errorf("restore: put %s into the object store: %w", e.name, err)
		}
		put.Add(1)
		return nil
	})
	done := ObjectsRestored{Put: int(put.Load()), Held: int(held.Load())}
	if err != nil {
		return done, err
	}
	progress.Say("restored %d objects into the object store (%d written, %d already there)",
		done.Put+done.Held, done.Put, done.Held)
	return done, nil
}

// digestReader is r, failing at its end unless what it yielded hashes to want,
// so a put of the wrong bytes fails and stores nothing ([objstore.Backend]).
type digestReader struct {
	r    io.Reader
	sum  hash.Hash
	want objstore.Hash
	name string
}

func (d *digestReader) Read(p []byte) (int, error) {
	n, err := d.r.Read(p)
	d.sum.Write(p[:n])
	if errors.Is(err, io.EOF) {
		if got := objstore.Hash(hex.EncodeToString(d.sum.Sum(nil))); got != d.want {
			return n, fmt.Errorf("%w: %s read as SHA-256 %s and the backup carried it at %s",
				ErrUnverified, d.name, got, d.want)
		}
	}
	return n, err
}
