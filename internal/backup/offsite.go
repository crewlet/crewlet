package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/objstore"
)

// Bucket is where backups are copied off their node, as an object store's client
// reaches it (internal/objstore/s3obj).
type Bucket interface {
	Put(ctx context.Context, name string, r io.Reader, m objstore.PutMeta) error
	Get(ctx context.Context, name string, off, n int64) (io.ReadCloser, error)
	Delete(ctx context.Context, name string) error
	DeleteBatch(ctx context.Context, names []string) error
	List(ctx context.Context, visit func(objstore.Info) error) error
	ListRange(ctx context.Context, after, through string, visit func(objstore.Info) error) error
	Pending(ctx context.Context, visit func(objstore.Pending) error) error
	Abandon(ctx context.Context, p objstore.Pending) error
}

// pieceBytes is the most of a file one object holds. SIXTY-FOUR GIBIBYTES: under the
// seventy-eight one upload of the bucket's client can carry, whose parts stay the size
// the node's memory counts them at. Anything smaller is one object under its own name.
const pieceBytes = 64 << 30

// sendAtOnce and fetchAtOnce are how many of the company's files go to the bucket and
// come back at once. EIGHT there, beside a node at work, as many as the one upload's
// connections ([s3obj.Config.OneUpload]); and a restore's own depth back.
const (
	sendAtOnce  = 8
	fetchAtOnce = restoreConcurrency
)

// fetchTries is how often a read that moved nothing is asked again. FIVE: half a
// minute of an unreachable bucket, past which somebody should be told; one that moved
// starts the count again, so a link that breaks every gigabyte still ends.
const fetchTries = 5

// Offsite is one node's backups in a bucket, under a prefix that is that node's alone.
//
// `<name>/` is a backup's directory as the node has it, its manifest put last as it is
// written last: a name without one is no backup. `objects/files/<key>` holds each of
// the company's files once for all of them, where each directory on the node has it
// linked. So the two copied into one directory with the provider's own tool are what a
// restore reads, with no engine to fetch it.
//
// WHOLE FILES rather than a store of pieces only this package could put together: it
// is what somebody has left when everything else is gone.
type Offsite struct {
	bucket Bucket

	// piece is [pieceBytes], a field so a case can cut a file it can afford.
	piece int64
}

// NewOffsite is the backups under b, whose names begin where the node's prefix ends.
func NewOffsite(b Bucket) *Offsite { return &Offsite{bucket: b, piece: pieceBytes} }

// Copy is one backup in the bucket, or what a stop left of one.
type Copy struct {
	// Name is its directory's, and Finished whether its manifest is there.
	Name     string
	Finished bool

	// Bytes is what it holds but the company's files.
	Bytes int64

	// names is every object of it but the manifest.
	names []string
}

// copies gathers what a listing says of each, by where it is.
type copies map[string]*Copy

// add notes the object i as file of the copy at dir, named name.
func (c copies) add(dir, name, file string, i objstore.Info) {
	at := c[dir]
	if at == nil {
		at = &Copy{Name: name}
		c[dir] = at
	}
	at.Bytes += i.Size
	if file == ManifestName {
		at.Finished = true
		return
	}
	at.names = append(at.names, i.Name)
}

