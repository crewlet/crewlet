package storeindex_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/module/asks"
	"github.com/crewlet/crewlet/internal/module/pack"
	"github.com/crewlet/crewlet/internal/module/registry"
	"github.com/crewlet/crewlet/internal/module/storeindex"
)

const (
	source = "registry.example.com/acme/tracker"
	listAt = "registry.example.com/acme/store"
)

// shelf is a registry: what stands under each tag, and every file by digest.
type shelf struct {
	tags    map[string]string
	files   map[string][]byte
	away    error
	fetched int
	// answers holds every question until it is closed, where there is one.
	answers chan struct{}
}

func (s *shelf) Resolve(ctx context.Context, r registry.Reference) (string, error) {
	if s.answers != nil {
		select {
		case <-s.answers:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	if digest, ok := s.tags[r.String()]; ok || s.away != nil {
		return digest, s.away
	}
	return "", registry.ErrNotFound
}

func (s *shelf) Fetch(_ context.Context, _ registry.Reference, digest string) ([]byte, error) {
	s.fetched++
	if file, ok := s.files[digest]; ok || s.away != nil {
		return file, s.away
	}
	return nil, registry.ErrNotFound
}

// Find counts as no fetch: what it asks is whether one would do.
func (s *shelf) Find(_ context.Context, _ registry.Reference, digest string) error {
	if _, ok := s.files[digest]; ok || s.away != nil {
		return s.away
	}
	return registry.ErrNotFound
}

func (s *shelf) put(tag string, file []byte) string {
	digest := pack.Digest(file)
	s.tags[tag], s.files[digest] = digest, file
	return digest
}

func newShelf() *shelf { return &shelf{tags: map[string]string{}, files: map[string][]byte{}} }

// published is the tracker at version, with each pair of edits made to it.
func (s *shelf) published(t *testing.T, version string, edits ...string) string {
	t.Helper()
	definition, err := os.ReadFile("../testdata/tracker.yaml")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.NewReplacer(append(edits, "version: 1.4.0", "version: "+version)...).Replace(string(definition))
	return s.packed(t, version, pack.Files{Definition: []byte(text)})
}

func (s *shelf) packed(t *testing.T, version string, files pack.Files) string {
	t.Helper()
	files.Logo, files.Readme = []byte("<svg/>"), []byte("# T\n")
	if files.Licence == nil {
		files.Licence = []byte("MIT\n")
	}
	archive, err := pack.Write(files)
	if err != nil {
		t.Fatal(err)
	}
	return s.put(source+":"+version, archive)
}

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func newKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return public, private
}

var monday = time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)

