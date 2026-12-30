package modulekeep_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module/modulekeep"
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
	tags     map[string]string

	rowsAway, storeAway, registryAway error
	uploads, fetches                  int
	now                               time.Time
}

func newCompany(t *testing.T) *company {
	t.Helper()
	backend := memobj.New()
	store, err := objstore.NewStore(backend)
	if err != nil {
		t.Fatal(err)
	}
	return &company{t: t, backend: backend, store: store, rows: map[objstore.Hash]artifactsdomain.ModulePackage{},
		registry: map[string][]byte{}, tags: map[string]string{}}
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
	return artifactsdomain.Written{}, c.release(h, time.Time{}, err)
}

func (c *company) release(h objstore.Hash, at time.Time, err error) error {
	if row, ok := c.rows[h]; ok && err == nil {
		row.ReleasedAt = at
		c.rows[h] = row
	}
	return err
}

func (c *company) ReleaseModule(_ context.Context, _ artifactsdomain.Call, h objstore.Hash) (artifactsdomain.Written, error) {
	return artifactsdomain.Written{}, c.release(h, c.now, c.rowsAway)
}

func (c *company) RemoveModule(_ context.Context, _ artifactsdomain.Call, h objstore.Hash, by time.Time) (artifactsdomain.Written, error) {
	if row := c.rows[h]; !row.ReleasedAt.IsZero() && !row.ReleasedAt.After(by) { //fixedwait:stated the case sets both
		delete(c.rows, h)
	}
	return artifactsdomain.Written{}, c.rowsAway
}

