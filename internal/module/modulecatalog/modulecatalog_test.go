package modulecatalog_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/asks"
	"github.com/crewlet/crewlet/internal/module/modulecatalog"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/module/pack"
	"github.com/crewlet/crewlet/internal/module/registry"
)

const (
	source = "registry.example.com/acme/tracker"
	listAt = "registry.example.com/acme/catalog"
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

func (s *shelf) held(ctx context.Context) error {
	if s.answers == nil {
		return nil
	}
	select {
	case <-s.answers:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *shelf) Resolve(ctx context.Context, r registry.Reference) (string, error) {
	if err := s.held(ctx); err != nil {
		return "", err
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

func (s *shelf) FetchWithin(ctx context.Context, r registry.Reference, digest string, most int64) ([]byte, error) {
	if err := s.held(ctx); err != nil {
		return nil, err
	}
	file, err := s.Fetch(ctx, r, digest)
	if int64(len(file)) > most {
		return nil, errors.New("more than its size")
	}
	return file, err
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

func written(t *testing.T, v any) string {
	t.Helper()
	encoded, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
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

// built is the list of a catalog that names the given versions of the tracker.
func built(t *testing.T, s *shelf, at time.Time, versions ...string) *modulecatalog.Index {
	t.Helper()
	entry := "publisher: Acme\nsource: " + source + "\nversions:\n"
	for _, v := range versions {
		entry += "  " + v + ": {published: 2026-12-14, digest: \"" + s.published(t, v) + "\"}\n"
	}
	index, err := modulecatalog.Build(t.Context(), fstest.MapFS{"tracker.yaml": {Data: []byte(entry)}}, s, programs{}, at, modulecatalog.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return index
}

func sealed(t *testing.T, index *modulecatalog.Index, key ed25519.PrivateKey) []byte {
	t.Helper()
	return apart(t, index, key).List
}

func apart(t *testing.T, index *modulecatalog.Index, key ed25519.PrivateKey) *modulecatalog.Sealed {
	t.Helper()
	sealed, err := modulecatalog.Seal(index, key)
	if err != nil {
		t.Fatal(err)
	}
	return sealed
}

// keeps has s serve index as a catalog publishes it, its list and every file that it names.
func (s *shelf) keeps(t *testing.T, index *modulecatalog.Index, key ed25519.PrivateKey) {
	t.Helper()
	sealed := apart(t, index, key)
	for _, m := range sealed.Files {
		s.files[pack.Digest(m.Details)], s.files[pack.Digest(m.Logo)] = m.Details, m.Logo
	}
	s.put(listAt+":latest", sealed.List)
}

func reader(t *testing.T, s *shelf, key ed25519.PublicKey) *modulecatalog.Reader {
	t.Helper()
	r, err := modulecatalog.NewReader(listAt, []ed25519.PublicKey{key}, s)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// WHAT A PAGE SHOWS IS READ OUT OF THE PACKAGE, and the words are those of the version that
// is offered.
func TestAListIsBuiltFromThePackages(t *testing.T) {
	t.Parallel()
	s := newShelf()
	folder := catalog("1.9.0", s.published(t, "1.9.0", "title: Acme Tracker", "title: Old Tracker"), "1.10.0", s.published(t, "1.10.0"),
		"2.0.0-rc.1", s.published(t, "2.0.0-rc.1", "title: Acme Tracker", "title: Unfinished Tracker"), "1.10.0-beta", s.published(t, "1.10.0-beta"))
	index, err := modulecatalog.Build(t.Context(), folder, s, programs{}, monday, modulecatalog.Options{})
	if err != nil || len(index.Modules) != 1 {
		t.Fatalf("%v, %+v", err, index)
	}
	if got := strings.Join(versions(index), " "); got != "2.0.0-rc.1 1.10.0 1.10.0-beta 1.9.0" {
		t.Errorf("the versions stand as %s", got)
	}
	e := index.Modules[0]
	if e.Name != "tracker" || e.Title != "Acme Tracker" || e.Publisher != "Acme" || e.Logo != "<svg/>" || e.Category != "work" ||
		e.Readme != "# T\n" || e.Licence != "MIT" {
		t.Errorf("the entry is %+v", e)
	}
	for _, v := range e.Versions {
		if (v.Asks != nil) != (v.Version == "1.10.0") {
			t.Errorf("%s asks for %+v", v.Version, v.Asks)
		}
	}
}

// A LIST HAS WHAT EVERY MODULE IS SHOWN WITH, and a module's own page the rest: what is
// signed doesn't grow with a README or an old version.
func TestAListIsSmallAndNamesTheRest(t *testing.T) {
	t.Parallel()
	public, private := newKey(t)
	s := newShelf()
	suite := func(version string) string {
		definition, products := moduletest.Unbundled(strings.Replace(moduletest.Suite(), "version: 1.0.0", "version: "+version, 1))
		return s.packed(t, version, pack.Files{Definition: definition, Products: products, Program: []byte("\x00asm\x01\x00\x00\x00")})
	}
	digest := suite("1.0.0")
	folder := fstest.MapFS{"suite.yaml": catalog("1.0.0", digest, "0.9.0", suite("0.9.0"))["tracker.yaml"]}
	index, err := modulecatalog.Build(t.Context(), folder, s, programs{}, monday, modulecatalog.Options{})
	if err != nil {
		t.Fatal(err)
	}
	sealed := apart(t, index, private)
	for _, rest := range []string{"README", "readme", "# T", "<svg", "hosts", "0.9.0"} {
		if bytes.Contains(sealed.List, []byte(rest)) {
			t.Errorf("the list holds %q:\n%s", rest, sealed.List)
		}
	}
	s.keeps(t, index, private)
	r := reader(t, s, public)
	s.fetched = 0
	listing, err := r.Read(t.Context())
	if err != nil || s.fetched != 1 {
		t.Fatalf("the list took %d files: %v", s.fetched, err)
	}
	item, ok := listing.Module("suite")
	newest, offered := item.Newest()
	if !ok || !offered || newest.Version != "1.0.0" || newest.Source != source || newest.Digest != digest || newest.Published.Day() != 14 {
		t.Errorf("it offers %+v of %+v", newest, item)
	}
	var products []string
	for _, p := range index.Modules[0].Versions[0].Asks.Products {
		products = append(products, fmt.Sprint(p.Name, p.Title, p.Summary, p.Category))
	}
	for i, p := range newest.Products {
		if i >= len(products) || fmt.Sprint(p.Name, p.Title, p.Summary, p.Category) != products[i] {
			t.Errorf("a product reads %+v, want %q", p, products)
		}
	}
	if len(products) == 0 || len(newest.Products) != len(products) {
		t.Errorf("it has %d products of %d", len(newest.Products), len(products))
	}
	for range 2 {
		details, detailsErr := r.Details(t.Context(), item)
		logo, logoErr := r.Logo(t.Context(), item)
		if detailsErr != nil || logoErr != nil || details.Readme != "# T\n" || details.Licence != "MIT" || logo != "<svg/>" ||
			len(details.Versions) != 2 || written(t, details.Versions) != written(t, index.Modules[0].Versions) ||
			details.Asks(digest) != details.Versions[0].Asks || details.Asks("") != nil {
			t.Errorf("its page is %+v (%v) under %q (%v)", details, detailsErr, logo, logoErr)
		}
	}
	if s.fetched != 3 {
		t.Errorf("the list and a page seen twice took %d files, want 3", s.fetched)
	}
	if _, ok := listing.Module("notes"); ok {
		t.Error("it has a module nobody listed")
	}
}

// AN ENGINE THAT STOPS AT AN OLDER FORMAT is offered the same version out of a list as out of
// all there are.
func TestAListHasWhatEachEngineIsOffered(t *testing.T) {
	t.Parallel()
	release := func(version string, format int) modulecatalog.Release {
		return modulecatalog.Release{Version: version, Format: format}
	}
	for name, all := range map[string][]modulecatalog.Release{
		"one format":              {release("1.1.0", 1), release("1.0.0", 1)},
		"an unfinished one first": {release("2.0.0-rc.1", 1), release("1.0.0", 1)},
		"nothing finished":        {release("0.2.0-rc.1", 1), release("0.1.0-rc.1", 1)},
		"a newer format":          {release("3.0.0", 2), release("2.0.0", 1), release("1.0.0", 1)},
		"back to an older one":    {release("3.0.0", 1), release("2.0.0", 2), release("1.0.0", 1)},
		"finished in an older one alone": {release("3.0.0-rc.1", 3), release("2.0.0-rc.1", 2), release("1.1.0", 1),
			release("1.0.0", 1)},
	} {
		var listed []modulecatalog.Release
		for _, i := range modulecatalog.Offered(all) {
			listed = append(listed, all[i])
		}
		for format := range 5 {
			i, j := modulecatalog.Newest(all, format), modulecatalog.Newest(listed, format)
			if (i < 0) != (j < 0) || i >= 0 && all[i] != listed[j] {
				t.Errorf("%s: an engine of format %d is offered %d of %+v, and %d of %+v", name, format, i, all, j, listed)
			}
		}
		if len(listed) == len(all) {
			t.Errorf("%s: the list has every version", name)
		}
	}
}

// WHAT COMES WITH A MODULE is what comes with the version this engine installs, not with
// the one that the engine which made the list would. Mutation: list one module's products once.
func TestEachOfferHasItsOwnProducts(t *testing.T) {
	t.Parallel()
	public, private := newKey(t)
	s := newShelf()
	index := built(t, s, monday, "1.5.0", "1.4.0")
	all := index.Modules[0].Versions
	older := *all[0].Asks
	older.Products = []asks.Product{{Name: "tracker_forms", Title: "Acme Forms"}}
	all[0].Format, all[1].Asks = module.Format+1, &older
	s.keeps(t, index, private)
	listing, err := reader(t, s, public).Read(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	offer, ok := listing.Modules[0].Newest()
	if !ok || offer.Version != "1.4.0" || len(offer.Products) != 1 || offer.Products[0].Title != "Acme Forms" ||
		len(listing.Modules[0].Releases[0].Products) != 0 {
		t.Errorf("this engine is offered %+v of %+v", offer, listing.Modules[0].Releases)
	}
}

// A FILE THAT CAN'T BE HAD is not asked for by everybody who looks at the page, and is once
// its registry is back.
func TestAFileIsAskedForAgainOnceItsRegistryIsBack(t *testing.T) {
	t.Parallel()
	public, private := newKey(t)
	s, now := newShelf(), monday
	s.keeps(t, built(t, s, monday, "1.4.0"), private)
	r := reader(t, s, public)
	r.SetNow(func() time.Time { return now })
	listing, err := r.Read(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	s.away, s.fetched = errors.New("the registry is away"), 0
	for range 3 {
		if _, err := r.Logo(t.Context(), listing.Modules[0]); !errors.Is(err, s.away) {
			t.Errorf("it says %v", err)
		}
	}
	s.away = nil
	if _, err := r.Logo(t.Context(), listing.Modules[0]); err == nil || s.fetched != 1 {
		t.Errorf("asked %d times within ten seconds: %v", s.fetched, err)
	}
	now = now.Add(10 * time.Second)
	if logo, err := r.Logo(t.Context(), listing.Modules[0]); err != nil || logo != "<svg/>" {
		t.Errorf("once it is back: %q, %v", logo, err)
	}
}

// THE SIGNATURE HOLDS FOR A FILE THROUGH ITS DIGEST: whatever fetched it, other bytes are
// neither shown nor kept. Mutation: keep what was fetched as it came.
func TestAChangedFileIsRefused(t *testing.T) {
	t.Parallel()
	public, private := newKey(t)
	s, now := newShelf(), monday
	s.keeps(t, built(t, s, monday, "1.4.0"), private)
	r := reader(t, s, public)
	r.SetNow(func() time.Time { return now })
	listing, err := r.Read(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	item := listing.Modules[0]
	logo, details := s.files[item.Logo.Digest], s.files[item.Details.Digest]
	s.files[item.Logo.Digest] = []byte("<svg!>")
	s.files[item.Details.Digest] = bytes.Replace(details, []byte("MIT"), []byte("BSD"), 1)
	if got, err := r.Logo(t.Context(), item); got != "" || !errors.Is(err, registry.ErrOtherBytes) {
		t.Errorf("another logo reads %q (%v)", got, err)
	}
	if got, err := r.Details(t.Context(), item); got != nil || !errors.Is(err, registry.ErrOtherBytes) {
		t.Errorf("other details read %+v (%v)", got, err)
	}
	s.files[item.Logo.Digest], s.files[item.Details.Digest] = logo, details
	now = now.Add(10 * time.Second)
	_, logoErr := r.Logo(t.Context(), item)
	_, detailsErr := r.Details(t.Context(), item)
	if logoErr != nil || detailsErr != nil {
		t.Errorf("its own files are refused since: %v, %v", logoErr, detailsErr)
	}
}

// A REGISTRY CAN SEND ANYTHING, so what is asked for is no longer than the list says.
func TestAFileIsReadNoFurtherThanItsSize(t *testing.T) {
	t.Parallel()
	public, private := newKey(t)
	s := newShelf()
	s.keeps(t, built(t, s, monday, "1.4.0"), private)
	r := reader(t, s, public)
	listing, err := r.Read(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	item := listing.Modules[0]
	if item.Logo.Size != int64(len("<svg/>")) || item.Details.Size != int64(len(s.files[item.Details.Digest])) {
		t.Errorf("the list says its files are %d and %d bytes", item.Logo.Size, item.Details.Size)
	}
	s.files[item.Logo.Digest] = append(s.files[item.Logo.Digest], ' ')
	if _, err := r.Logo(t.Context(), item); err == nil || !strings.Contains(err.Error(), "more than its size") {
		t.Errorf("a longer one says %v", err)
	}
}

// MANY WHO LOOK AT ONE PAGE are one request. Mutation: ask for each.
func TestOneRequestServesEverybodyWhoWaits(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		public, private := newKey(t)
		s := newShelf()
		s.keeps(t, built(t, s, monday, "1.4.0"), private)
		r := reader(t, s, public)
		listing, err := r.Read(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		s.fetched, s.answers = 0, make(chan struct{})
		var all sync.WaitGroup
		for range 20 {
			all.Go(func() {
				if logo, err := r.Logo(t.Context(), listing.Modules[0]); err != nil || logo != "<svg/>" {
					t.Errorf("the logo reads %q (%v)", logo, err)
				}
			})
		}
		synctest.Wait()
		close(s.answers)
		all.Wait()
		if s.fetched != 1 {
			t.Errorf("twenty readers took %d requests", s.fetched)
		}
	})
}

func TestACatalogThatListsWhatIsNotThereIsNotBuilt(t *testing.T) {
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
			_, err := modulecatalog.Build(t.Context(), fstest.MapFS{"tracker.yaml": {Data: []byte(file)}}, s, programs{}, monday, modulecatalog.Options{})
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
	for says, spoil := range map[string]func(*modulecatalog.Index){
		"listed twice":   func(x *modulecatalog.Index) { x.Modules = append(x.Modules, x.Modules[0]) },
		"in no category": func(x *modulecatalog.Index) { x.Modules[0].Category = "toys" },
	} {
		index := built(t, newShelf(), monday, "1.4.0")
		spoil(index)
		if _, err := modulecatalog.Seal(index, private); err == nil || !strings.Contains(err.Error(), says) {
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
	if got, err := modulecatalog.Open(file, []ed25519.PublicKey{stranger, public}); err != nil || got.Modules[0].Name != "tracker" {
		t.Fatalf("a signed list: %v", err)
	}
	first, list, _ := bytes.Cut(file, []byte("\n"))
	changed := append(append(bytes.Clone(first), '\n'), bytes.Replace(list, []byte("Acme Tracker"), []byte("Evil Tracker"), 1)...)
	for name, tc := range map[string]struct {
		file []byte
		err  error
	}{
		"a changed list":        {changed, modulecatalog.ErrSignature},
		"a stranger's":          {sealed(t, index, strangers), modulecatalog.ErrSignature},
		"a list with no header": {list, nil},
		"nothing":               {nil, nil},
	} {
		got, err := modulecatalog.Open(tc.file, []ed25519.PublicKey{public})
		if err == nil || got != nil || tc.err != nil && !errors.Is(err, tc.err) {
			t.Errorf("%s is read as %+v (%v)", name, got, err)
		}
	}
	// THE SAME BYTES SIGNED AS SOMETHING ELSE are no list.
	bare := []byte("crewlet-module-index-v1 " + b64(ed25519.Sign(private, list)) + "\n" + string(list))
	if _, err := modulecatalog.Open(bare, []ed25519.PublicKey{public}); !errors.Is(err, modulecatalog.ErrSignature) {
		t.Errorf("a signature over other bytes than a list's says %v", err)
	}
}

// WHAT AN OLDER BUILD DIDN'T SAY A MODULE ASKS FOR is nothing asked for, which a page draws
// as an empty list; and what its details say is read as it was made.
func TestAnOlderBuildsDetailsAskForNothingItDidNotKnow(t *testing.T) {
	t.Parallel()
	public, private := newKey(t)
	s := newShelf()
	index := built(t, s, monday, "1.4.0")
	made := *index.Modules[0].Versions[0].Asks
	r := reader(t, s, public)
	read := func(file []byte) asks.Asks {
		t.Helper()
		s.files[pack.Digest(file)] = file
		got, err := r.Details(t.Context(), modulecatalog.Item{Details: modulecatalog.File{Digest: pack.Digest(file), Size: int64(len(file))}})
		if err != nil {
			t.Fatal(err)
		}
		return *got.Versions[0].Asks
	}
	file := apart(t, index, private).Files[0].Details
	if got := read(file); !reflect.DeepEqual(got, made) {
		t.Errorf("the details say\n%+v\nand were made with\n%+v", got, made)
	}
	git, err := json.Marshal(made.Git)
	if err != nil {
		t.Fatal(err)
	}
	older := bytes.Replace(file, []byte(`"git":`+string(git)+`,`), nil, 1)
	if len(older) == len(file) {
		t.Fatalf("the details have no word of git's hosts:\n%s", file)
	}
	made.Git = []string{}
	if got := read(older); !reflect.DeepEqual(got, made) {
		t.Errorf("an older build's details say\n%+v\nwant\n%+v", got, made)
	}
}

func TestAListInAnotherFormatSaysSo(t *testing.T) {
	t.Parallel()
	public, private := newKey(t)
	for format, says := range map[int]string{modulecatalog.Format + 1: "a newer engine reads it", modulecatalog.Format - 1: "its publisher has to write it again"} {
		list := fmt.Appendf(nil, `{"format": %d, "modules": {"now": "a map"}}`, format)
		file := []byte("crewlet-module-index-v1 " + b64(ed25519.Sign(private, append([]byte("crewlet-module-index-v1\n"), list...))) +
			"\n" + string(list))
		if _, err := modulecatalog.Open(file, []ed25519.PublicKey{public}); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("one in format %d says %v", format, err)
		}
	}
}

// THE LIST IS ASKED FOR ONCE AN HOUR, and one that can't be read again is shown
// as it was, saying why.
func TestAListIsKeptForAnHourAndOutlivesItsRegistry(t *testing.T) {
	t.Parallel()
	public, private := newKey(t)
	s, now := newShelf(), monday
	s.put(listAt+":latest", sealed(t, built(t, s, monday, "1.4.0"), private))
	r, err := modulecatalog.NewReader(listAt, []ed25519.PublicKey{public}, s)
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
		r, err := modulecatalog.NewReader(listAt, []ed25519.PublicKey{public}, s)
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
		r, err := modulecatalog.NewReader(listAt, []ed25519.PublicKey{public}, s)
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
	r, err := modulecatalog.NewReader(modulecatalog.None, []ed25519.PublicKey{public}, s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Read(t.Context()); !errors.Is(err, modulecatalog.ErrNone) {
		t.Errorf("a node set to none says %v", err)
	}
	if r, err = modulecatalog.NewReader(listAt, []ed25519.PublicKey{public}, s); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Read(t.Context()); !errors.Is(err, registry.ErrNotFound) {
		t.Errorf("a list nobody published says %v", err)
	}
	if _, err := modulecatalog.NewReader("https://example.com/list", nil, s); err == nil {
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
	if keys, err := modulecatalog.ParseKeys(file); err != nil || len(keys) != 2 || !keys[1].Equal(public) {
		t.Errorf("two keys read as %d (%v)", len(keys), err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	if key, err := modulecatalog.ParseSigningKey(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})); err != nil || !key.Equal(private) {
		t.Errorf("the signing key: %v", err)
	}
	for _, bad := range []string{"", "words"} {
		if _, err := modulecatalog.ParseKeys([]byte(bad)); err == nil {
			t.Errorf("%q is read as keys", bad)
		}
		if _, err := modulecatalog.ParseSigningKey([]byte(bad)); err == nil {
			t.Errorf("%q is read as a signing key", bad)
		}
	}
}

// THE FILE OF KEYS READS, AND HOLDS ONE: a node doesn't start on a file that
// can't be read, and without a key it could take no list.
func TestTheEngineShipsAKeyForTheCatalog(t *testing.T) {
	t.Parallel()
	if keys, err := modulecatalog.Keys(); err != nil || len(keys) == 0 {
		t.Errorf("the engine ships %d keys (%v)", len(keys), err)
	}
}