// built is the list of a store that names the given versions of the tracker.
func built(t *testing.T, s *shelf, at time.Time, versions ...string) *storeindex.Index {
	t.Helper()
	entry := "publisher: Acme\nsource: " + source + "\nversions:\n"
	for _, v := range versions {
		entry += "  " + v + ": {published: 2026-12-14, digest: \"" + s.published(t, v) + "\"}\n"
	}
	index, err := storeindex.Build(t.Context(), fstest.MapFS{"tracker.yaml": {Data: []byte(entry)}}, s, programs{}, at, storeindex.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return index
}

func sealed(t *testing.T, index *storeindex.Index, key ed25519.PrivateKey) []byte {
	t.Helper()
	file, err := storeindex.Seal(index, key)
	if err != nil {
		t.Fatal(err)
	}
	return file
}

// WHAT A PAGE SHOWS IS READ OUT OF THE PACKAGE, the newest one's words over all.
func TestAListIsBuiltFromThePackages(t *testing.T) {
	t.Parallel()
	index := built(t, newShelf(), monday, "1.9.0", "1.10.0", "2.0.0-rc.1", "1.10.0-beta")
	if len(index.Modules) != 1 {
		t.Fatalf("%d modules", len(index.Modules))
	}
	e := index.Modules[0]
	var order []string
	for _, v := range e.Versions {
		order = append(order, v.Version)
	}
	if got := strings.Join(order, " "); got != "2.0.0-rc.1 1.10.0 1.10.0-beta 1.9.0" {
		t.Errorf("the versions stand as %s", got)
	}
	newest, ok := e.Newest()
	if !ok || newest.Version != "1.10.0" || newest.Source != source || len(newest.Asks.Hosts) == 0 {
		t.Errorf("the newest is %+v", newest)
	}
	if e.Name != "tracker" || e.Title != "Acme Tracker" || e.Publisher != "Acme" || e.Logo != "<svg/>" || e.Category != "work" ||
		e.Readme != "# T\n" || e.Licence != "MIT" || newest.Published.Day() != 14 {
		t.Errorf("the entry is %+v", e)
	}
	for i := range e.Versions {
		e.Versions[i].Format = 99
	}
	if v, ok := e.Newest(); ok {
		t.Errorf("a version for a newer engine is offered: %+v", v)
	}
}

func TestAStoreThatListsWhatIsNotThereIsNotBuilt(t *testing.T) {
	t.Parallel()
	s := newShelf()
	digest := s.published(t, "1.4.0")
	none := "sha256:" + strings.Repeat("0", 64)
	for says, file := range map[string]string{
		"no such public package":         "publisher: Acme\nsource: " + source + "\nversions: {1.4.0: {published: 2026-12-14, digest: \"" + none + "\"}}\n",
		"the package says it is":         "publisher: Acme\nsource: " + source + "\nversions: {1.5.0: {published: 2026-12-14, digest: \"" + digest + "\"}}\n",
		"is no digest":                   "publisher: Acme\nsource: " + source + "\nversions: {1.4.0: {published: 2026-12-14, digest: latest}}\n",
		"needs a publisher":              "source: " + source + "\nversions: {1.4.0: {published: 2026-12-14, digest: \"" + digest + "\"}}\n",
		"a digest, a day":                "publisher: Acme\nsource: " + source + "\nversions: {1.4.0: {digest: \"" + digest + "\"}}\n",
		"list it under versions":         "publisher: Acme\nsource: " + source + ":1.4.0\nversions: {1.4.0: {published: 2026-12-14, digest: \"" + digest + "\"}}\n",
		"field licence not found in typ": "publisher: Acme\nlicence: MIT\nsource: " + source + "\nversions: {1.4.0: {published: 2026-12-14, digest: \"" + digest + "\"}}\n",
	} {
		synctest.Test(t, func(t *testing.T) {
			_, err := storeindex.Build(t.Context(), fstest.MapFS{"tracker.yaml": {Data: []byte(file)}}, s, programs{}, monday, storeindex.Options{})
			if err == nil || !strings.Contains(err.Error(), says) || !strings.Contains(err.Error(), "tracker") {
				t.Errorf("%q says %v", says, err)
			}
		})
	}
}

// A LIST NO PAGE COULD SHOW is refused where it is made and where it is read.
func TestAListAPageCannotShowIsNoList(t *testing.T) {
	t.Parallel()
	_, private := newKey(t)
	for says, spoil := range map[string]func(*storeindex.Index){
		"listed twice":   func(x *storeindex.Index) { x.Modules = append(x.Modules, x.Modules[0]) },
		"in no category": func(x *storeindex.Index) { x.Modules[0].Category = "toys" },
	} {
		index := built(t, newShelf(), monday, "1.4.0")
		spoil(index)
		if _, err := storeindex.Seal(index, private); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("a list with a module %s says %v", says, err)
		}
	}
}

// NOTHING OF AN UNSIGNED LIST IS READ, whatever part of it was changed.
func TestOnlyASignedListIsRead(t *testing.T) {
	t.Parallel()
	public, private := newKey(t)
	stranger, strangers := newKey(t)
	index := built(t, newShelf(), monday, "1.4.0")
	file := sealed(t, index, private)
	if got, err := storeindex.Open(file, []ed25519.PublicKey{stranger, public}); err != nil || got.Modules[0].Name != "tracker" {
		t.Fatalf("a signed list: %v", err)
	}
	first, list, _ := bytes.Cut(file, []byte("\n"))
	changed := append(append(bytes.Clone(first), '\n'), bytes.Replace(list, []byte("Acme Tracker"), []byte("Evil Tracker"), 1)...)
	for name, tc := range map[string]struct {
		file []byte
		err  error
	}{
		"a changed list":        {changed, storeindex.ErrSignature},
		"a stranger's":          {sealed(t, index, strangers), storeindex.ErrSignature},
		"a list with no header": {list, nil},
		"nothing":               {nil, nil},
	} {
		got, err := storeindex.Open(tc.file, []ed25519.PublicKey{public})
		if err == nil || got != nil || tc.err != nil && !errors.Is(err, tc.err) {
			t.Errorf("%s is read as %+v (%v)", name, got, err)
		}
	}
	// THE SAME BYTES SIGNED AS SOMETHING ELSE are no list.
	bare := []byte("crewlet-module-index-v1 " + b64(ed25519.Sign(private, list)) + "\n" + string(list))
	if _, err := storeindex.Open(bare, []ed25519.PublicKey{public}); !errors.Is(err, storeindex.ErrSignature) {
		t.Errorf("a signature over other bytes than a list's says %v", err)
	}
}

