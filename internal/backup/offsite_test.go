package backup_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	"github.com/crewlet/crewlet/internal/objstore/s3obj"
	"github.com/crewlet/crewlet/internal/objstore/s3obj/s3fake"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// offsiteLog is the one state log a case's backup has a position on.
const offsiteLog = "CREWLET_OFFSITE"

// files is a company's, by the key each is stored under.
type files map[objstore.Key]string

func aFile(day int) objstore.Key {
	return objstore.KeyAt(time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC))
}

// finishedBackup writes a backup directory a restore would take, holding both
// databases, a stream's snapshot and these files, and answers where it is.
func finishedBackup(t *testing.T, database string, held files) string {
	t.Helper()
	dir := t.TempDir()
	write := func(rel, body string) (int64, string) {
		at := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(body))
		return int64(len(body)), hex.EncodeToString(sum[:])
	}
	m := backup.Manifest{NodeID: "node-a", TakenAt: time.Date(2026, 12, 1, 6, 0, 0, 0, time.UTC),
		Domains: map[string]statelog.Position{offsiteLog: {}}, Positions: map[string]coord.NodePositions{}}
	for i, estate := range store.Estates {
		rel := fmt.Sprintf("store-%d.db", i)
		size, sum := write(rel, database+string(estate))
		m.Stores = append(m.Stores, backup.StoreArtifact{Estate: estate, File: rel, Bytes: size, SHA256: sum})
	}
	size, sum := write("streams/events.snapshot", "the events beside "+database)
	m.Streams = []backup.StreamArtifact{{Name: "EVENTS", File: "streams/events.snapshot", Bytes: size, SHA256: sum,
		Config: json.RawMessage("{}"), State: json.RawMessage("{}")}}
	if held != nil {
		o := &backup.ObjectArtifact{Dir: backup.ObjectsDirName, Objects: len(held)}
		var index strings.Builder
		// NOT IN THE KEYS' ORDER, as thirty-two workers write it.
		for key, body := range held {
			n, sum := write(filepath.Join(backup.ObjectsDirName, key.Name()), body)
			fmt.Fprintf(&index, "%s  %s\n", sum, key.Name())
			o.Bytes += n
		}
		_, o.IndexSHA256 = write(filepath.Join(backup.ObjectsDirName, backup.ObjectIndexName), index.String())
		m.Objects = o
	}
	body, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	write(backup.ManifestName, string(body))
	return dir
}

// copied puts the backup in dir into the bucket whole.
func copied(t *testing.T, o *backup.Offsite, dir, name string) backup.Sent {
	t.Helper()
	sent, err := o.Send(t.Context(), dir, name)
	if err != nil {
		t.Fatalf("send %s: %v", name, err)
	}
	if err := o.Finish(t.Context(), sent); err != nil {
		t.Fatalf("finish %s: %v", name, err)
	}
	return sent
}

