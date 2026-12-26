package kept_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/module/kept"
	"github.com/crewlet/crewlet/internal/module/pack"
	"github.com/crewlet/crewlet/internal/module/registry"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	"github.com/crewlet/crewlet/internal/statelog"
)

// company is what every node of one company shares: its rows, its object store
// and the registry outside it, each of which can be away.
type company struct {
	t        *testing.T
	backend  *memobj.Backend
	store    *objstore.Store
	rows     map[objstore.Hash]artifactsdomain.ModulePackage
	registry map[string][]byte

	rowsAway, storeAway, registryAway error
	uploads, fetches                  int
}

func newCompany(t *testing.T) *company {
	t.Helper()
	backend := memobj.New()
	store, err := objstore.NewStore(backend)
	if err != nil {
		t.Fatal(err)
	}
	return &company{t: t, backend: backend, store: store, rows: map[objstore.Hash]artifactsdomain.ModulePackage{},
		registry: map[string][]byte{}}
}

func (c *company) Module(_ context.Context, h objstore.Hash, _ statelog.Freshness) (artifactsdomain.ModulePackage, error) {
	if c.rowsAway != nil {
		return artifactsdomain.ModulePackage{}, c.rowsAway
	}
	row, ok := c.rows[h]
	if !ok {
		return row, fmt.Errorf("%w: %s", artifactsdomain.ErrModuleNotKept, h)
	}
	return row, nil
}

func (c *company) KeepModule(_ context.Context, _ artifactsdomain.Call, o objstore.Object) (artifactsdomain.Written, error) {
	c.rows[o.Hash] = artifactsdomain.ModulePackage{Object: o}
	return artifactsdomain.Written{}, c.rowsAway
}

func (c *company) HoldModule(ctx context.Context, _ artifactsdomain.Call, h objstore.Hash) (artifactsdomain.Written, error) {
	_, err := c.Module(ctx, h, statelog.Freshness{})
	return artifactsdomain.Written{}, err
}

func (c *company) Put(ctx context.Context, r io.Reader, limit int64, m objstore.PutMeta) (objstore.Object, error) {
	if c.storeAway != nil {
		return objstore.Object{}, c.storeAway
	}
	c.uploads++
	return c.store.Put(ctx, r, limit, m)
}

func (c *company) Open(ctx context.Context, o objstore.Object) (io.ReadCloser, error) {
	if c.storeAway != nil {
		return nil, c.storeAway
	}
	return c.store.Open(ctx, o)
}

func (c *company) Fetch(_ context.Context, r registry.Reference, digest string) ([]byte, error) {
	c.fetches++
	if c.registryAway != nil {
		return nil, c.registryAway
	}
	archive, ok := c.registry[r.String()+"@"+digest]
	if !ok {
		return nil, registry.ErrNotFound
	}
	return archive, nil
}

// node is one node of the company, with a folder of its own.
func (c *company) node() *kept.Packages {
	return &kept.Packages{Dir: filepath.Join(c.t.TempDir(), "modules"), Rows: c, Objects: c, Registry: c,
		Log: slog.New(slog.DiscardHandler)}
}

// publish puts a package in the registry and answers how settings name it.
func (c *company) publish(words string) (kept.Source, []byte) {
	c.t.Helper()
	archive, err := pack.Write(pack.Files{Definition: []byte("name: stripe\n# " + words + "\n"),
		Logo: []byte("<svg/>"), Readme: []byte("# Stripe\n"), Licence: []byte("MIT\n")})
	if err != nil {
		c.t.Fatal(err)
	}
	s := kept.Source{Name: "stripe", Address: "registry.example.com/acme/crewlet-stripe", Digest: pack.Digest(archive)}
	c.registry[s.Address+"@"+s.Digest] = archive
	return s, archive
}

func reads(t *testing.T, p *kept.Packages, s kept.Source, words string) {
	t.Helper()
	files, err := p.Get(t.Context(), s)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if !strings.Contains(string(files.Definition), words) {
		t.Errorf("read %q, want %q in it", files.Definition, words)
	}
}

func refuses(t *testing.T, p *kept.Packages, s kept.Source, says ...string) {
	t.Helper()
	files, err := p.Get(t.Context(), s)
	if err == nil {
		t.Fatalf("read %q, want a refusal", files.Definition)
	}
	for _, want := range append(says, "module stripe") {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("says %q, want %q in it", err, want)
		}
	}
}

// AN INSTALLED MODULE NEEDS NO REGISTRY: a second node reads the company's copy.
func TestAKeptPackageIsReadWithTheRegistryGone(t *testing.T) {
	c := newCompany(t)
	s, _ := c.publish("2.1.0")
	first := c.node()
	reads(t, first, s, "2.1.0")
	if len(c.rows) != 0 || c.uploads != 0 {
		t.Fatal("a package that was only looked at is kept")
	}
	for range 2 {
		if err := first.Keep(t.Context(), artifactsdomain.Call{}, s); err != nil {
			t.Fatal(err)
		}
	}
	if c.uploads != 1 || c.fetches != 1 {
		t.Errorf("fetched %d times and uploaded %d, want once each", c.fetches, c.uploads)
	}
	c.registryAway = errors.New("gone")
	reads(t, c.node(), s, "2.1.0")
	if c.fetches != 1 {
		t.Errorf("asked the registry %d times, want the one of the install", c.fetches)
	}
}