// WHAT AN OLDER BUILD'S LIST DOESN'T SAY A MODULE ASKS FOR is nothing asked for, which a
// page draws as an empty list; and what a list says is read as it was made.
func TestAnOlderBuildsListAsksForNothingItDidNotKnow(t *testing.T) {
	t.Parallel()
	public, private := newKey(t)
	index := built(t, newShelf(), monday, "1.4.0")
	made := index.Modules[0].Versions[0].Asks
	read := func(file []byte) asks.Asks {
		t.Helper()
		got, err := storeindex.Open(file, []ed25519.PublicKey{public})
		if err != nil {
			t.Fatal(err)
		}
		return got.Modules[0].Versions[0].Asks
	}
	file := sealed(t, index, private)
	if got := read(file); !reflect.DeepEqual(got, made) {
		t.Errorf("a list says\n%+v\nand was made with\n%+v", got, made)
	}
	_, list, _ := bytes.Cut(file, []byte("\n"))
	git, err := json.Marshal(made.Git)
	if err != nil {
		t.Fatal(err)
	}
	older := bytes.Replace(list, []byte(`"git":`+string(git)+`,`), nil, 1)
	if len(older) == len(list) {
		t.Fatalf("the list has no word of git's hosts:\n%s", list)
	}
	older = append([]byte("crewlet-module-index-v1 "+b64(ed25519.Sign(private, append([]byte("crewlet-module-index-v1\n"), older...)))+"\n"), older...)
	made.Git = []string{}
	if got := read(older); !reflect.DeepEqual(got, made) {
		t.Errorf("an older build's list says\n%+v\nwant\n%+v", got, made)
	}
}

func TestAListInANewerFormatSaysSo(t *testing.T) {
	t.Parallel()
	public, private := newKey(t)
	list := []byte(`{"format": 2, "modules": {"now": "a map"}}`)
	file := []byte("crewlet-module-index-v1 " + b64(ed25519.Sign(private, append([]byte("crewlet-module-index-v1\n"), list...))) +
		"\n" + string(list))
	if _, err := storeindex.Open(file, []ed25519.PublicKey{public}); err == nil || !strings.Contains(err.Error(), "a newer engine reads it") {
		t.Errorf("it says %v", err)
	}
}

// THE LIST IS ASKED FOR ONCE AN HOUR, and one that can't be read again is shown
// as it was, saying why.
func TestAListIsKeptForAnHourAndOutlivesItsRegistry(t *testing.T) {
	t.Parallel()
	public, private := newKey(t)
	s, now := newShelf(), monday
	s.put(listAt+":latest", sealed(t, built(t, s, monday, "1.4.0"), private))
	r, err := storeindex.NewReader(listAt, []ed25519.PublicKey{public}, s)
	if err != nil {
		t.Fatal(err)
	}
	r.SetNow(func() time.Time { return now })
	read := func(version, late string) {
		t.Helper()
		got, err := r.Read(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if v, _ := got.Modules[0].Newest(); v.Version != version {
			t.Errorf("it offers %s, want %s", v.Version, version)
		}
		if (got.Late == nil) != (late == "") || got.Late != nil && !strings.Contains(got.Late.Error(), late) {
			t.Errorf("it is late for %v, want %q", got.Late, late)
		}
	}
	s.fetched = 0
	read("1.4.0", "")
	s.put(listAt+":latest", sealed(t, built(t, s, monday.Add(time.Hour), "1.4.0", "1.5.0"), private))
	now = now.Add(59 * time.Minute)
	read("1.4.0", "")
	now = now.Add(time.Minute)
	s.fetched = 0
	read("1.5.0", "")

	// UNCHANGED, it is not fetched again.
	now = now.Add(time.Hour)
	read("1.5.0", "")
	if s.fetched != 1 {
		t.Errorf("the file was fetched %d times, want once", s.fetched)
	}

	now, s.away = now.Add(time.Hour), errors.New("the registry is away")
	read("1.5.0", "the registry is away")
	s.away = nil
	read("1.5.0", "the registry is away")
	now = now.Add(10 * time.Second)
	read("1.5.0", "")

	// AN OLDER LIST, or one a stranger signed, replaces nothing.
	now = now.Add(time.Hour)
	s.put(listAt+":latest", sealed(t, built(t, s, monday, "1.4.0"), private))
	read("1.5.0", "an older list")
	_, strangers := newKey(t)
	now = now.Add(time.Hour)
	s.put(listAt+":latest", sealed(t, built(t, s, monday.Add(9*time.Hour), "9.9.9"), strangers))
	read("1.5.0", "isn't signed")
}

// WHOEVER ASKED FIRST MAY LEAVE: the list still arrives for the next, who waits
// on the same question.
func TestAListArrivesThoughItsAskerLeft(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		public, private := newKey(t)
		s := newShelf()
		s.put(listAt+":latest", sealed(t, built(t, s, monday, "1.4.0"), private))
		s.answers = make(chan struct{})
		r, err := storeindex.NewReader(listAt, []ed25519.PublicKey{public}, s)
		if err != nil {
			t.Fatal(err)
		}
		ask := func(ctx context.Context) chan error {
			answered := make(chan error, 1)
			go func() {
				_, err := r.Read(ctx)
				answered <- err
			}()
			synctest.Wait()
			return answered
		}
		leaving, leave := context.WithCancel(t.Context())
		first := ask(leaving)
		leave()
		if err := <-first; !errors.Is(err, context.Canceled) {
			t.Errorf("the one who left is told %v", err)
		}
		second := ask(t.Context())
		close(s.answers)
		if err := <-second; err != nil {
			t.Errorf("the one who stayed is told %v", err)
		}
	})
}

