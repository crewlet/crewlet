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
	"maps"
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
	// retired is the logs [compatible] found this build has retired.
	retired []string
}

// Dir is the backup directory.
func (v Verified) Dir() string { return v.dir }

// Manifest is what the backup holds.
func (v Verified) Manifest() Manifest { return v.manifest }

// Retired is every state log the backup places that this build has retired, in
// order. A restore needs none of them and puts none of their streams back.
func (v Verified) Retired() []string { return v.retired }

// Streams is every stream snapshot a restore puts back: the backup's, less the
// [Verified.Retired] logs'.
func (v Verified) Streams() []StreamArtifact {
	return slices.DeleteFunc(slices.Clone(v.manifest.Streams), func(s StreamArtifact) bool {
		return slices.Contains(v.retired, s.Name)
	})
}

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
	retired, err := compatible(m, logs)
	if err != nil {
		return Verified{}, err
	}
	for _, stream := range retired {
		progress.Say("leaving out %s: this build has retired that state log", stream)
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
	return Verified{dir: dir, manifest: m, retired: retired}, nil
}

// ReadManifest is dir's manifest, decoded strictly as [Verify] reads it, for a
// caller checking what the backup asks of its target before every byte is
// hashed. It verifies nothing else.
func ReadManifest(dir string) (Manifest, error) { return readManifest(dir) }

// readManifest decodes dir's manifest STRICTLY: a field this build does not
// know is a newer build's, describing something this one would leave behind.
func readManifest(dir string) (Manifest, error) {
	body, err := readIn(dir, ManifestName)
	if errors.Is(err, os.ErrNotExist) {
		return Manifest{}, fmt.Errorf("%w: %s holds no %s, so it is not a finished backup "+
			"(a backup writes its manifest last); name the directory of a finished one",
			ErrUnverified, dir, ManifestName)
	}
	if err != nil {
		return Manifest{}, fmt.Errorf("restore: read %s: %w", filepath.Join(dir, ManifestName), err)
	}
	return parseManifest(filepath.Join(dir, ManifestName), body)
}

// parseManifest is [readManifest] of the bytes found at where.
func parseManifest(where string, body []byte) (Manifest, error) {
	var loose Manifest
	if err := json.Unmarshal(body, &loose); err != nil {
		return Manifest{}, fmt.Errorf("%w: %s is not a manifest: %w", ErrUnverified, where, err)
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

// readIn reads a whole file of the backup through [openIn].
func readIn(dir, rel string) ([]byte, error) {
	f, err := os.OpenInRoot(dir, rel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if info, statErr := f.Stat(); statErr != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", ErrUnverified, filepath.Join(dir, rel))
	}
	return io.ReadAll(f)
}

// versionOf names the build that took m, for a person reading a refusal.
func versionOf(m Manifest) string {
	if m.EngineVersion == "" {
		return "of no recorded version"
	}
	return m.EngineVersion
}

// compatible refuses a newer build's backup, by a schema version or a state log
// this build does not know, and answers the logs m places that this build has
// retired. An OLDER backup passes: the engine migrates its copies forward at
// boot and creates a log it registers and the backup lacks.
//
// WHICH OF THE TWO an unregistered log is, the replicated copy's schema says. A
// log is retired by a migration that deletes its checkpoint (left behind, it
// would refuse every later backup, [Service.placed]), so a backup that places
// one lacks that migration, and a newer build's lacks none this build carries.
func compatible(m Manifest, logs []string) ([]string, error) {
	behind := false
	for _, st := range m.Stores {
		if !st.Estate.Valid() {
			return nil, fmt.Errorf("%w: the manifest names a store copy of estate %q; this build's "+
				"estates are %s. It was written by engine %s", ErrIncompatible, st.Estate,
				words.And(store.Estates), versionOf(m))
		}
		known, err := store.KnownMigrations(st.Estate)
		if err != nil {
			return nil, fmt.Errorf("restore: %w", err)
		}
		if foreign := without(st.Migrations, known); len(foreign) > 0 {
			return nil, fmt.Errorf("%w: its %s store copy is at schema %s, which this build does not "+
				"carry; it was taken by engine %s, so restore it with that build or a newer one",
				ErrIncompatible, st.Estate, words.And(foreign), versionOf(m))
		}
		if st.Estate == store.EstateReplicated {
			behind = len(without(known, st.Migrations)) > 0
		}
	}
	unregistered := without(slices.Sorted(maps.Keys(m.Domains)), logs)
	if len(unregistered) > 0 && !behind {
		return nil, fmt.Errorf("%w: it holds a position on the state log(s) %s, which this build "+
			"does not register; it was taken by engine %s, so restore it with that build "+
			"or a newer one", ErrIncompatible, words.And(unregistered), versionOf(m))
	}
	return unregistered, nil
}

// without is each of names that is not in known, in names' order.
func without(names, known []string) []string {
	var out []string
	for _, name := range names {
		if !slices.Contains(known, name) {
			out = append(out, name)
		}
	}
	return out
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
	index := filepath.Join(o.Dir, ObjectIndexName)
	f, _, err := openIn(dir, index)
	if err != nil {
		return err
	}
	_, digest, err := hashFile(ctx, f)
	_ = f.Close()
	if err != nil {
		return fmt.Errorf("restore: read %s: %w", index, err)
	}
	if digest != o.IndexSHA256 {
		return fmt.Errorf("%w: %s has SHA-256 %s and the backup recorded %s", ErrUnverified,
			filepath.Join(dir, index), digest, o.IndexSHA256)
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
			ErrUnverified, filepath.Join(dir, index), count.Load(), sizeWords(total.Load()), o.Objects,
			sizeWords(o.Bytes))
	}
	progress.Say("verified %d objects: %s", o.Objects, sizeWords(o.Bytes))
	return nil
}

// indexEntry is one line of [ObjectIndexName]: an object's key and name in the
// bucket, its file in the backup, and the digest it was carried at.
type indexEntry struct {
	key  objstore.Key
	name string
	dir  string
	rel  string
	hash objstore.Hash
}

// verify reads the object's file whole and answers its size, or
// [ErrUnverified] when its digest is not the indexed one.
func (e indexEntry) verify(ctx context.Context) (int64, error) {
	f, _, err := openIn(e.dir, e.rel)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	n, got, err := hashFile(ctx, f)
	if err != nil {
		return 0, fmt.Errorf("restore: read the object %s: %w", e.name, err)
	}
	if objstore.Hash(got) != e.hash {
		return 0, fmt.Errorf("%w: the object %s has SHA-256 %s and the backup carried it at %s",
			ErrUnverified, filepath.Join(e.dir, e.rel), got, e.hash)
	}
	return n, nil
}

// eachObject calls fn for every object the index lists, [restoreConcurrency]
// at once, stopping at the first error.
func eachObject(ctx context.Context, dir string, o *ObjectArtifact,
	fn func(context.Context, indexEntry) error) error {
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(restoreConcurrency)
	err := eachLine(gctx, dir, o, func(e indexEntry) {
		g.Go(func() error { return fn(gctx, e) })
	})
	// THE FIRST CALL THAT FAILED, whose end is all the reading saw.
	if failed := g.Wait(); failed != nil {
		return failed
	}
	return err
}

// eachLine calls fn for every object the index lists, in its order, until ctx ends.
func eachLine(ctx context.Context, dir string, o *ObjectArtifact, fn func(indexEntry)) error {
	index := filepath.Join(o.Dir, ObjectIndexName)
	f, _, err := openIn(dir, index)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	lines := bufio.NewScanner(f)
	for lines.Scan() && ctx.Err() == nil {
		e, err := parseIndexLine(dir, o.Dir, lines.Text())
		if err != nil {
			return err
		}
		fn(e)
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
	key, keyErr := objstore.KeyOfName(name)
	if !ok || hashErr != nil || keyErr != nil {
		return indexEntry{}, fmt.Errorf("%w: %s has the line %q, which names no object",
			ErrUnverified, ObjectIndexName, line)
	}
	return indexEntry{key: key, name: name, dir: dir, rel: filepath.Join(objectsDir, filepath.FromSlash(name)),
		hash: hash}, nil
}

// openIn opens rel inside the backup dir through [os.Root], so neither a path
// leaving it nor a link out of it reads a file elsewhere (the manifest is a file
// anybody may have edited), and refuses anything but a regular file.
func openIn(dir, rel string) (*os.File, os.FileInfo, error) {
	if rel == "" || !filepath.IsLocal(rel) {
		return nil, nil, fmt.Errorf("%w: the manifest names %q, which is not a file inside the backup",
			ErrUnverified, rel)
	}
	f, err := os.OpenInRoot(dir, rel)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrUnverified, err)
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file", filepath.Join(dir, rel))
	}
	if err != nil {
		_ = f.Close()
		return nil, nil, fmt.Errorf("%w: %w", ErrUnverified, err)
	}
	return f, info, nil
}