// namesIn is every name b holds.
func namesIn(t *testing.T, b backup.Bucket) []string {
	t.Helper()
	var out []string
	if err := b.List(t.Context(), func(i objstore.Info) error {
		out = append(out, i.Name)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

// tree is every file under dir and what it holds.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	if err := filepath.WalkDir(dir, func(at string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		body, err := os.ReadFile(at)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, at)
		out[rel] = string(body)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// plain is a bucket that lists in no order and deletes one name at a time, as some
// providers' do.
type plain struct{ *memobj.Backend }

func (plain) ListRange(context.Context, string, string, func(objstore.Info) error) error {
	return objstore.ErrUnordered
}

func (plain) DeleteBatch(context.Context, []string) error { return objstore.ErrNoBatch }

// A COPY COMES BACK AS THE BACKUP IT WAS, whatever the bucket can do and however large
// a file is, and one that has come back is what a restore takes.
//
// Mutations: put a file's pieces together in another order; send the digests' index as
// it reads rather than as the backup recorded it.
func TestACopyComesBackAsTheBackupItWas(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		bucket backup.Bucket
		piece  int64
		held   files
	}{
		"with the company's files":    {memobj.New(), 0, files{aFile(1): "one", aFile(2): "two", aFile(3): ""}},
		"with none of them":           {memobj.New(), 0, nil},
		"on a bucket that can little": {plain{memobj.New()}, 0, files{aFile(1): "one"}},
		"in pieces":                   {memobj.New(), 7, files{aFile(1): "one"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := finishedBackup(t, "the company's rows, in ", tc.held)
			o := backup.NewOffsite(tc.bucket)
			if tc.piece > 0 {
				backup.PieceBytes(o, tc.piece)
			}
			copied(t, o, dir, "20261201T060000Z")
			back := t.TempDir()
			if err := o.Fetch(t.Context(), "20261201T060000Z", back, nil); err != nil {
				t.Fatalf("Fetch: %v", err)
			}
			if got, want := tree(t, back), tree(t, dir); !maps.Equal(got, want) {
				t.Errorf("it came back as %q, want %q", got, want)
			}
			if _, err := backup.Verify(t.Context(), back, []string{offsiteLog}, nil); err != nil {
				t.Errorf("no restore would take what came back: %v", err)
			}
		})
	}
}

// A COPY CAN BE RESTORED WITH NO ENGINE TO FETCH IT: its directory in the bucket is the
// backup's, and the company's files lie in one beside it, each once however many copies
// hold it, under the names a backup's own directory has them under.
func TestACopyIsLaidOutAsSomebodyWouldRestoreItByHand(t *testing.T) {
	t.Parallel()
	b := memobj.New()
	o := backup.NewOffsite(b)
	one, two := aFile(1), aFile(2)
	copied(t, o, finishedBackup(t, "first ", files{one: "one"}), "20261201T060000Z")
	copied(t, o, finishedBackup(t, "second ", files{one: "one", two: "two"}), "20261201T120000Z")
	var want []string
	for _, name := range []string{"20261201T060000Z", "20261201T120000Z"} {
		for _, file := range []string{"manifest.json", "objects/SHA256SUMS", "store-0.db", "store-1.db",
			"streams/events.snapshot"} {
			want = append(want, name+"/"+file)
		}
	}
	want = append(want, "objects/"+one.Name(), "objects/"+two.Name())
	if got := namesIn(t, b); !slices.Equal(got, want) {
		t.Errorf("the bucket holds\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// NOTHING IS A COPY BEFORE ITS MANIFEST IS THERE: one a stop cut short is told from one
// a restore may take, everywhere the bucket is asked.
//
// Mutation: put the manifest with the rest.
func TestACopyWithoutItsManifestIsNone(t *testing.T) {
	t.Parallel()
	b := memobj.New()
	o := backup.NewOffsite(b)
	sent, err := o.Send(t.Context(), finishedBackup(t, "first ", files{aFile(1): "one"}), "20261201T060000Z")
	if err != nil {
		t.Fatal(err)
	}
	stands := func(finished bool) {
		t.Helper()
		got, err := o.Copies(t.Context())
		if err != nil || len(got) != 1 || got[0].Name != "20261201T060000Z" || got[0].Finished != finished {
			t.Errorf("the bucket holds %+v (%v), want one finished: %v", got, err, finished)
		}
		if _, err := o.Manifest(t.Context(), "20261201T060000Z"); (err == nil) != finished ||
			err != nil && !errors.Is(err, backup.ErrUnverified) {
			t.Errorf("its manifest reads %v, finished: %v", err, finished)
		}
	}
	stands(false)
	if err := o.Finish(t.Context(), sent); err != nil {
		t.Fatal(err)
	}
	stands(true)
}

// refusing is a bucket that takes no object after the first most.
type refusing struct {
	*memobj.Backend
	most int
	took []string
}

var errBucketGone = errors.New("the bucket is gone")

func (r *refusing) Put(ctx context.Context, name string, body io.Reader, m objstore.PutMeta) error {
	if len(r.took) >= r.most {
		return errBucketGone
	}
	r.took = append(r.took, name)
	return r.Backend.Put(ctx, name, body, m)
}

// ONLY WHAT IS NOT THERE IS SENT: of the next backup, the company's new files beside its
// databases; and of one a stop cut short, the rest.
//
// Mutations: send every file each time; begin a copy cut short again.
func TestACopySendsOnlyWhatIsNotThere(t *testing.T) {
	t.Parallel()
	b := &refusing{Backend: memobj.New(), most: 100}
	o := backup.NewOffsite(b)
	one, two := aFile(1), aFile(2)
	if sent := copied(t, o, finishedBackup(t, "first ", files{one: "one"}), "20261201T060000Z"); sent.Files != 5 {
		t.Errorf("the first copy sent %d files, want its 4 and the company's one", sent.Files)
	}
	next := finishedBackup(t, "second ", files{one: "one", two: "two"})
	b.took, b.most = nil, 3
	if _, err := o.Send(t.Context(), next, "20261201T120000Z"); !errors.Is(err, errBucketGone) {
		t.Fatalf("a bucket that takes three objects of a copy answers %v", err)
	}
	if want := []string{"20261201T120000Z/objects/SHA256SUMS", "objects/" + two.Name(),
		"20261201T120000Z/store-0.db"}; !slices.Equal(b.took, want) {
		t.Errorf("what it took first is %q, want %q", b.took, want)
	}
	b.took, b.most = nil, 100
	sent := copied(t, o, next, "20261201T120000Z")
	if want := []string{"20261201T120000Z/store-1.db", "20261201T120000Z/streams/events.snapshot",
		"20261201T120000Z/manifest.json"}; !slices.Equal(b.took, want) || sent.Files != 2 {
		t.Errorf("the second try sent %q and says %d files, want %q", b.took, sent.Files, want)
	}
}

// A LARGE FILE'S PIECES ARE TAKEN UP WHERE THEY STOPPED, and what follows them is still
// held to the whole file's digest.
//
// Mutation: go on from the file's start, whose digest is then another's.
func TestAFileInPiecesGoesOnFromTheLastOneThere(t *testing.T) {
	t.Parallel()
	b := &refusing{Backend: memobj.New(), most: 2}
	o := backup.NewOffsite(b)
	backup.PieceBytes(o, 10)
	dir := finishedBackup(t, "rows enough for three pieces ", nil)
	if _, err := o.Send(t.Context(), dir, "20261201T060000Z"); !errors.Is(err, errBucketGone) {
		t.Fatalf("a bucket that takes two pieces answers %v", err)
	}
	b.most = 100
	copied(t, o, dir, "20261201T060000Z")
	if took := slices.Clone(b.took); len(took) != len(slices.Compact(slices.Sorted(slices.Values(took)))) {
		t.Errorf("a piece was sent twice: %q", took)
	}
	back := t.TempDir()
	if err := o.Fetch(t.Context(), "20261201T060000Z", back, nil); err != nil {
		t.Fatal(err)
	}
	if got, want := tree(t, back), tree(t, dir); !maps.Equal(got, want) {
		t.Errorf("it came back as %q, want %q", got, want)
	}
}

// A COPY SAYS WHICH OF THE COMPANY'S FILES IT DOES NOT HOLD, so what no copy holds can
// go, and nothing a copy holds with it.
//
// Mutation: name the files it does hold.
func TestACopyNamesTheFilesItDoesNotHold(t *testing.T) {
	t.Parallel()
	b := memobj.New()
	o := backup.NewOffsite(b)
	one, two, three := aFile(1), aFile(2), aFile(3)
	copied(t, o, finishedBackup(t, "first ", files{one: "one", two: "two"}), "20261201T060000Z")
	sent := copied(t, o, finishedBackup(t, "second ", files{two: "two", three: "three"}), "20261201T120000Z")
	if !slices.Equal(sent.Spare, []objstore.Key{one}) {
		t.Errorf("it names %v, want %v alone", sent.Spare, one)
	}
	if none := copied(t, o, finishedBackup(t, "third ", nil), "20261201T180000Z"); !slices.Equal(none.Spare,
		[]objstore.Key{one, two, three}) {
		t.Errorf("one that holds none names %v, want all three", none.Spare)
	}
	if err := o.RemoveFiles(t.Context(), sent.Spare); err != nil {
		t.Fatal(err)
	}
	back := t.TempDir()
	if err := o.Fetch(t.Context(), "20261201T120000Z", back, nil); err != nil {
		t.Errorf("the copy that did not hold it lost something: %v", err)
	}
	if slices.Contains(namesIn(t, b), "objects/"+one.Name()) {
		t.Error("the file is still there")
	}
}

// A FILE THE DISK HAS DAMAGED IS NOT SENT AS A GOOD ONE, whichever of the backup's it is.
//
// Mutation: put a file's bytes without their digest.
func TestADamagedFileIsNotCopied(t *testing.T) {
	t.Parallel()
	key := aFile(1)
	for _, rel := range []string{"store-1.db", "streams/events.snapshot", "objects/SHA256SUMS", "objects/" + key.Name()} {
		t.Run(rel, func(t *testing.T) {
			t.Parallel()
			dir := finishedBackup(t, "rows ", files{key: "a file of the company's"})
			at := filepath.Join(dir, rel)
			body, err := os.ReadFile(at)
			if err != nil {
				t.Fatal(err)
			}
			body[len(body)-2] ^= 1
			if err = os.WriteFile(at, body, 0o600); err != nil {
				t.Fatal(err)
			}
			b := memobj.New()
			if _, err = backup.NewOffsite(b).Send(t.Context(), dir, "20261201T060000Z"); !errors.Is(err, backup.ErrUnverified) {
				t.Errorf("a damaged %s is copied: %v", rel, err)
			}
			for _, name := range namesIn(t, b) {
				if strings.HasSuffix(name, rel) {
					t.Errorf("the bucket holds the damaged %s", name)
				}
			}
		})
	}
}

// A FILE FOUND WRONG AT ITS END LEAVES NONE OF ITS PIECES THERE: any of them may be the
// wrong one, and the next try takes a piece that is there for sent.
//
// Mutation: leave them, and the copy the next try finishes does not come back.
func TestAFileFoundWrongLeavesNoPieces(t *testing.T) {
	t.Parallel()
	const name = "20261201T060000Z"
	b := memobj.New()
	o := backup.NewOffsite(b)
	backup.PieceBytes(o, 10)
	dir := finishedBackup(t, "rows enough for three pieces ", nil)
	at := filepath.Join(dir, "store-0.db")
	body, err := os.ReadFile(at)
	if err != nil {
		t.Fatal(err)
	}
	// THE FIRST PIECE IS READ WRONG ONCE, as a disk going bad reads a block.
	wrong := bytes.Clone(body)
	wrong[0] ^= 1
	if err = os.WriteFile(at, wrong, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = o.Send(t.Context(), dir, name); !errors.Is(err, backup.ErrUnverified) {
		t.Fatalf("a file read wrong is copied: %v", err)
	}
	if left := namesIn(t, b); len(left) != 0 {
		t.Errorf("the bucket keeps %q of it", left)
	}
	if err = os.WriteFile(at, body, 0o600); err != nil {
		t.Fatal(err)
	}
	copied(t, o, dir, name)
	back := t.TempDir()
	if err = o.Fetch(t.Context(), name, back, nil); err != nil {
		t.Fatalf("the copy the next try finished: %v", err)
	}
	if got, want := tree(t, back), tree(t, dir); !maps.Equal(got, want) {
		t.Errorf("it came back as %q, want %q", got, want)
	}
}

// WHAT THE BUCKET HAS DAMAGED IS NOT FETCHED AS A GOOD ONE, nor kept under its name:
// the next try asks for it again.
//
// Mutation: keep whatever arrives.
func TestADamagedObjectIsNotFetched(t *testing.T) {
	t.Parallel()
	const name = "20261201T060000Z"
	key := aFile(1)
	for rel, at := range map[string]string{
		"store-1.db":              name + "/store-1.db",
		"streams/events.snapshot": name + "/streams/events.snapshot",
		"objects/SHA256SUMS":      name + "/objects/SHA256SUMS",
		"objects/" + key.Name():   "objects/" + key.Name(),
	} {
		t.Run(rel, func(t *testing.T) {
			t.Parallel()
			b := memobj.New()
			o := backup.NewOffsite(b)
			dir := finishedBackup(t, "rows ", files{key: "a file of the company's"})
			copied(t, o, dir, name)
			body, err := os.ReadFile(filepath.Join(dir, rel))
			if err != nil {
				t.Fatal(err)
			}
			damaged := bytes.Clone(body)
			damaged[len(damaged)-2] ^= 1
			put := func(body []byte) {
				t.Helper()
				if err := b.Put(t.Context(), at, bytes.NewReader(body), objstore.PutMeta{}); err != nil {
					t.Fatal(err)
				}
			}
			put(damaged)
			back := t.TempDir()
			if err := o.Fetch(t.Context(), name, back, nil); !errors.Is(err, backup.ErrUnverified) {
				t.Errorf("a damaged %s is fetched: %v", rel, err)
			}
			if _, err := os.Lstat(filepath.Join(back, rel)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the damaged %s is kept (%v)", rel, err)
			}
			put(body)
			if err := o.Fetch(t.Context(), name, back, nil); err != nil {
				t.Fatalf("once the bucket has it whole again: %v", err)
			}
			if got, want := tree(t, back), tree(t, dir); !maps.Equal(got, want) {
				t.Errorf("it came back as %q, want %q", got, want)
			}
		})
	}
}

// breaking is a bucket whose reads break off after a few bytes, the first of them
// before any.
type breaking struct {
	*memobj.Backend
	most  int64
	reads int
}

func (b *breaking) Get(ctx context.Context, name string, off, n int64) (io.ReadCloser, error) {
	if b.reads++; b.reads == 1 {
		return nil, errors.New("connection reset")
	}
	r, err := b.Backend.Get(ctx, name, off, n)
	if err != nil {
		return nil, err
	}
	whole, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	if int64(len(whole)) <= b.most {
		return io.NopCloser(bytes.NewReader(whole)), nil
	}
	return io.NopCloser(io.MultiReader(bytes.NewReader(whole[:b.most]), iotest.ErrReader(errors.New("connection reset")))), nil
}

// A LINK THAT BREAKS DOES NOT END A FETCH: each read goes on from where the last one
// stopped, however many it takes.
//
// Mutations: begin the file again; give up after a number of reads that moved something.
func TestAFetchGoesOnWhereItsLinkBroke(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := &breaking{Backend: memobj.New(), most: 16}
		dir := finishedBackup(t, strings.Repeat("rows ", 40), files{aFile(1): "a file of the company's"})
		o := backup.NewOffsite(b)
		copied(t, o, dir, "20261201T060000Z")
		back := t.TempDir()
		if err := o.Fetch(t.Context(), "20261201T060000Z", back, nil); err != nil {
			t.Fatalf("Fetch after %d reads: %v", b.reads, err)
		}
		if got, want := tree(t, back), tree(t, dir); !maps.Equal(got, want) {
			t.Errorf("it came back as %q, want %q", got, want)
		}
	})
}

// silent is a bucket whose reads never send a byte.
type silent struct{ *memobj.Backend }

func (silent) Get(ctx context.Context, _ string, _, _ int64) (io.ReadCloser, error) {
	return io.NopCloser(waiting{ctx}), nil
}

type waiting struct{ ctx context.Context }

func (w waiting) Read([]byte) (int, error) {
	<-w.ctx.Done()
	return 0, w.ctx.Err()
}

// A BUCKET THAT GOES SILENT ENDS A FETCH, saying so, in minutes: not a deadline sized
// for the largest file, days away.
//
// Mutation: leave the read to its deadline.
func TestAFetchFromABucketGoneSilentEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		err := backup.NewOffsite(silent{memobj.New()}).Fetch(t.Context(), "20261201T060000Z", t.TempDir(), nil)
		if !errors.Is(err, objstore.ErrStalled) {
			t.Errorf("Fetch answers %v, want it stalled", err)
		}
		if took := time.Since(began); took > 10*time.Minute {
			t.Errorf("it took %s to say so", took)
		}
	})
}

// A FETCH STOPPED PART-WAY LEAVES NO BACKUP, and the next goes on with what is whole.
//
// Mutation: write the manifest first.
func TestAFetchStoppedPartWayLeavesNoBackup(t *testing.T) {
	t.Parallel()
	b := memobj.New()
	o := backup.NewOffsite(b)
	key := aFile(1)
	dir := finishedBackup(t, "rows ", files{key: "one"})
	copied(t, o, dir, "20261201T060000Z")
	if err := o.RemoveFiles(t.Context(), []objstore.Key{key}); err != nil {
		t.Fatal(err)
	}
	back := t.TempDir()
	if err := o.Fetch(t.Context(), "20261201T060000Z", back, nil); !errors.Is(err, backup.ErrUnverified) {
		t.Fatalf("a copy whose file is gone is fetched: %v", err)
	}
	if _, err := backup.ReadManifest(back); !errors.Is(err, backup.ErrUnverified) {
		t.Errorf("what it left reads as a backup: %v", err)
	}
	// THE DATABASES ARE THERE ALREADY, so only the file is asked for again.
	if err := b.Put(t.Context(), "objects/"+key.Name(), strings.NewReader("one"), objstore.PutMeta{}); err != nil {
		t.Fatal(err)
	}
	counted := &breaking{Backend: b, most: 1 << 20, reads: 1}
	if err := backup.NewOffsite(counted).Fetch(t.Context(), "20261201T060000Z", back, nil); err != nil {
		t.Fatal(err)
	}
	if got, want := tree(t, back), tree(t, dir); !maps.Equal(got, want) || counted.reads != 3 {
		t.Errorf("it came back as %q in %d reads, want %q in the manifest's and the file's", got, counted.reads-1, want)
	}
}

// halting is a bucket whose batches of names are refused.
type halting struct{ *memobj.Backend }

func (halting) DeleteBatch(context.Context, []string) error { return errBucketGone }

// A REMOVAL CUT SHORT LEAVES NO BACKUP BEHIND: the manifest goes first, so what is left
// is what a stop leaves of a copy, and goes with those.
//
// Mutation: delete it with the rest.
func TestARemovalCutShortLeavesNoCopy(t *testing.T) {
	t.Parallel()
	b := memobj.New()
	copied(t, backup.NewOffsite(b), finishedBackup(t, "rows ", nil), "20261201T060000Z")
	for step, tc := range []struct {
		bucket   backup.Bucket
		want     error
		left     int
		finished bool
	}{
		{halting{b}, errBucketGone, 1, false},
		{b, nil, 0, false},
	} {
		o := backup.NewOffsite(tc.bucket)
		there, err := o.Copies(t.Context())
		if err != nil || len(there) != 1 {
			t.Fatalf("step %d: %+v (%v)", step, there, err)
		}
		if err = o.Remove(t.Context(), there[0]); !errors.Is(err, tc.want) {
			t.Errorf("step %d: Remove answers %v, want %v", step, err, tc.want)
		}
		if there, err = o.Copies(t.Context()); err != nil || len(there) != tc.left ||
			tc.left > 0 && there[0].Finished != tc.finished {
			t.Errorf("step %d: it leaves %+v (%v)", step, there, err)
		}
	}
}

// tallied is a bucket that counts what its listings hand over.
type tallied struct {
	*memobj.Backend
	listed int
}

func (c *tallied) ListRange(ctx context.Context, after, through string, visit func(objstore.Info) error) error {
	return c.Backend.ListRange(ctx, after, through, func(i objstore.Info) error {
		c.listed++
		return visit(i)
	})
}

// EVERY NODE'S COPIES ARE FOUND, with the files they share passed over rather than read
// through, which a company may have a million of.
//
// Mutation: list on through the files.
func TestEveryNodesCopiesAreFound(t *testing.T) {
	t.Parallel()
	b := memobj.New()
	under := func(node string) *backup.Offsite { return backup.NewOffsite(prefixed{b, node + "/"}) }
	held := files{}
	for day := range 28 {
		held[aFile(day+1)] = "a file"
	}
	copied(t, under("node-0"), finishedBackup(t, "a ", held), "20261201T060000Z")
	copied(t, under("node-0"), finishedBackup(t, "b ", held), "20261201T120000Z")
	copied(t, under("node-1"), finishedBackup(t, "c ", held), "20261201T070000Z")
	if _, err := under("node-1").Send(t.Context(), finishedBackup(t, "d ", held), "20261201T130000Z"); err != nil {
		t.Fatal(err)
	}
	// ANOTHER'S beside them, as where the company's own files share the bucket.
	for day := range 28 {
		if err := b.Put(t.Context(), aFile(day+1).Name(), strings.NewReader("a file"), objstore.PutMeta{}); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string][]string{"node-0": {"20261201T060000Z", "20261201T120000Z"}, "node-1": {"20261201T070000Z"}}
	for name, bucket := range map[string]backup.Bucket{"in order": &tallied{Backend: b}, "in none": plain{b}} {
		found, err := backup.Offsites(t.Context(), bucket)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string][]string{}
		for node, all := range found {
			for _, c := range all {
				got[node] = append(got[node], c.Name)
			}
		}
		if !maps.EqualFunc(got, want, slices.Equal) {
			t.Errorf("%s: found %v, want %v", name, got, want)
		}
		if c, ok := bucket.(*tallied); ok && c.listed > 30 {
			t.Errorf("it read %d names through, the files' among them", c.listed)
		}
	}
}