// A REGISTRY THAT NEVER ANSWERS holds nobody for good.
func TestARegistryThatHangsIsGivenUpOn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		public, _ := newKey(t)
		s := newShelf()
		s.answers = make(chan struct{})
		r, err := storeindex.NewReader(listAt, []ed25519.PublicKey{public}, s)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.Read(t.Context()); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a registry that never answers says %v", err)
		}
	})
}

func TestANodeThatReadsNoListSaysWhy(t *testing.T) {
	t.Parallel()
	public, _ := newKey(t)
	s := newShelf()
	r, err := storeindex.NewReader(storeindex.None, []ed25519.PublicKey{public}, s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Read(t.Context()); !errors.Is(err, storeindex.ErrNone) {
		t.Errorf("a node set to none says %v", err)
	}
	if r, err = storeindex.NewReader(listAt, []ed25519.PublicKey{public}, s); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Read(t.Context()); !errors.Is(err, registry.ErrNotFound) {
		t.Errorf("a list nobody published says %v", err)
	}
	if _, err := storeindex.NewReader("https://example.com/list", nil, s); err == nil {
		t.Error("a web address is taken for a registry's")
	}
}

func TestKeysAreReadAsOpenSSLWritesThem(t *testing.T) {
	t.Parallel()
	public, private := newKey(t)
	other, _ := newKey(t)
	var file []byte
	for _, k := range []ed25519.PublicKey{other, public} {
		der, err := x509.MarshalPKIXPublicKey(k)
		if err != nil {
			t.Fatal(err)
		}
		file = append(file, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})...)
	}
	if keys, err := storeindex.ParseKeys(file); err != nil || len(keys) != 2 || !keys[1].Equal(public) {
		t.Errorf("two keys read as %d (%v)", len(keys), err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	if key, err := storeindex.ParseSigningKey(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})); err != nil || !key.Equal(private) {
		t.Errorf("the signing key: %v", err)
	}
	for _, bad := range []string{"", "words"} {
		if _, err := storeindex.ParseKeys([]byte(bad)); err == nil {
			t.Errorf("%q is read as keys", bad)
		}
		if _, err := storeindex.ParseSigningKey([]byte(bad)); err == nil {
			t.Errorf("%q is read as a signing key", bad)
		}
	}
}

// THE FILE OF KEYS READS, AND HOLDS ONE: a node doesn't start on a file that
// can't be read, and without a key it could take no list.
func TestTheEngineShipsAKeyForTheStoresList(t *testing.T) {
	t.Parallel()
	if keys, err := storeindex.Keys(); err != nil || len(keys) == 0 {
		t.Errorf("the engine ships %d keys (%v)", len(keys), err)
	}
}
