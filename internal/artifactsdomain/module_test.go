package artifactsdomain_test

import (
	"errors"
	"testing"

	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/module/pack"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
)

// packageOf is one upload of a package holding content.
func packageOf(content, upload string) objstore.Object {
	return objstore.Object{Key: keyOf("package/" + upload), Hash: objstore.HashOf([]byte(content)),
		Size: int64(len(content))}
}

// kept is the package n holds under hash, and false for none.
func (n *node) kept(hash objstore.Hash) (artifactsdomain.ModulePackage, bool) {
	n.t.Helper()
	p, err := n.reader.Module(n.t.Context(), hash, statelog.Freshness{Level: statelog.ReadSession})
	if errors.Is(err, artifactsdomain.ErrModuleNotKept) {
		return p, false
	}
	if err != nil {
		n.t.Fatalf("read package %s: %v", hash, err)
	}
	return p, true
}

// must fails the test where a write failed.
func must(t *testing.T, what string) func(artifactsdomain.Written, error) {
	return func(_ artifactsdomain.Written, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
}

// later is an instant after anything a test writes, and long before one.
var (
	later  = monday.AddDate(100, 0, 0)
	before = monday.AddDate(-100, 0, 0)
)

// A PACKAGE IS ONE ROW AND ONE OBJECT, however often it is uploaded: a second
// node's upload of the same bytes leaves the row on the object readers hold.
func TestAPackageUploadedTwiceKeepsItsFirstObject(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	first, second := packageOf("stripe 2.1.0", "first"), packageOf("stripe 2.1.0", "second")
	must(t, "keep")(n.writer.KeepModule(t.Context(), admin(), first))
	must(t, "keep again")(n.writer.KeepModule(t.Context(), admin(), second))
	if got, ok := n.kept(first.Hash); !ok || got.Object != first || !got.ReleasedAt.IsZero() || got.KeptAt.IsZero() {
		t.Errorf("kept %+v (%v), want %+v", got, ok, first)
	}
	all, err := n.reader.Modules(t.Context(), "", statelog.Freshness{Level: statelog.ReadSession})
	if err != nil || len(all) != 1 {
		t.Errorf("keeps %+v, %v", all, err)
	}
	// AND AFTER A RELEASE, which the second upload takes back.
	must(t, "release")(n.writer.ReleaseModule(t.Context(), admin(), first.Hash))
	must(t, "keep once more")(n.writer.KeepModule(t.Context(), admin(), second))
	if got, _ := n.kept(first.Hash); got.Object != first || !got.ReleasedAt.IsZero() {
		t.Errorf("a released package kept again reads %+v, want %+v held", got, first)
	}
}

// ONLY A PACKAGE LET GO LONG ENOUGH AGO IS REMOVED: one the settings name, and
// one they stopped naming since the cutoff, both stay.
func TestAPackageGoesOnlyOnceItWasReleasedLongEnough(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	p := packageOf("stripe 2.1.0", "one")
	must(t, "keep")(n.writer.KeepModule(t.Context(), admin(), p))
	must(t, "remove a held one")(n.writer.RemoveModule(t.Context(), admin(), p.Hash, later))
	if _, ok := n.kept(p.Hash); !ok {
		t.Fatal("a package the settings name was removed")
	}
	must(t, "release")(n.writer.ReleaseModule(t.Context(), admin(), p.Hash))
	released, _ := n.kept(p.Hash)
	if released.ReleasedAt.IsZero() {
		t.Fatal("a released package doesn't say when")
	}
	must(t, "release again")(n.writer.ReleaseModule(t.Context(), admin(), p.Hash))
	if again, _ := n.kept(p.Hash); !again.ReleasedAt.Equal(released.ReleasedAt) {
		t.Errorf("a second release moved the first from %s to %s", released.ReleasedAt, again.ReleasedAt)
	}
	must(t, "remove too soon")(n.writer.RemoveModule(t.Context(), admin(), p.Hash, before))
	if _, ok := n.kept(p.Hash); !ok {
		t.Fatal("a package released since the cutoff was removed")
	}
	must(t, "hold")(n.writer.HoldModule(t.Context(), admin(), p.Hash))
	must(t, "remove one held again")(n.writer.RemoveModule(t.Context(), admin(), p.Hash, later))
	if got, ok := n.kept(p.Hash); !ok || !got.ReleasedAt.IsZero() {
		t.Fatalf("a package held again reads %+v (%v)", got, ok)
	}
	must(t, "release")(n.writer.ReleaseModule(t.Context(), admin(), p.Hash))
	must(t, "remove")(n.writer.RemoveModule(t.Context(), admin(), p.Hash, later))
	if got, ok := n.kept(p.Hash); ok {
		t.Errorf("a package released long ago is still kept: %+v", got)
	}
	if _, err := n.writer.HoldModule(t.Context(), admin(), p.Hash); !errors.Is(err, artifactsdomain.ErrModuleNotKept) {
		t.Errorf("holding a package that is gone says %v", err)
	}
}

// THE PAGES FOLLOW EACH OTHER BY HASH, so a reader that asks after the last one
// it read meets every package once.
func TestThePackagesAreReadAfterAHash(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	want := map[objstore.Hash]bool{}
	for _, content := range []string{"a", "b", "c"} {
		p := packageOf(content, content)
		must(t, "keep "+content)(n.writer.KeepModule(t.Context(), admin(), p))
		want[p.Hash] = true
	}
	var after objstore.Hash
	for left := len(want); left >= 0; left-- {
		page, err := n.reader.Modules(t.Context(), after, statelog.Freshness{Level: statelog.ReadSession})
		if err != nil || len(page) != left {
			t.Fatalf("after %q: %d packages, %v; want %d", after, len(page), err, left)
		}
		if left == 0 {
			break
		}
		if after = page[0].Object.Hash; !want[after] {
			t.Errorf("read %s, which was never kept or read before", after)
		}
		delete(want, after)
	}
}

// A REMOVAL DECIDED ON A NODE THAT IS BEHIND loses to the settings change that
// named the package again: the two arbitrate on one subject.
func TestAPackageNamedAgainOutlivesARemovalDecidedBehind(t *testing.T) {
	t.Parallel()
	log := openLog(t)
	a := newNode(t, log, openStore(t, "a.db"), "node-a")
	b := newNode(t, log, openStore(t, "b.db"), "node-b")
	p := packageOf("stripe 2.1.0", "one")
	must(t, "keep")(a.writer.KeepModule(t.Context(), admin(), p))
	must(t, "release")(a.writer.ReleaseModule(t.Context(), admin(), p.Hash))
	b.drain()
	must(t, "hold on a")(a.writer.HoldModule(t.Context(), admin(), p.Hash))
	must(t, "remove on b")(b.writer.RemoveModule(t.Context(), admin(), p.Hash, later))
	a.drain()
	b.drain()
	for name, n := range map[string]*node{"a": a, "b": b} {
		if got, ok := n.kept(p.Hash); !ok || !got.ReleasedAt.IsZero() {
			t.Errorf("node %s holds %+v (%v)", name, got, ok)
		}
	}
	replay := newNode(t, log, openStore(t, "replay.db"), "node-c")
	replay.drain()
	want := a.table("module_packages")
	if want == "" {
		t.Fatal("the compared rows are empty, so the comparison proves nothing")
	}
	if b.table("module_packages") != want || replay.table("module_packages") != want {
		t.Errorf("the rows differ:\n a: %s\n b: %s\n replayed: %s", want, b.table("module_packages"),
			replay.table("module_packages"))
	}
}

func TestAnObjectThatIsNoPackageIsNeverKept(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	large, empty, stale := packageOf("x", "large"), packageOf("", "empty"), packageOf("x", "stale")
	large.Size = pack.MaxArchive + 1
	stale.Key = keyAt("stale", monday.Add(-2*objstore.RecordWithin))
	for name, o := range map[string]objstore.Object{"past the bound": large, "empty": empty,
		"no object": {Hash: objstore.HashOf([]byte("x")), Size: 1}} {
		if _, err := n.writer.KeepModule(t.Context(), admin(), o); !errors.Is(err, artifactsdomain.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := n.writer.KeepModule(t.Context(), admin(), stale); !errors.Is(err, artifactsdomain.ErrUploadStale) {
		t.Errorf("an old upload: %v", err)
	}
	for _, hash := range []objstore.Hash{"", "../x", "sha256:00"} {
		if _, err := n.writer.HoldModule(t.Context(), admin(), hash); !errors.Is(err, artifactsdomain.ErrInvalid) {
			t.Errorf("%q: %v", hash, err)
		}
	}
}

// A KEEP NAMES THE OBJECT ITS ROW NAMES (ADR-0082), spelled as the walk spells
// it, and a removal and every other kind's record name none.
func TestAKeptPackageNamesItsObjectToABackup(t *testing.T) {
	t.Parallel()
	n := newHarness(t)
	p := packageOf("stripe 2.1.0", "one")
	must(t, "keep")(n.writer.KeepModule(t.Context(), admin(), p))
	records := artifactsdomain.ModulePackageReferences.Records
	at := func(seq uint64) []byte {
		t.Helper()
		_, payload, _, ok, err := statelog.VerifiedLog{Log: n.log, Verifier: n.verifier}.At(t.Context(), seq)
		if err != nil || !ok {
			t.Fatalf("read the log at %d: ok %v, %v", seq, ok, err)
		}
		return payload
	}
	got, err := records(at(1))
	want := objstore.RecordReference{NamedBy: string(p.Hash), Object: p, Names: true}
	if err != nil || len(got) != 1 || got[0] != want {
		t.Fatalf("the record names %+v, %v; want %+v", got, err, want)
	}
	if walked := n.references(artifactsdomain.ModulePackageReferences); len(walked) != 1 || walked[want.NamedBy] != p {
		t.Errorf("the walk finds %+v, and the record said %+v", walked, want)
	}
	must(t, "release")(n.writer.ReleaseModule(t.Context(), admin(), p.Hash))
	if walked := n.references(artifactsdomain.ModulePackageReferences); len(walked) != 1 {
		t.Errorf("a released package no longer keeps its object: %+v", walked)
	}
	must(t, "remove")(n.writer.RemoveModule(t.Context(), admin(), p.Hash, later))
	for _, seq := range []uint64{2, 3} {
		if got, err := records(at(seq)); err != nil || got != nil {
			t.Errorf("record %d names %+v, %v; want none", seq, got, err)
		}
	}
	if got, err := artifactsdomain.BrandFileReferences.Records(at(1)); err != nil || got != nil {
		t.Errorf("a package reads as a brand file: %+v, %v", got, err)
	}
}