// prefixed is a bucket as a client opened under a prefix has it.
type prefixed struct {
	*memobj.Backend
	at string
}

func (p prefixed) Put(ctx context.Context, name string, r io.Reader, m objstore.PutMeta) error {
	return p.Backend.Put(ctx, p.at+name, r, m)
}

func (p prefixed) ListRange(ctx context.Context, after, through string, visit func(objstore.Info) error) error {
	return p.Backend.ListRange(ctx, p.at+after, p.at+through, func(i objstore.Info) error {
		i.Name = strings.TrimPrefix(i.Name, p.at)
		return visit(i)
	})
}

// OVER THE CLIENT A NODE REACHES ITS BUCKET WITH, in the node's own part of it: a copy
// comes back, what a dead process left begun is ended, and a bucket that is full says so.
func TestANodesBucketTakesItsCopies(t *testing.T) {
	t.Parallel()
	srv := s3fake.Start(t, "acme-backups")
	srv.AllowOnly("engine/node-a/")
	open := func(only bool) *backup.Offsite {
		b, err := s3obj.Open(t.Context(), s3obj.Config{Endpoint: srv.URL, Region: "us-east-1", Bucket: srv.Bucket(),
			Prefix: "engine/node-a/", PathStyle: true, AccessKeyID: "AKIAEXAMPLE", SecretAccessKey: "example-secret",
			OneUpload: !only, ReadOnly: only})
		if err != nil {
			t.Fatal(err)
		}
		return backup.NewOffsite(b)
	}
	o := open(false)
	srv.Begin("engine/node-a/20261130T060000Z/store.db")
	if err := o.Abandon(t.Context()); err != nil || len(srv.Uploads()) != 0 {
		t.Errorf("Abandon answers %v and leaves %v", err, srv.Uploads())
	}
	dir := finishedBackup(t, "rows ", files{aFile(1): "one", aFile(2): "two"})
	copied(t, o, dir, "20261201T060000Z")
	back := t.TempDir()
	if err := open(true).Fetch(t.Context(), "20261201T060000Z", back, nil); err != nil {
		t.Fatal(err)
	}
	if got, want := tree(t, back), tree(t, dir); !maps.Equal(got, want) {
		t.Errorf("it came back as %q, want %q", got, want)
	}
	srv.Fill(http.StatusInsufficientStorage, "InsufficientCapacity")
	// IN ITS OWN WORDS, never the store's the company's files are in, whose collector
	// frees nothing here.
	_, err := o.Send(t.Context(), dir, "20261201T120000Z")
	if err == nil || !strings.Contains(err.Error(), "the bucket has no room left") ||
		!strings.Contains(err.Error(), "backup.offsite.keep_last") || strings.Contains(err.Error(), "object store") {
		t.Errorf("a full bucket answers %v", err)
	}
}