// A NODE STARTS WITH ITS OWN COPY while neither the log nor the object store is
// up, and one that never had it says which of them it could not reach.
func TestANodeStartsFromItsOwnCopy(t *testing.T) {
	c := newCompany(t)
	s, _ := c.publish("2.1.0")
	n := c.node()
	reads(t, n, s, "2.1.0")
	if err := n.Keep(t.Context(), artifactsdomain.Call{}, s); err != nil {
		t.Fatal(err)
	}
	away := errors.New("no route to it")
	c.registryAway, c.storeAway = away, away
	reads(t, n, s, "2.1.0")
	refuses(t, c.node(), s, "the company's object store", "no route to it")
	c.storeAway, c.rowsAway = nil, away
	reads(t, n, s, "2.1.0")
	refuses(t, c.node(), s, "the company's object store", "no route to it")
	if c.fetches != 1 {
		t.Errorf("asked the registry %d times: a store that doesn't answer is not one that has nothing", c.fetches)
	}
}

func TestAPackageThatCannotBeKeptIsNotSaidToBe(t *testing.T) {
	c := newCompany(t)
	s, _ := c.publish("2.1.0")
	n := c.node()
	reads(t, n, s, "2.1.0")
	c.storeAway = errors.New("no route to it")
	if err := n.Keep(t.Context(), artifactsdomain.Call{}, s); !errors.Is(err, c.storeAway) || len(c.rows) != 0 {
		t.Errorf("says %v, with %d rows", err, len(c.rows))
	}
}

// A COPY THE STORE LOST IS FETCHED AGAIN where it was published, by the digest.
func TestALostCopyComesFromTheRegistryAgain(t *testing.T) {
	c := newCompany(t)
	s, _ := c.publish("2.1.0")
	if err := c.node().Keep(t.Context(), artifactsdomain.Call{}, s); err != nil {
		t.Fatal(err)
	}
	for _, row := range c.rows {
		if err := c.backend.Delete(t.Context(), row.Object.Key.Name()); err != nil {
			t.Fatal(err)
		}
	}
	reads(t, c.node(), s, "2.1.0")
	s.Address = ""
	refuses(t, c.node(), s, "added as a file", "crewlet module add")
}

func TestADamagedCopyOnTheNodeIsReadElsewhere(t *testing.T) {
	c := newCompany(t)
	s, archive := c.publish("2.1.0")
	n := c.node()
	reads(t, n, s, "2.1.0")
	files, err := filepath.Glob(filepath.Join(n.Dir, "*"))
	if err != nil || len(files) != 1 {
		t.Fatalf("the node's folder holds %v, %v", files, err)
	}
	if err := os.WriteFile(files[0], archive[:len(archive)-1], 0o600); err != nil {
		t.Fatal(err)
	}
	reads(t, n, s, "2.1.0")
	if c.fetches != 2 {
		t.Errorf("fetched %d times, want again for the damaged copy", c.fetches)
	}
	if mended, err := os.ReadFile(files[0]); err != nil || string(mended) != string(archive) {
		t.Errorf("the damaged copy was not replaced: %v", err)
	}
}

// A PACKAGE ADDED AS A FILE reaches the other nodes once a change keeps it.
func TestAPackageAddedAsAFileIsKeptLikeAnyOther(t *testing.T) {
	c := newCompany(t)
	_, archive := c.publish("private")
	clear(c.registry)
	n := c.node()
	digest, files, err := n.Add(t.Context(), archive)
	if err != nil || !strings.Contains(string(files.Definition), "private") {
		t.Fatalf("added %q, %v", files.Definition, err)
	}
	s := kept.Source{Name: "stripe", Digest: digest}
	refuses(t, c.node(), s, "added as a file")
	if err := n.Keep(t.Context(), artifactsdomain.Call{}, s); err != nil {
		t.Fatal(err)
	}
	reads(t, c.node(), s, "private")
	if _, _, err := n.Add(t.Context(), archive[:10]); err == nil {
		t.Error("a file that is no package was added")
	}
}

func TestTheNodesFolderKeepsWhatIsInUse(t *testing.T) {
	c := newCompany(t)
	used, _ := c.publish("used")
	old, _ := c.publish("old")
	fresh, _ := c.publish("fresh")
	n := c.node()
	if swept, err := n.Sweep(nil, time.Now()); err != nil || swept != 0 {
		t.Errorf("a node without a folder swept %d, %v", swept, err)
	}
	for _, s := range []kept.Source{used, old, fresh} {
		reads(t, n, s, "stripe")
	}
	path := func(s kept.Source) string {
		return filepath.Join(n.Dir, strings.TrimPrefix(s.Digest, "sha256:")+".module")
	}
	stranger := filepath.Join(n.Dir, "notes.txt")
	if err := os.WriteFile(stranger, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-48 * time.Hour)
	for _, f := range []string{path(used), path(old), stranger} {
		if err := os.Chtimes(f, past, past); err != nil {
			t.Fatal(err)
		}
	}
	swept, err := n.Sweep([]kept.Source{used}, time.Now().Add(-24*time.Hour))
	if err != nil || swept != 1 {
		t.Errorf("swept %d, %v; want the old one alone", swept, err)
	}
	for f, want := range map[string]bool{path(used): true, path(old): false, path(fresh): true, stranger: true} {
		if _, err := os.Stat(f); (err == nil) != want {
			t.Errorf("%s is there: %v, want %v", filepath.Base(f), err == nil, want)
		}
	}
}

func TestADigestThatIsNoneReachesNoPlace(t *testing.T) {
	c := newCompany(t)
	for _, digest := range []string{"", "2.1.0", "sha256:../../etc/passwd", "sha256:" + strings.Repeat("A", 64)} {
		refuses(t, c.node(), kept.Source{Name: "stripe", Digest: digest}, "64 hex digits")
	}
	if c.fetches != 0 {
		t.Errorf("asked the registry %d times", c.fetches)
	}
}