// Copies is what the bucket holds, by name.
func (o *Offsite) Copies(ctx context.Context) ([]Copy, error) {
	found := copies{}
	err := between(ctx, o.bucket, "", ObjectsDirName, func(i objstore.Info) error {
		if name, file, inside := strings.Cut(i.Name, "/"); inside {
			found.add(name, name, file, i)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("backup: list the copies in the bucket: %w", err)
	}
	out := make([]Copy, 0, len(found))
	for _, name := range slices.Sorted(maps.Keys(found)) {
		out = append(out, *found[name])
	}
	return out, nil
}

// Sent is a backup whose every file is in the bucket but the manifest that would make
// it one ([Offsite.Finish]).
type Sent struct {
	// Files and Bytes are what was sent, beside what was there already.
	Files int
	Bytes int64

	// Spare is each of the company's files in the bucket that this backup does not
	// hold, in order.
	Spare []objstore.Key

	name     string
	manifest []byte
}

// Send puts every file of the finished backup in dir into the bucket under name, which
// must sort before [ObjectsDirName], but for its manifest. What is there already is
// left as it is, an object being there only whole, so one a stop cut short goes on from
// where it was, and each of the company's files is sent once.
//
// EVERY BYTE IS CHECKED ON ITS WAY against what the backup recorded, so a file the disk
// has damaged since fails here ([ErrUnverified]) and is not in the bucket.
func (o *Offsite) Send(ctx context.Context, dir, name string) (Sent, error) {
	if name == "" || name >= ObjectsDirName || strings.Contains(name, "/") {
		return Sent{}, fmt.Errorf("backup: %q cannot name a copy in a bucket", name)
	}
	m, err := readManifest(dir)
	if err != nil {
		return Sent{}, err
	}
	out := Sent{name: name}
	if out.manifest, err = readIn(dir, ManifestName); err != nil {
		return Sent{}, fmt.Errorf("backup: read %s: %w", filepath.Join(dir, ManifestName), err)
	}
	there := map[string]int64{}
	if err = under(ctx, o.bucket, name+"/", func(i objstore.Info) error {
		there[i.Name] = i.Size
		return nil
	}); err != nil {
		return Sent{}, fmt.Errorf("backup: list the copy %s in the bucket: %w", name, err)
	}
	own := ownFiles(m)
	for i, f := range own {
		sent, err := o.sendFile(ctx, dir, name, f, there)
		if err != nil {
			return Sent{}, err
		}
		if sent > 0 {
			out.Files, out.Bytes = out.Files+1, out.Bytes+sent
		}
		// THE COMPANY'S FILES RIGHT BEHIND THEIR INDEX, which has been checked by
		// then, and before the databases: the next copy need not send them again,
		// whatever becomes of this one.
		if i == 0 {
			if err := o.sendObjects(ctx, dir, m.Objects, &out); err != nil {
				return Sent{}, err
			}
		}
	}
	return out, nil
}

// Finish puts the manifest that makes s a backup.
func (o *Offsite) Finish(ctx context.Context, s Sent) error {
	if err := o.put(ctx, path.Join(s.name, ManifestName), bytes.NewReader(s.manifest),
		objstore.PutMeta{ContentType: "application/json"}); err != nil {
		return fmt.Errorf("backup: put the manifest of %s into the bucket: %w", s.name, err)
	}
	return nil
}

// ownFile is one file of a backup that is not the company's: rel its path in the
// backup's directory, digest what the backup recorded of it, and size too, -1 where the
// manifest does not say.
type ownFile struct {
	rel    string
	size   int64
	digest string
}

// ownFiles is every file of a backup but the manifest and the company's, the index of
// those first where it has one.
func ownFiles(m Manifest) []ownFile {
	var out []ownFile
	if o := m.Objects; o != nil && o.Dir != "" {
		out = append(out, ownFile{rel: filepath.Join(o.Dir, ObjectIndexName), size: -1, digest: o.IndexSHA256})
	}
	for _, st := range m.Stores {
		out = append(out, ownFile{rel: st.File, size: st.Bytes, digest: st.SHA256})
	}
	for _, s := range m.Streams {
		out = append(out, ownFile{rel: s.File, size: s.Bytes, digest: s.SHA256})
	}
	return out
}

// sendFile puts one file of the backup in dir, and answers how much of it was sent.
func (o *Offsite) sendFile(ctx context.Context, dir, name string, f ownFile, there map[string]int64) (int64, error) {
	src, info, err := openIn(dir, f.rel)
	if err != nil {
		return 0, err
	}
	defer func() { _ = src.Close() }()
	at := filepath.Join(dir, f.rel)
	if f.size >= 0 && info.Size() != f.size {
		return 0, fmt.Errorf("%w: %s is %d bytes and the backup recorded %d", ErrUnverified, at, info.Size(), f.size)
	}
	body := &digestReader{r: src, size: info.Size(), sum: sha256.New(), want: objstore.Hash(f.digest), name: at}
	var sent int64
	pieces := piecesOf(path.Join(name, filepath.ToSlash(f.rel)), info.Size(), o.piece)
	for i, p := range pieces {
		last := i == len(pieces)-1
		if size, ok := there[p.name]; ok && size == p.size {
			if !last {
				// READ PAST, for the digest the rest of the file is checked with.
				if _, err := io.CopyN(io.Discard, objstore.ContextReader(ctx, body), p.size); err != nil {
					return sent, fmt.Errorf("backup: read %s: %w", at, err)
				}
			}
			continue
		}
		// THE LAST PIECE IS THE FILE'S OWN END, whose digest is checked there.
		r := io.Reader(body)
		if !last {
			r = io.LimitReader(body, p.size)
		}
		if err := o.put(ctx, p.name, r, objstore.PutMeta{}); err != nil {
			if errors.Is(err, ErrUnverified) {
				// ANY PIECE MAY BE THE WRONG ONE, and the next try would take each that
				// is there for sent.
				err = errors.Join(err, o.remove(ctx, namesOf(pieces[:i])))
			}
			return sent, fmt.Errorf("backup: copy %s to the bucket: %w", at, err)
		}
		sent += p.size
	}
	return sent, nil
}

// piece is one object of a file.
type piece struct {
	name string
	size int64
}

func namesOf(pieces []piece) []string {
	out := make([]string, 0, len(pieces))
	for _, p := range pieces {
		out = append(out, p.name)
	}
	return out
}

// piecesOf is what a file of size bytes is kept as under name: itself, or numbered
// pieces of at most most bytes, which `cat` puts together in their names' order.
func piecesOf(name string, size, most int64) []piece {
	if size <= most {
		return []piece{{name: name, size: size}}
	}
	var out []piece
	for off := int64(0); off < size; off += most {
		out = append(out, piece{name: fmt.Sprintf("%s%s%04d", name, pieceMark, len(out)+1), size: min(most, size-off)})
	}
	return out
}

// pieceMark is what a piece's name has between its file's and its number.
const pieceMark = ".part-"

// sendObjects puts each of the company's files the backup in dir holds and the bucket
// does not, and notes which the bucket holds beside them.
//
// THE BUCKET IS ASKED WHAT IT HOLDS, every time, a request for each thousand of them:
// what an expiry rule or a person removed there since is then sent again.
func (o *Offsite) sendObjects(ctx context.Context, dir string, objects *ObjectArtifact, out *Sent) error {
	var held []objstore.Key
	err := under(ctx, o.bucket, objectsUnder, func(i objstore.Info) error {
		if key, err := objstore.KeyOfName(strings.TrimPrefix(i.Name, objectsUnder)); err == nil {
			held = append(held, key)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("backup: list the company's files in the bucket: %w", err)
	}
	slices.SortFunc(held, objstore.Key.Compare)
	named := make([]bool, len(held))
	if objects != nil && objects.Dir != "" {
		var files, sent atomic.Int64
		g, gctx := errgroup.WithContext(ctx)
		g.SetLimit(sendAtOnce)
		err = eachLine(gctx, dir, objects, func(e indexEntry) {
			if at, ok := slices.BinarySearchFunc(held, e.key, objstore.Key.Compare); ok {
				named[at] = true
				return
			}
			g.Go(func() error {
				n, refused := o.sendObject(gctx, e)
				if refused != nil {
					return refused
				}
				files.Add(1)
				sent.Add(n)
				return nil
			})
		})
		if failed := g.Wait(); failed != nil {
			return failed
		}
		if err != nil {
			return err
		}
		out.Files, out.Bytes = out.Files+int(files.Load()), out.Bytes+sent.Load()
	}
	for i, key := range held {
		if !named[i] {
			out.Spare = append(out.Spare, key)
		}
	}
	return nil
}

// objectsUnder is where the company's files are in the bucket, each under the name the
// object store and a backup's directory have it under.
const objectsUnder = ObjectsDirName + "/"

// sendObject puts one of the company's files, and answers its size.
func (o *Offsite) sendObject(ctx context.Context, e indexEntry) (int64, error) {
	f, info, err := openIn(e.dir, e.rel)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	body := &digestReader{r: f, size: info.Size(), sum: sha256.New(), want: e.hash, name: filepath.Join(e.dir, e.rel)}
	if err := o.put(ctx, objectsUnder+e.name, body, objstore.PutMeta{}); err != nil {
		return 0, fmt.Errorf("backup: copy the file %s to the bucket: %w", e.name, err)
	}
	return info.Size(), nil
}

// put is the bucket's, a full one said in this package's words: [objstore.Full]'s are of
// the store the company's files are in, and of its collector, which frees nothing here.
func (o *Offsite) put(ctx context.Context, name string, r io.Reader, m objstore.PutMeta) error {
	err := o.bucket.Put(ctx, name, r, m)
	var full *objstore.Full
	if errors.As(err, &full) {
		return fmt.Errorf("%w: %w", errBucketFull, full.Err)
	}
	return err
}

var errBucketFull = errors.New("the bucket has no room left: make some there, raise its quota, or keep fewer " +
	"copies in it (backup.offsite.keep_last and keep_daily)")

// Remove deletes a copy, its manifest first: what a removal cut short leaves is then no
// backup. The company's files stay ([Offsite.RemoveFiles]).
func (o *Offsite) Remove(ctx context.Context, c Copy) error {
	if err := o.bucket.Delete(ctx, path.Join(c.Name, ManifestName)); err != nil {
		return fmt.Errorf("backup: remove the copy %s from the bucket: %w", c.Name, err)
	}
	if err := o.remove(ctx, c.names); err != nil {
		return fmt.Errorf("backup: remove the copy %s from the bucket: %w", c.Name, err)
	}
	return nil
}

// RemoveFiles deletes these of the company's files, which no copy may name.
func (o *Offsite) RemoveFiles(ctx context.Context, keys []objstore.Key) error {
	names := make([]string, 0, len(keys))
	for _, key := range keys {
		names = append(names, objectsUnder+key.Name())
	}
	if err := o.remove(ctx, names); err != nil {
		return fmt.Errorf("backup: remove files no copy holds from the bucket: %w", err)
	}
	return nil
}

func (o *Offsite) remove(ctx context.Context, names []string) error {
	for batch := range slices.Chunk(names, objstore.MaxDeleteBatch) {
		err := o.bucket.DeleteBatch(ctx, batch)
		if errors.Is(err, objstore.ErrNoBatch) {
			err = nil
			for _, name := range batch {
				if err = o.bucket.Delete(ctx, name); err != nil {
					break
				}
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Abandon ends every upload that a process which died left begun, whose parts the
// bucket keeps and bills for until somebody does. Only where nothing is being sent: an
// upload on its way looks no different.
func (o *Offsite) Abandon(ctx context.Context) error {
	var begun []objstore.Pending
	err := o.bucket.Pending(ctx, func(p objstore.Pending) error {
		begun = append(begun, p)
		return nil
	})
	for _, p := range begun {
		err = errors.Join(err, o.bucket.Abandon(ctx, p))
	}
	if err != nil {
		return fmt.Errorf("backup: end the uploads a stop left in the bucket: %w", err)
	}
	return nil
}

// Manifest reads the manifest of the copy name, [ErrUnverified] where there is none.
func (o *Offsite) Manifest(ctx context.Context, name string) (Manifest, error) {
	body, err := o.manifest(ctx, name)
	if err != nil {
		return Manifest{}, err
	}
	return parseManifest(path.Join(name, ManifestName), body)
}

func (o *Offsite) manifest(ctx context.Context, name string) ([]byte, error) {
	var body bytes.Buffer
	err := o.pull(ctx, path.Join(name, ManifestName), &body)
	switch {
	case errors.Is(err, objstore.ErrNotFound):
		return nil, fmt.Errorf("%w: the bucket holds no finished backup named %s", ErrUnverified, name)
	case err != nil:
		return nil, fmt.Errorf("backup: read the manifest of %s from the bucket: %w", name, err)
	}
	return body.Bytes(), nil
}

// Fetch writes the copy name into dir as the directory a restore reads, its manifest
// last. Each file has its name there only once it is what the backup recorded
// ([ErrUnverified]), so the next try goes on from what this one left. [Verify] reads all
// of it again before any of it is restored.
func (o *Offsite) Fetch(ctx context.Context, name, dir string, progress Progress) error {
	body, err := o.manifest(ctx, name)
	if err != nil {
		return err
	}
	m, err := parseManifest(path.Join(name, ManifestName), body)
	if err != nil {
		return err
	}
	var there []string
	if err := under(ctx, o.bucket, name+"/", func(i objstore.Info) error {
		there = append(there, i.Name)
		return nil
	}); err != nil {
		return fmt.Errorf("backup: list the copy %s in the bucket: %w", name, err)
	}
	slices.Sort(there)
	for _, f := range ownFiles(m) {
		if !filepath.IsLocal(f.rel) {
			return fmt.Errorf("%w: the manifest names %q, which is not a file inside the backup", ErrUnverified, f.rel)
		}
		whole := path.Join(name, filepath.ToSlash(f.rel))
		names := []string{whole}
		if _, ok := slices.BinarySearch(there, whole); !ok {
			names = slices.DeleteFunc(slices.Clone(there), func(n string) bool {
				return !strings.HasPrefix(n, whole+pieceMark)
			})
		}
		if len(names) == 0 {
			return fmt.Errorf("%w: the bucket holds no %s", ErrUnverified, whole)
		}
		if err := o.fetchFile(ctx, names, filepath.Join(dir, f.rel), objstore.Hash(f.digest)); err != nil {
			return err
		}
	}
	progress.Say("fetched the databases and %d stream snapshots of %s", len(m.Streams), name)
	if err := o.fetchObjects(ctx, dir, m.Objects, progress); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, ManifestName), body, 0o600); err != nil {
		return fmt.Errorf("backup: write the manifest of %s: %w", name, err)
	}
	return nil
}

// fetchObjects writes each of the company's files the fetched index in dir lists.
func (o *Offsite) fetchObjects(ctx context.Context, dir string, objects *ObjectArtifact, progress Progress) error {
	if objects == nil || objects.Dir == "" {
		return nil
	}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(fetchAtOnce)
	err := eachLine(gctx, dir, objects, func(e indexEntry) {
		g.Go(func() error {
			return o.fetchFile(gctx, []string{objectsUnder + e.name}, filepath.Join(dir, e.rel), e.hash)
		})
	})
	if failed := g.Wait(); failed != nil {
		return failed
	}
	if err != nil {
		return err
	}
	progress.Say("fetched %d of the company's files", objects.Objects)
	return nil
}

// fetchFile writes what names hold, one after the other, to at, which has its name only
// once it is whole and hashes to want.
func (o *Offsite) fetchFile(ctx context.Context, names []string, at string, want objstore.Hash) error {
	if _, err := os.Lstat(at); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
		return fmt.Errorf("backup: create the directory of %s: %w", at, err)
	}
	unfinished := at + ".fetching"
	out, err := os.OpenFile(unfinished, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("backup: create %s: %w", unfinished, err)
	}
	sum := sha256.New()
	for _, name := range names {
		if err = o.pull(ctx, name, io.MultiWriter(out, sum)); err != nil {
			break
		}
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if got := objstore.Hash(hex.EncodeToString(sum.Sum(nil))); err == nil && got != want {
		err = fmt.Errorf("%w: the bucket's %s has SHA-256 %s and the backup carried it at %s",
			ErrUnverified, names[0], got, want)
	}
	if err == nil {
		err = os.Rename(unfinished, at)
	}
	if err != nil {
		_ = os.Remove(unfinished)
		if errors.Is(err, objstore.ErrNotFound) {
			err = fmt.Errorf("%w: the bucket holds no %s", ErrUnverified, names[0])
		}
		return fmt.Errorf("backup: fetch %s: %w", at, err)
	}
	return nil
}

// pull writes what name holds to w, a read that broke off going on from where it was.
func (o *Offsite) pull(ctx context.Context, name string, w io.Writer) error {
	var off int64
	for try := 1; ; try++ {
		n, err := o.pullFrom(ctx, name, off, w)
		if off += n; n > 0 {
			try = 1
		}
		switch {
		case err == nil, ctx.Err() != nil, errors.Is(err, objstore.ErrNotFound), errors.As(err, new(*fs.PathError)),
			try == fetchTries:
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff.Doubling(try, time.Second, 16*time.Second)):
		}
	}
}

func (o *Offsite) pullFrom(ctx context.Context, name string, off int64, w io.Writer) (int64, error) {
	// A BUDGET FOR THE LARGEST PIECE, whatever this one's size: what ends a read is
	// the watch, once the bucket has sent nothing for [objstore.Stall].
	budget, cancel := objstore.WithBudget(ctx, objstore.ReadBudget(pieceBytes))
	defer cancel()
	watched, stop := context.WithCancelCause(budget)
	defer stop(nil)
	watch := time.AfterFunc(objstore.Stall, func() { stop(objstore.ErrStalled) })
	defer watch.Stop()
	r, err := o.bucket.Get(watched, name, off, -1)
	if err != nil {
		return 0, causeOf(watched, err)
	}
	defer func() { _ = r.Close() }()
	n, err := io.Copy(w, watchedReader{r: r, watch: watch})
	return n, causeOf(watched, err)
}

// watchedReader runs watch while a read waits on the bucket, and at no other time: a
// slow disk is not the bucket's.
type watchedReader struct {
	r     io.Reader
	watch *time.Timer
}

func (w watchedReader) Read(p []byte) (int, error) {
	w.watch.Reset(objstore.Stall)
	defer w.watch.Stop()
	return w.r.Read(p)
}

// causeOf is why ctx ended, where that is what err says of it.
func causeOf(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); err != nil && cause != nil {
		return cause
	}
	return err
}

// Offsites finds every finished copy under b, by the directory of the node each is of.
// Its names begin where the prefix the nodes share ends.
func Offsites(ctx context.Context, b Bucket) (map[string][]Copy, error) {
	found := copies{}
	// note takes i in, or answers what to go on past where it is in a directory that
	// holds no copy.
	note := func(i objstore.Info) (past string) {
		node, rest, inside := strings.Cut(i.Name, "/")
		name, file, copied := strings.Cut(rest, "/")
		switch {
		case !inside:
		case !copied:
			return node + "/~"
		case name == ObjectsDirName:
			return node + "/" + ObjectsDirName + "/~"
		default:
			found.add(node+"/"+name, name, file, i)
		}
		return ""
	}
	for after, past := "", ""; ; after, past = past, "" {
		err := b.ListRange(ctx, after, "~", func(i objstore.Info) error {
			// PAST A COMPANY'S MILLION FILES in one request more, rather than one for
			// every thousand of them.
			if past = note(i); past != "" {
				return errPast
			}
			return nil
		})
		if errors.Is(err, objstore.ErrUnordered) {
			err = b.List(ctx, func(i objstore.Info) error {
				note(i)
				return nil
			})
		}
		if past != "" {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("backup: list the copies in the bucket: %w", err)
		}
		break
	}
	out := map[string][]Copy{}
	for _, at := range slices.Sorted(maps.Keys(found)) {
		if c := found[at]; c.Finished {
			node, _, _ := strings.Cut(at, "/")
			out[node] = append(out[node], *c)
		}
	}
	return out, nil
}

// errPast ends a listing that goes on further along.
var errPast = errors.New("backup: go on past here")

// under lists every object whose name begins with dir, a directory and its slash.
func under(ctx context.Context, b Bucket, dir string, visit func(objstore.Info) error) error {
	// "0" IS THE CHARACTER AFTER "/", so the range ends with the directory.
	return between(ctx, b, dir, strings.TrimSuffix(dir, "/")+"0", func(i objstore.Info) error {
		if !strings.HasPrefix(i.Name, dir) {
			return nil
		}
		return visit(i)
	})
}

// between lists the objects whose names sort after after and at or before through.
func between(ctx context.Context, b Bucket, after, through string, visit func(objstore.Info) error) error {
	err := b.ListRange(ctx, after, through, visit)
	if !errors.Is(err, objstore.ErrUnordered) {
		return err
	}
	// ALL OF IT, where the bucket keeps its names in no order.
	return b.List(ctx, func(i objstore.Info) error {
		if i.Name <= after || i.Name > through {
			return nil
		}
		return visit(i)
	})
}