// hashFile reads f to its end and answers its size and SHA-256.
func hashFile(ctx context.Context, f *os.File) (int64, string, error) {
	sum := sha256.New()
	n, err := io.Copy(sum, objstore.ContextReader(ctx, f))
	return n, hex.EncodeToString(sum.Sum(nil)), err
}

// verifyFile checks one file of the backup against its recorded size and digest.
func verifyFile(ctx context.Context, dir, rel string, size int64, digest string) error {
	f, info, err := openIn(dir, rel)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	path := filepath.Join(dir, rel)
	if info.Size() != size {
		return fmt.Errorf("%w: %s is %d bytes and the backup recorded %d", ErrUnverified,
			path, info.Size(), size)
	}
	_, got, err := hashFile(ctx, f)
	if err != nil {
		return fmt.Errorf("restore: read %s: %w", path, err)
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
	src, _, err := openIn(v.dir, st.File)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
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
			"recorded %s", ErrUnverified, filepath.Join(v.dir, st.File), digest, st.SHA256)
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

// copyFile copies in to a new file dst, synced, and answers the SHA-256 of
// the bytes it wrote.
func copyFile(ctx context.Context, in *os.File, dst string) (string, error) {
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
		return "", fmt.Errorf("restore: copy %s to %s: %w", in.Name(), dst, err)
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
		f, info, err := openIn(e.dir, e.rel)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		have, err := target.Stat(ctx, e.name)
		switch {
		case err == nil && have.Size == info.Size():
			held.Add(1)
			return nil
		case err != nil && !errors.Is(err, objstore.ErrNotFound):
			return fmt.Errorf("restore: ask the object store about %s: %w", e.name, err)
		}
		body := &digestReader{r: f, size: info.Size(), sum: sha256.New(), want: e.hash,
			name: filepath.Join(e.dir, e.rel)}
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
	size int64
	sum  hash.Hash
	want objstore.Hash
	name string
}

// Most is the file's size, so its put takes a buffer of that size
// (objstore.MostOf); a file that grew since is refused by its put.
func (d *digestReader) Most() (int64, bool) { return d.size, true }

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