func (c *company) Modules(_ context.Context, after objstore.Hash, _ statelog.Freshness) ([]artifactsdomain.ModulePackage, error) {
	for _, h := range slices.Sorted(maps.Keys(c.rows)) {
		if h > after {
			// ONE A PAGE, so a reader that takes the first page for all of
			// them leaves the second package as it was.
			return []artifactsdomain.ModulePackage{c.rows[h]}, c.rowsAway
		}
	}
	return nil, c.rowsAway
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

func (c *company) Resolve(_ context.Context, r registry.Reference) (string, error) {
	if r.Digest != "" {
		return r.Digest, c.registryAway
	}
	digest, ok := c.tags[r.String()]
	if !ok {
		return "", registry.ErrNotFound
	}
	return digest, c.registryAway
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
func (c *company) node() *modulekeep.Packages {
	return &modulekeep.Packages{Dir: filepath.Join(c.t.TempDir(), "modules"), Rows: c, Objects: c, Registry: c,
		Log: slog.New(slog.DiscardHandler)}
}

// restarted is the node n after a restart: its folder, and nothing it read.
func (c *company) restarted(n *modulekeep.Packages) *modulekeep.Packages {
	again := c.node()
	again.Dir = n.Dir
	return again
}

// publish puts one version of a package in the registry and answers how
// settings name it.
func (c *company) publish(version string) (config.Module, []byte) {
	c.t.Helper()
	return c.publishes("tracker", version, nil)
}

// publishes is publish for one of the definitions there are, with the program its
// package brings.
func (c *company) publishes(name, version string, program []byte) (config.Module, []byte) {
	c.t.Helper()
	definition, err := os.ReadFile("../testdata/" + name + ".yaml")
	if err != nil {
		c.t.Fatal(err)
	}
	written := regexp.MustCompile(`(?m)^version: .*$`).ReplaceAll(definition, []byte("version: "+version))
	archive, err := pack.Write(pack.Files{Definition: written, Program: program, Logo: []byte("<svg/>"),
		Readme: []byte("# Tracker\n"), Licence: []byte("MIT\n")})
	if err != nil {
		c.t.Fatal(err)
	}
	m := config.Module{Source: "registry.example.com/acme/crewlet-" + name, Version: version, Digest: pack.Digest(archive)}
	c.registry[m.Source+"@"+m.Digest] = archive
	c.tags[m.Source+":"+version], c.tags[m.Source+":latest"] = m.Digest, m.Digest
	return m, archive
}

func reads(t *testing.T, p *modulekeep.Packages, m config.Module) {
	t.Helper()
	d, err := p.Definition(t.Context(), "tracker", m)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if d.Version != m.Version {
		t.Errorf("read version %q, want %q", d.Version, m.Version)
	}
}

func refuses(t *testing.T, p *modulekeep.Packages, m config.Module, says ...string) {
	t.Helper()
	d, err := p.Definition(t.Context(), "tracker", m)
	if err == nil {
		t.Fatalf("read %+v, want a refusal", d)
	}
	for _, want := range says {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("says %q, want %q in it", err, want)
		}
	}
}

func keeps(t *testing.T, p *modulekeep.Packages, m config.Module) {
	t.Helper()
	if err := p.Keep(t.Context(), map[string]config.Module{"tracker": m}); err != nil {
		t.Fatal(err)
	}
}

// AN INSTALLED MODULE NEEDS NO REGISTRY: a second node reads the company's copy.
func TestAKeptPackageIsReadWithTheRegistryGone(t *testing.T) {
	c := newCompany(t)
	s, _ := c.publish("2.1.0")
	first := c.node()
	reads(t, first, s)
	if len(c.rows) != 0 || c.uploads != 0 {
		t.Fatal("a package that was only looked at is kept")
	}
	for range 2 {
		keeps(t, first, s)
	}
	if c.uploads != 1 || c.fetches != 1 {
		t.Errorf("fetched %d times and uploaded %d, want once each", c.fetches, c.uploads)
	}
	c.registryAway = errors.New("gone")
	reads(t, c.node(), s)
	if c.fetches != 1 {
		t.Errorf("asked the registry %d times, want the one of the install", c.fetches)
	}
}

// WHAT A PERSON IS SHOWN IS THE PACKAGE'S OWN, of the very version the settings
// name, and it is there as long as the definition is.
func TestAModulesPageIsReadFromItsPackage(t *testing.T) {
	c := newCompany(t)
	s, _ := c.publish("2.1.0")
	n := c.node()
	keeps(t, n, s)
	c.registryAway, c.storeAway = errors.New("gone"), errors.New("gone")
	for _, p := range []*modulekeep.Packages{n, c.restarted(n)} {
		page, err := p.Page(t.Context(), s)
		if err != nil {
			t.Fatal(err)
		}
		if want := (modulekeep.Page{Logo: "<svg/>", Readme: "# Tracker\n", Licence: "MIT"}); page != want {
			t.Errorf("read %+v, want %+v", page, want)
		}
	}
	if page, err := c.node().Page(t.Context(), s); err == nil {
		t.Errorf("a node that reaches no copy shows %+v", page)
	}
}

// A PROGRAM IS READ FROM THE PACKAGE THE SETTINGS NAME, whole, and a package that
// holds none is not one with an empty program.
func TestAProgramIsReadFromItsPackage(t *testing.T) {
	c := newCompany(t)
	wasm := []byte("\x00asm\x01\x00\x00\x00 and its sections")
	with, _ := c.publishes("meter", "2.1.0", wasm)
	without, _ := c.publish("2.1.0")
	n := c.node()
	keeps(t, n, with)
	keeps(t, n, without)
	c.registryAway = errors.New("gone")
	file, err := n.Program(t.Context(), with)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(file); err != nil || !bytes.Equal(got, wasm) {
		t.Errorf("read %q, %v", got, err)
	}
	if file, err = n.Program(t.Context(), without); err == nil {
		t.Errorf("a package without a program opened %v", file)
	}
}

// A NODE STARTS WITH ITS OWN COPY while neither the log nor the object store is
// up, and one that never had it says which of them it could not reach.
func TestANodeStartsFromItsOwnCopy(t *testing.T) {
	c := newCompany(t)
	s, _ := c.publish("2.1.0")
	n := c.node()
	reads(t, n, s)
	keeps(t, n, s)
	away := errors.New("no route to it")
	c.registryAway, c.storeAway = away, away
	reads(t, c.restarted(n), s)
	refuses(t, c.node(), s, "the company's object store", "no route to it")
	c.storeAway, c.rowsAway = nil, away
	reads(t, c.restarted(n), s)
	refuses(t, c.node(), s, "the company's object store", "no route to it")
	if c.fetches != 1 {
		t.Errorf("asked the registry %d times: a store that doesn't answer is not one that has nothing", c.fetches)
	}
}

func TestAPackageThatCannotBeKeptIsNotSaidToBe(t *testing.T) {
	c := newCompany(t)
	s, _ := c.publish("2.1.0")
	n := c.node()
	reads(t, n, s)
	c.storeAway = errors.New("no route to it")
	if err := n.Keep(t.Context(), map[string]config.Module{"tracker": s}); !errors.Is(err, config.ErrModuleUnavailable) ||
		!strings.Contains(err.Error(), "no route to it") || len(c.rows) != 0 {
		t.Errorf("says %v, with %d rows", err, len(c.rows))
	}
}

// A COPY THE STORE LOST IS FETCHED AGAIN where it was published, by the digest.
func TestALostCopyComesFromTheRegistryAgain(t *testing.T) {
	c := newCompany(t)
	s, _ := c.publish("2.1.0")
	keeps(t, c.node(), s)
	for _, row := range c.rows {
		if err := c.backend.Delete(t.Context(), row.Object.Key.Name()); err != nil {
			t.Fatal(err)
		}
	}
	reads(t, c.node(), s)
	s.Source = ""
	refuses(t, c.node(), s, "added as a file", "add the file again")
}

func TestADamagedCopyOnTheNodeIsReadElsewhere(t *testing.T) {
	c := newCompany(t)
	s, archive := c.publish("2.1.0")
	n := c.node()
	reads(t, n, s)
	files, err := filepath.Glob(filepath.Join(n.Dir, "*"))
	if err != nil || len(files) != 1 {
		t.Fatalf("the node's folder holds %v, %v", files, err)
	}
	if err := os.WriteFile(files[0], archive[:len(archive)-1], 0o600); err != nil {
		t.Fatal(err)
	}
	reads(t, c.restarted(n), s)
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
	_, archive := c.publish("1.0.0")
	clear(c.registry)
	n := c.node()
	digest, d, files, err := n.Add(archive)
	if err != nil || d.Version != "1.0.0" || string(files.Readme) != "# Tracker\n" {
		t.Fatalf("added %+v, %q, %v", d, files.Readme, err)
	}
	s := config.Module{Version: "1.0.0", Digest: digest}
	refuses(t, c.node(), s, "added as a file")
	keeps(t, n, s)
	reads(t, c.node(), s)
	if _, _, _, err := n.Add(archive[:10]); err == nil {
		t.Error("a file that is no package was added")
	}
}

func TestTheNodesFolderKeepsWhatIsInUse(t *testing.T) {
	c := newCompany(t)
	used, _ := c.publish("1.0.0")
	old, _ := c.publish("2.0.0")
	fresh, _ := c.publish("3.0.0")
	n := c.node()
	if swept, err := n.Sweep(nil, time.Now()); err != nil || swept != 0 {
		t.Errorf("a node without a folder swept %d, %v", swept, err)
	}
	for _, s := range []config.Module{used, old, fresh} {
		reads(t, n, s)
	}
	path := func(s config.Module) string {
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
	swept, err := n.Sweep(map[string]config.Module{"tracker": used}, time.Now().Add(-24*time.Hour))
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
		refuses(t, c.node(), config.Module{Version: "1.0.0", Digest: digest}, "64 hex digits")
	}
	if c.fetches != 0 {
		t.Errorf("asked the registry %d times", c.fetches)
	}
}

// A PACKAGE GOES 400 DAYS AFTER THE SETTINGS STOPPED NAMING IT, and naming it
// again in that time takes it back.
func TestThePackagesTheSettingsNameAreKept(t *testing.T) {
	c := newCompany(t)
	c.now = time.Date(2031, 3, 3, 9, 0, 0, 0, time.UTC)
	n := c.node()
	named, _ := c.publish("1.0.0")
	dropped, _ := c.publish("2.0.0")
	keeps(t, n, named)
	keeps(t, n, dropped)
	current := map[string]config.Module{"tracker": named}
	row := func(m config.Module) (artifactsdomain.ModulePackage, bool) {
		r, ok := c.rows[objstore.Hash(strings.TrimPrefix(m.Digest, "sha256:"))]
		return r, ok
	}
	settle := func(current map[string]config.Module, cutoff time.Time, want int64) {
		t.Helper()
		if removed, err := n.Settle(t.Context(), current, cutoff); err != nil || removed != want {
			t.Fatalf("removed %d, %v; want %d", removed, err, want)
		}
	}
	settle(current, c.now.Add(-time.Hour), 0)
	if r, _ := row(named); !r.ReleasedAt.IsZero() {
		t.Error("the package the settings name was let go")
	}
	if r, _ := row(dropped); !r.ReleasedAt.Equal(c.now) {
		t.Errorf("the package they stopped naming was let go at %s, want %s", r.ReleasedAt, c.now)
	}
	settle(map[string]config.Module{"tracker": named, "older": dropped}, c.now, 0)
	if r, _ := row(dropped); !r.ReleasedAt.IsZero() {
		t.Error("a package named again is still let go")
	}
	settle(current, c.now.Add(-time.Hour), 0)
	settle(current, c.now.Add(-time.Hour), 0)
	settle(current, c.now, 1)
	if _, ok := row(dropped); ok {
		t.Error("a package let go long ago is still kept")
	}
	if _, ok := row(named); !ok {
		t.Error("the package the settings name was removed")
	}
	// HOWEVER MANY THERE ARE: a page of them is one here.
	for _, version := range []string{"3.0.0", "4.0.0"} {
		m, _ := c.publish(version)
		keeps(t, n, m)
	}
	settle(current, c.now.Add(-time.Hour), 0)
	settle(current, c.now, 2)
	c.rowsAway = errors.New("no route to it")
	if _, err := n.Settle(t.Context(), current, c.now); !errors.Is(err, c.rowsAway) {
		t.Errorf("rows that can't be read settle with %v", err)
	}
}

// A PROCESS THAT REACHES ONLY SOME PLACES says which it lacks: a node that is
// starting has its folder alone, and a command beside a stopped one has no
// object store.
func TestAPlaceThatIsNotThereIsPassedOver(t *testing.T) {
	c := newCompany(t)
	m, _ := c.publish("1.0.0")
	starting := &modulekeep.Packages{Dir: t.TempDir(), Log: slog.New(slog.DiscardHandler)}
	refuses(t, starting, m, "no copy of its package yet")
	command := &modulekeep.Packages{Dir: starting.Dir, Registry: c, Log: starting.Log}
	reads(t, command, m)
	reads(t, starting, m)
	if err := command.Keep(t.Context(), map[string]config.Module{"tracker": m}); err == nil {
		t.Error("a command that reaches no object store kept a package")
	}
	file, _ := c.publish("2.0.0")
	file.Source = ""
	refuses(t, command, file, "added as a file", "running nodes")
}

// WHAT SOMEBODY TYPES IS A VERSION, and what the settings keep is the digest it
// had then and the version the package says.
func TestAnAddressIsLookedUpOnce(t *testing.T) {
	c := newCompany(t)
	want, _ := c.publish("2.1.0")
	n := c.node()
	for _, version := range []string{":2.1.0", ":latest", "@" + want.Digest, ":2.1.0@" + want.Digest} {
		got, d, err := n.Look(t.Context(), want.Source+version)
		if err != nil || got != want || d.Version != "2.1.0" {
			t.Errorf("%s is %+v (%v), want %+v", version, got, err, want)
		}
	}
	if len(c.rows) != 0 {
		t.Error("a module that was only looked at is kept")
	}
	if _, _, err := n.Look(t.Context(), want.Source+":9.9.9"); !errors.Is(err, registry.ErrNotFound) {
		t.Errorf("a version nobody published says %v", err)
	}
}

// A FILE IS THE COMPANY'S AS SOON AS ONE NODE TOOK IT: the change that installs
// it may reach another.
func TestATakenFileIsReadByEveryNode(t *testing.T) {
	c := newCompany(t)
	_, archive := c.publish("2.1.0")
	c.registry = map[string][]byte{}
	m, _, err := c.node().Take(t.Context(), archive)
	if err != nil {
		t.Fatal(err)
	}
	reads(t, c.node(), m)

	c.rows, c.storeAway = map[objstore.Hash]artifactsdomain.ModulePackage{}, errors.New("the bucket is gone")
	if _, _, err := c.node().Take(t.Context(), archive); !errors.Is(err, modulekeep.ErrNotKept) ||
		!strings.Contains(err.Error(), "the bucket is gone") {
		t.Errorf("a file the store refused says %v", err)
	}
}
